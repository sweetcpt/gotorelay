#!/usr/bin/env bash
# Windows-hosted WSL isolation helper. Does not install system packages.
set -euo pipefail
src=$(cd -- "$(dirname -- "$0")" && pwd)
d=$(mktemp -d /tmp/gotorelay-oauth-XXXXXX)
echo "ISOLATED=$d"
# Keep the isolated directory only when explicitly debugging, then remove it.
if [[ "${1:-}" != "--keep" ]]; then trap 'rm -rf -- "$d"' EXIT; fi
mkdir -p "$d/oauth-gateway" "$d/workflows"
cp "$src"/{package.json,package-lock.json,worker.js,gateway.test.mjs,wrangler.example.jsonc} "$d/oauth-gateway/"
cp "$src/../workflows"/{tools-list.json,diagnostic-contract.json} "$d/workflows/"
cp -r "$src/dist" "$d/oauth-gateway/"
if ! command -v node >/dev/null; then
  mkdir "$d/node"
  curl -fsSL --max-time 60 https://registry.npmjs.org/node-linux-x64/-/node-linux-x64-24.16.0.tgz -o "$d/node.tgz"
  # Integrity provided by registry metadata. No system-level installation.
  curl -fsSL --max-time 20 https://registry.npmjs.org/node-linux-x64/24.16.0 -o "$d/node.json"
  python3 - "$d/node.json" "$d/node.tgz" <<'PY'
import base64,hashlib,json,sys
expected=json.load(open(sys.argv[1]))["dist"]["integrity"]
actual="sha512-"+base64.b64encode(hashlib.sha512(open(sys.argv[2],"rb").read()).digest()).decode()
if expected != actual: raise SystemExit("node archive integrity mismatch")
PY
  tar -xz -C "$d/node" --strip-components=1 -f "$d/node.tgz"
  export PATH="$d/node/bin:$PATH"
fi
cd "$d/oauth-gateway"
node --version
if [[ -f '/mnt/c/Program Files/nodejs/node_modules/npm/bin/npm-cli.js' ]]; then
  node '/mnt/c/Program Files/nodejs/node_modules/npm/bin/npm-cli.js' ci --no-audit --no-fund
else
  npm ci --no-audit --no-fund
fi
node --test gateway.test.mjs
