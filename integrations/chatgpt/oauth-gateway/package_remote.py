#!/usr/bin/env python3
"""Create a private-use remote plugin package; never upload or register it.

A real HTTPS endpoint is required. --fixture is explicitly test-only.
The portable schema currently omits OpenAI's MCP auth extension; validate
the portable projection and the documented extension separately.
"""
from __future__ import annotations

import argparse
import hashlib
import json
from pathlib import Path
from urllib.parse import urlsplit
from zipfile import ZIP_DEFLATED, ZipFile, ZipInfo

ROOT = Path(__file__).resolve().parents[1]
SKILLS = ("gotorelay-media", "gotorelay-operations", "gotorelay-monitor", "gotorelay-recording")
SKILL_EXTENSIONS = {".md", ".yaml", ".yml"}

def make_package(url: str, output: Path, fixture: bool = False) -> str:
    u = urlsplit(url)
    if (u.scheme != "https" or not u.hostname or u.username or u.password or u.query
        or u.fragment or u.path != "/mcp" or u.port is not None
        or url != f"https://{u.hostname}/mcp"):
        raise ValueError("canonical https://host/mcp URL required")
    if not fixture and (u.hostname in {"localhost", "example.com", "example.org", "example.net"} or
        u.hostname.endswith((".example.com", ".example.org", ".example.net", ".localhost", ".invalid", ".test"))):
        raise ValueError("real remote endpoint required; use --fixture for testing only")
    plugin = json.loads((ROOT / "plugin.json").read_text(encoding="utf-8"))
    plugin["version"] = "2.0.0"
    plugin["description"] = "Private GotoRelay v2 media automation and VPS ops via owner-authorized OAuth MCP (11 consolidated tools) and four Agent Skills."
    ui = plugin["extensions"]["com.openai"]["interface"]
    ui.update(shortDescription="Query, operate, and maintain GotoRelay", longDescription="Owner-authorized MCP v2 with 60-day OAuth sessions (1h access token with automatic refresh), 6 business read tools, 1 unified write tool (relay_mutate with confirm: true gate on high-impact actions), and 4 controlled VPS ops tools.", capabilities=["Read", "Write"])
    plugin["keywords"] = ["mcp", "gotorelay", "media-automation", "self-hosted"]
    server = {
        "type": "streamable-http", "url": url,
        "extensions": {"com.openai": {"auth": {
            "type": "oauth", "client": {"mode": "dcr"},
            "resource": url, "baseScopes": ["mcp:read", "mcp:write"],
        }}},
    }
    mcp = {"$schema": "https://agent-plugins.org/schemas/1.0.0/mcp.schema.json",
           "mcpServers": {"gotorelay": server}}
    def js(v): return (json.dumps(v, ensure_ascii=False, indent=2)+"\n").encode("utf-8")
    files = {"plugin.json": js(plugin), "mcp.json": js(mcp)}
    for skill in SKILLS:
        base = ROOT / "skills" / skill
        for p in sorted(base.rglob("*")):
            if p.is_symlink():
                raise ValueError("symlink not allowed in plugin")
            if p.is_file() and p.suffix.lower() in SKILL_EXTENSIONS:
                files[p.relative_to(ROOT).as_posix()] = p.read_bytes()
        if f"skills/{skill}/SKILL.md" not in files:
            raise ValueError("missing skill: "+skill)
    for name in ("contracts.json", "tools-list.json", "action-contract.json",
                 "operation-matrix.md", "diagnostic-contract.json", "diagnostic-runbook.md"):
        p = ROOT / "workflows" / name
        if p.is_symlink():
            raise ValueError("symlink not allowed in plugin")
        files[f"workflows/{name}"] = p.read_bytes()
    # Avoid secrets, test fixtures, gateway runtime, local stdio configuration and owner approvals.
    if output.exists():
        raise FileExistsError(output)
    output.parent.mkdir(parents=True, exist_ok=True)
    with ZipFile(output, "x", compression=ZIP_DEFLATED) as z:
        for name, data in sorted(files.items()):
            info = ZipInfo(name, date_time=(2026, 1, 1, 0, 0, 0))
            info.compress_type = ZIP_DEFLATED
            info.external_attr = 0o644 << 16
            z.writestr(info, data)
    with ZipFile(output) as z:
        assert z.testzip() is None and set(z.namelist()) == set(files)
        for name, data in files.items():
            assert z.read(name) == data
    return hashlib.sha256(output.read_bytes()).hexdigest()

if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--endpoint", required=True)
    parser.add_argument("--output", required=True, type=Path)
    parser.add_argument("--fixture", action="store_true")
    args = parser.parse_args()
    if args.fixture and "fixture" not in args.output.name:
        parser.error("fixture archive filename must contain 'fixture'")
    print("FIXTURE ONLY" if args.fixture else "PACKAGE ONLY - remote host/account not validated")
    print("SHA256", make_package(args.endpoint, args.output, args.fixture))
    print(args.output.resolve())
