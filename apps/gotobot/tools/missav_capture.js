#!/usr/bin/env node

const { execFileSync } = require("child_process");
const fs = require("fs");

const BROWSER_USER_AGENT =
  "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/137.0.0.0 Safari/537.36";

function parseArgs(argv) {
  const out = {};
  for (let i = 2; i < argv.length; i++) {
    const arg = argv[i];
    if (!arg.startsWith("--")) continue;
    const key = arg.slice(2);
    const next = argv[i + 1];
    if (!next || next.startsWith("--")) {
      out[key] = true;
      continue;
    }
    out[key] = next;
    i++;
  }
  return out;
}

function buildCandidateUrls(rawUrl) {
  const parsed = new URL(rawUrl);
  const pathParts = parsed.pathname.split("/").filter(Boolean);
  const videoSlug = pathParts[pathParts.length - 1] || "";
  const localizedPath = videoSlug && pathParts.length === 1 ? `/en/${videoSlug}` : parsed.pathname;

  const hostOrder = [];
  const bareHost = parsed.hostname.replace(/^www\./, "");
  const pushHost = (host) => {
    if (host && !hostOrder.includes(host)) hostOrder.push(host);
  };

  pushHost(parsed.hostname);
  // All known MissAV TLDs — always try every one as fallback
  const ALL_HOSTS = [
    "missav.ws", "www.missav.ws",
    "missav.ai", "www.missav.ai",
    "missav.com", "www.missav.com",
    "missav.live", "www.missav.live",
  ];
  for (const h of ALL_HOSTS) {
    pushHost(h);
  }

  const candidates = [];
  for (const host of hostOrder) {
    for (const path of [localizedPath, parsed.pathname]) {
      const candidate = new URL(rawUrl);
      candidate.protocol = "https:";
      candidate.hostname = host.replace(/^https?:\/\//, "");
      candidate.pathname = path;
      candidate.search = "";
      candidate.hash = "";
      const href = candidate.toString();
      if (!candidates.includes(href)) {
        candidates.push(href);
      }
    }
  }
  return candidates.slice(0, 8);
}

function buildCookieHeader(cookiePath, url) {
  if (!cookiePath) return "";
  let content = "";
  try {
    content = fs.readFileSync(cookiePath, "utf8");
  } catch {
    return "";
  }

  const host = new URL(url).hostname.toLowerCase();
  const pairs = [];
  for (const rawLine of content.split(/\r?\n/)) {
    const line = rawLine.trim();
    if (!line || line.startsWith("#")) continue;
    const parts = line.split("\t");
    if (parts.length < 7) continue;
    const [domain, , path, secureFlag, , name, value] = parts;
    const normalizedDomain = String(domain || "").replace(/^\./, "").toLowerCase();
    if (!host.endsWith(normalizedDomain)) continue;
    if (secureFlag === "TRUE" && !url.startsWith("https://")) continue;
    if (path && path !== "/" && !new URL(url).pathname.startsWith(path)) continue;
    pairs.push(`${name}=${value}`);
  }
  return pairs.join("; ");
}

function captureDom(chromiumPath, url) {
  const args = [
    "--headless",
    "--disable-gpu",
    "--no-sandbox",
    "--disable-dev-shm-usage",
    "--run-all-compositor-stages-before-draw",
    `--user-agent=${BROWSER_USER_AGENT}`,
    "--lang=en-US",
    "--virtual-time-budget=12000",
    "--dump-dom",
    url,
  ];
  return execFileSync(chromiumPath, args, {
    encoding: "utf8",
    stdio: ["ignore", "pipe", "pipe"],
    maxBuffer: 10 * 1024 * 1024,
  });
}

async function captureHtml(url, cookieHeader) {
  if (typeof fetch !== "function") {
    return "";
  }

  const headers = {
    "user-agent": BROWSER_USER_AGENT,
    accept: "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
    "accept-language": "en-US,en;q=0.9",
    "cache-control": "no-cache",
    pragma: "no-cache",
  };
  if (cookieHeader) {
    headers.cookie = cookieHeader;
  }

  const controller = new AbortController();
  const timeout = setTimeout(() => controller.abort(), 2000);
  let response;
  try {
    response = await fetch(url, {
      redirect: "follow",
      headers,
      signal: controller.signal,
    });
  } finally {
    clearTimeout(timeout);
  }
  if (!response.ok) {
    return "";
  }
  return await response.text();
}

function isCloudflareChallenge(html) {
  const lower = String(html || "").toLowerCase();
  return (
    lower.includes("just a moment") &&
    (lower.includes("cloudflare") ||
      lower.includes("challenge-platform") ||
      lower.includes("performing security verification"))
  );
}

function findM3U8(html) {
  const direct = html.match(/https?:\/\/[^"'<>\s]+?\.m3u8[^"'<>\s]*/gi);
  if (direct && direct.length > 0) {
    return direct[0].replace(/\\\//g, "/");
  }

  const surrit = html.match(/https?:\/\/surrit\.com\/([A-Za-z0-9-]{32,40})\/playlist\.m3u8/i);
  if (surrit) {
    return surrit[0].replace(/\\\//g, "/");
  }

  const marker = html.indexOf("m3u8|");
  if (marker >= 0) {
    const chunk = html.slice(marker, marker + 6000);
    const encoded = chunk.slice("m3u8|".length).split("|playlist|source", 1)[0];
    const urlWords = encoded.split("|");
    const videoIndex = urlWords.indexOf("video");
    if (videoIndex > 6 && videoIndex + 1 < urlWords.length) {
      const protocol = urlWords[videoIndex - 1];
      const videoFormat = urlWords[videoIndex + 1];
      const m3u8UrlPath = urlWords.slice(0, 5).reverse().join("-");
      const baseUrlPath = urlWords.slice(5, videoIndex - 1).reverse().join(".");
      const candidateUrl = `${protocol}://${baseUrlPath}/${m3u8UrlPath}/${videoFormat}/${urlWords[videoIndex]}.m3u8`;
      if (candidateUrl.includes("://") && candidateUrl.includes(".m3u8")) {
        return candidateUrl.replace(/\\\//g, "/");
      }
    }
    const candidate = chunk.match(/https?:\/\/[^"'<>\s]+?\.m3u8[^"'<>\s]*/i);
    if (candidate) {
      return candidate[0].replace(/\\\//g, "/");
    }
  }

  const sourcePatterns = [
    /source(?:842|1280)?\s*=\s*["']([^"']+?\.m3u8[^"']*)["']/i,
    /["'](https?:\/\/[^"'\s<>]+?\.m3u8[^"'\s<>]*)["']/i,
  ];
  for (const pattern of sourcePatterns) {
    const match = html.match(pattern);
    if (match && match[1]) {
      return match[1].replace(/\\\//g, "/");
    }
  }

  return "";
}

async function main() {
  const args = parseArgs(process.argv);
  const url = args.url;
  const allowChromiumFallback =
    args["allow-chromium-fallback"] === true || String(args["allow-chromium-fallback"] || "") === "1";
  if (!url) {
    console.error("missing --url");
    process.exit(2);
  }

  const candidates = buildCandidateUrls(url);
  let html = "";
  let m3u8 = "";
  let selectedUrl = url;
  let sawCloudflare = false;

  for (const candidate of candidates) {
    const cookieHeader = buildCookieHeader(args.cookies, candidate);
    try {
      html = await captureHtml(candidate, cookieHeader);
    } catch {
      html = "";
    }
    if (isCloudflareChallenge(html)) {
      sawCloudflare = true;
      continue;
    }
    m3u8 = findM3U8(html);
    if (m3u8) {
      selectedUrl = candidate;
      break;
    }
  }

  if (!m3u8 && allowChromiumFallback) {
    const chromiumPath = args.chromium || "chromium";
    for (const candidate of candidates) {
      html = captureDom(chromiumPath, candidate);
      if (isCloudflareChallenge(html)) {
        sawCloudflare = true;
        continue;
      }
      m3u8 = findM3U8(html);
      if (m3u8) {
        selectedUrl = candidate;
        break;
      }
    }
  }
  if (!m3u8) {
    if (sawCloudflare) {
      console.error("cloudflare challenge blocked missav page on this machine");
      process.exit(3);
    }
    if (/missav\.(ws|ai|com|live)/i.test(url)) {
      console.error("missav page could not be resolved on this machine; likely blocked before video data became visible");
      process.exit(4);
    }
    console.error("unable to capture m3u8 url");
    process.exit(1);
  }

  process.stdout.write(
    JSON.stringify({
      page_url: selectedUrl,
      m3u8_url: m3u8,
      title: "",
    }),
  );
}

main().catch((err) => {
  console.error(err && err.stack ? err.stack : String(err));
  process.exit(1);
});
