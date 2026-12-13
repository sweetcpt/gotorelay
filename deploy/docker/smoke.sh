#!/usr/bin/env bash
set -euo pipefail

repo="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd)"
cd "$repo"
root="$(mktemp -d -t gotorelay-docker-XXXXXXXX)"
run="$(basename -- "$root" | tr '[:upper:]' '[:lower:]')"
image="$run:rc"
original="$run-data"
restored="$run-restored"
backup="$run-backup"
proxy="$run-proxy"
label="io.gotorelay.acceptance=$run"
containers=("$run-first" "$run-replacement" "$run-recovered" "$proxy")

cleanup() {
  result=$?
  trap - EXIT
  set +e
  for container in "${containers[@]}"; do
    if [ "$(docker container inspect -f '{{index .Config.Labels "io.gotorelay.acceptance"}}' "$container" 2>/dev/null)" = "$run" ]; then
      if [ "$result" -ne 0 ]; then docker logs --tail 30 "$container" >&2; fi
      docker rm -f "$container" >/dev/null || result=1
    fi
  done
  for volume in "$original" "$restored" "$backup"; do
    if [ "$(docker volume inspect -f '{{index .Labels "io.gotorelay.acceptance"}}' "$volume" 2>/dev/null)" = "$run" ]; then
      docker volume rm "$volume" >/dev/null || result=1
    fi
  done
  if [ "$(docker image inspect -f '{{index .Config.Labels "io.gotorelay.acceptance"}}' "$image" 2>/dev/null)" = "$run" ]; then
    docker image rm "$image" >/dev/null || result=1
  fi
  rmdir -- "$root" || result=1
  exit "$result"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

docker version --format 'Docker server {{.Server.Version}}'
docker compose -f deploy/docker/docker-compose.yml config --quiet
timeout 12m docker build --label "$label" --file deploy/docker/Dockerfile --tag "$image" \
  --build-arg "GOPROXY=${SMOKE_GOPROXY:-https://proxy.golang.org,direct}" .
docker image inspect --format 'Built image {{.Id}}' "$image"

for volume in "$original" "$restored" "$backup"; do
  docker volume create --label "$label" "$volume" >/dev/null
done

with_data() {
  local volume="$1"; shift
  docker run --rm --network none --label "$label" \
    --mount "type=volume,src=$volume,dst=/data" \
    --mount "type=volume,src=$backup,dst=/snap" "$@"
}

with_data "$original" --entrypoint /app/gotorelay-data "$image" init --data-dir /data
with_data "$original" -i --entrypoint /bin/bash "$image" -euc '
  cat > /data/config/config.yaml
  printf "[]" > /data/state/task-ledger.json
  printf "docker-volume-state-fixture\n" > /data/state/fixture.txt
  printf "docker-volume-media-fixture\n" > /data/media/downloads/fixture.bin
' <<'YAML'
token: "1:docker-ci-fixture"
api_id: 1
api_hash: fixture
proxy: socks5://127.0.0.1:19080
api_listen: 127.0.0.1:8765
ops_ui_listen: 127.0.0.1:8766
queue_backend: sqlite
gallery_dl_path: /bin/false
yt_dlp_path: /bin/false
ffmpeg_path: /bin/false
ffprobe_path: /bin/false
missav_helper_path: /bin/false
YAML

# Import the legacy fixture before the first owner opens the volume.
with_data "$original" --entrypoint /app/gotorelay-data "$image" migrate-sqlite --data-dir /data
with_data "$original" --entrypoint /bin/test "$image" -s /data/state/gotorelay.db

# A local sink keeps the application's transport open without forwarding any data.
# Both containers share a namespace with only loopback and have no published ports.
docker run -d --network none --label "$label" --name "$proxy" python:3.11-slim-bookworm \
  python -u -c '
import socketserver
class Sink(socketserver.StreamRequestHandler):
    def handle(self):
        while self.rfile.read(4096):
            pass
with socketserver.ThreadingTCPServer(("127.0.0.1", 19080), Sink) as server:
    server.daemon_threads = True
    server.serve_forever()
' >/dev/null
test "$(docker inspect -f '{{.HostConfig.NetworkMode}}' "$proxy")" = none
for _ in {1..30}; do
  if docker exec "$proxy" python -c 'import socket; socket.create_connection(("127.0.0.1", 19080), 1).close()'; then break; fi
  sleep 1
done
docker exec "$proxy" python -c 'import socket; socket.create_connection(("127.0.0.1", 19080), 1).close()'

health="$(cat <<'HEALTH'
timeout 3 bash -ec 'exec 3<>/dev/tcp/127.0.0.1/8765
printf "GET /health HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n" >&3
grep -Fx "{\"ok\":true}" <&3'
HEALTH
)"
start_healthy() {
  local container="$1" volume="$2" state
  docker run -d --name "$container" --label "$label" --network "container:$proxy" \
    --mount "type=volume,src=$volume,dst=/data" --health-cmd "$health" \
    --health-interval 1s --health-timeout 4s --health-retries 12 "$image" >/dev/null
  for _ in {1..45}; do
    state="$(docker inspect -f '{{.State.Running}} {{.State.Health.Status}}' "$container")"
    case "$state" in
      'true healthy') printf '%s healthy\n' "$container"; return 0 ;;
      'false '*|'true unhealthy') break ;;
    esac
    sleep 1
  done
  docker inspect -f '{{json .State.Health}}' "$container" >&2
  return 1
}

hash_volume() {
  with_data "$1" --entrypoint /usr/bin/sha256sum "$image" \
    /data/config/config.yaml /data/state/task-ledger.json /data/state/fixture.txt /data/media/downloads/fixture.bin
}

expected="$(hash_volume "$original")"
start_healthy "$run-first" "$original"
first_id="$(docker inspect -f '{{.Id}}' "$run-first")"
docker stop "$run-first" >/dev/null
docker rm "$run-first" >/dev/null
test "$(hash_volume "$original")" = "$expected"

start_healthy "$run-replacement" "$original"
test "$first_id" != "$(docker inspect -f '{{.Id}}' "$run-replacement")"
docker stop "$run-replacement" >/dev/null
docker rm "$run-replacement" >/dev/null
test "$(hash_volume "$original")" = "$expected"
echo 'Named volume contents survived container replacement'

# /snap has no image counterpart, so Docker creates the backup volume owned by
# root while the container runs as gotobot. Hand it to the runtime user first.
with_data "$original" --user 0:0 --entrypoint /bin/chown "$image" -R gotobot:gotobot /snap

with_data "$original" --entrypoint /app/gotorelay-data "$image" backup \
  --data-dir /data --mode full --skip-redis --out /snap/rc
with_data "$restored" --entrypoint /app/gotorelay-data "$image" verify --backup /snap/rc
with_data "$restored" --entrypoint /app/gotorelay-data "$image" restore \
  --backup /snap/rc --data-dir /data --apply
test "$(hash_volume "$restored")" = "$expected"
start_healthy "$run-recovered" "$restored"
docker stop "$run-recovered" >/dev/null
test "$(hash_volume "$restored")" = "$expected"
echo 'DOCKER ACCEPTANCE PASS'
