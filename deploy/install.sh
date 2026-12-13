#!/usr/bin/env bash
set -euo pipefail

# Install a locally staged, checksum-verified release on a fresh Debian host.
usage='Usage: sudo bash deploy/install.sh /path/to/staged-release'
if [[ $# -ne 1 ]]; then echo "$usage" >&2; exit 2; fi
if [[ $EUID -ne 0 ]]; then echo 'Run as root using sudo.' >&2; exit 1; fi
release=$(realpath "$1")
root=/opt/gotorelay
data=/var/lib/gotorelay
if [[ ! -f "$release/SHA256SUMS" || ! -f "$release/COMMIT" ]]; then
  echo 'The staged release must contain SHA256SUMS and COMMIT.' >&2; exit 1
fi
if [[ -e "$root" || -e "$data" || -e /etc/systemd/system/gotobot.service || -e /etc/systemd/system/gotorelay-monitor.service ]]; then
  echo 'An installation already exists. Follow the upgrade guide.' >&2; exit 1
fi
for cmd in sha256sum python3 systemctl install; do
  command -v "$cmd" >/dev/null || { echo "Missing dependency: $cmd" >&2; exit 1; }
done
if ! python3 -m venv --help >/dev/null 2>&1; then echo 'Install python3-venv first.' >&2; exit 1; fi
(cd "$release" && sha256sum -c SHA256SUMS)
script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
python3 "$script_dir/verify_release.py" "$release"
for file in go/gotobot go/gotorelay-mcp monitor/instagram_pool.py monitor/control.py monitor/requirements.txt monitor/requirements-scoped-media.txt monitor/scoped_media.py monitor/scoped_media_guest.py; do
  if ! grep -Fxq "$(sha256sum "$release/$file" | cut -d' ' -f1)  $file" "$release/SHA256SUMS"; then
    echo "Missing verified release file: $file" >&2; exit 1
  fi
done
examples="$script_dir/../configs/examples"
[[ -f "$examples/go.yaml" && -f "$examples/monitor.yaml" ]] || { echo 'Configuration examples are missing.' >&2; exit 1; }
if [[ $(uname -s) != Linux || $(uname -m) != x86_64 ]]; then echo 'This release requires Linux amd64.' >&2; exit 1; fi
if ! id gotobot >/dev/null 2>&1; then useradd --system --home-dir "$data" --shell /usr/sbin/nologin gotobot; fi
install -d -o gotobot -g gotobot -m 0750 "$root" "$root/monitor"
install -d -o gotobot -g gotobot -m 0750 \
  "$data" "$data/config" "$data/credentials" "$data/state" "$data/backups" \
  "$data/monitor" "$data/showroom" "$data/streamlink"
install -d -o gotobot -g gotobot -m 0755 \
  "$data/media" "$data/media/downloads" "$data/media/collector" "$data/logs" "$data/cache"
install -d -o gotobot -g gotobot -m 0700 "$data/tmp"
install -o gotobot -g gotobot -m 0755 "$release/go/gotobot" "$root/gotobot"
install -o gotobot -g gotobot -m 0755 "$release/go/gotorelay-mcp" "$root/gotorelay-mcp"
if [[ -f "$release/go/gotorelay-data" ]]; then
  install -o gotobot -g gotobot -m 0755 "$release/go/gotorelay-data" "$root/gotorelay-data"
fi
install -o root -g gotobot -m 0644 "$release/MANIFEST.json" "$release/PROVENANCE.json" "$release/COMMIT" "$root/"
install -o gotobot -g gotobot -m 0644 \
  "$release/monitor/instagram_pool.py" \
  "$release/monitor/control.py" \
  "$release/monitor/requirements.txt" \
  "$release/monitor/requirements-scoped-media.txt" \
  "$release/monitor/scoped_media.py" \
  "$release/monitor/scoped_media_guest.py" \
  "$root/monitor/"
install -o gotobot -g gotobot -m 0600 "$examples/go.yaml" "$data/config/config.yaml"
install -o gotobot -g gotobot -m 0600 "$examples/monitor.yaml" "$data/monitor/config.yaml"
python3 -m venv "$root/monitor/venv"
if ! "$root/monitor/venv/bin/python" -m pip install -r "$root/monitor/requirements.txt"; then
  echo 'Dependency installation failed. The partial installation is preserved for inspection.' >&2
  exit 1
fi
chown -R gotobot:gotobot "$root/monitor/venv"
cat > /etc/systemd/system/gotobot.service <<UNIT
[Unit]
Description=GotoBot core for GotoRelay
Wants=network-online.target
After=network-online.target

[Service]
User=gotobot
WorkingDirectory=$root
Environment=GOTORELAY_DATA_DIR=$data
ExecStart=$root/gotobot -config $data/config/config.yaml
Restart=on-failure
RestartSec=5

[Install]
WantedBy=multi-user.target
UNIT
systemctl daemon-reload
printf '%s\n' "GotoBot and optional CLI helpers installed. Edit $data/config/config.yaml and $data/monitor/config.yaml before starting services."
printf '%s\n' "Runtime data lives in $data; keep it on a separate volume and back it up with gotorelay-data."
printf '%s\n' 'The MCP adapter is installed at '"$root"'/gotorelay-mcp; enable/configure it separately after local transport/auth review.'
printf '%s\n' "After configuring, run: sudo systemctl enable --now gotobot.service"
printf '%s\n' 'For scoped X/Instagram media on Linux, install bubblewrap and the pinned packages in monitor/requirements-scoped-media.txt. Install FFmpeg/FFprobe for enabled validation paths. SHOWROOM and Streamlink require separate configuration.'
