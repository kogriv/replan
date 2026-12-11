#!/usr/bin/env bash
# Prove date independence for relates and exact automatic successor movement.
# Covers an anchored automatic target, a manual-only pair, and a follows control.
# Run on a Docker host with the required images already cached.
#
# REPLAN_OPENPROJECT_PLUGIN_RUNTIME_IMAGE defaults to openproject/openproject:17.6.0-slim.
# REPLAN_OPENPROJECT_THROWAWAY_PORT defaults to 18181.
# postgres:17 and memcached:1.6 must also be cached locally.
# Success prints JSON evidence to stdout. Containers, volumes and network are disposable.
set -euo pipefail

ROOT_DIR="$(CDPATH= cd -- "$(dirname -- "$0")/../../.." && pwd)"
. "$ROOT_DIR/scripts/lib/envelope.sh"
replan_help "$0" "$@"
replan_require_no_args_text "check-openproject-relates-throwaway-runtime.sh" "$@"

IMAGE="${REPLAN_OPENPROJECT_PLUGIN_RUNTIME_IMAGE:-openproject/openproject:17.6.0-slim}"
PORT="${REPLAN_OPENPROJECT_THROWAWAY_PORT:-18181}"
if [[ ! "$PORT" =~ ^[1-9][0-9]{0,4}$ ]] || (( PORT > 65535 )); then
  echo "REPLAN_OPENPROJECT_THROWAWAY_PORT must be a port number from 1 to 65535" >&2
  exit 1
fi

# Use the local daemon and prevent registry pulls throughout the check.
docker_local() {
  env -u DOCKER_CONTEXT docker --host unix:///var/run/docker.sock "$@"
}
for image in "$IMAGE" postgres:17 memcached:1.6; do
  docker_local image inspect "$image" >/dev/null
done

scratch="$(mktemp -d)"
network="replan-relates-$(date +%Y%m%d%H%M%S)-$$"
db="$network-db"
cache="$network-cache"
web="$network-web"

cleanup() {
  docker_local rm -fv "$web" "$db" "$cache" >/dev/null 2>&1 || true
  docker_local network rm "$network" >/dev/null 2>&1 || true
  rm -rf "$scratch"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

docker_local network create "$network" >/dev/null
docker_local run --pull never -d --name "$db" --network "$network" \
  -e POSTGRES_USER=openproject -e POSTGRES_PASSWORD=openproject -e POSTGRES_DB=openproject \
  postgres:17 >/dev/null
docker_local run --pull never -d --name "$cache" --network "$network" memcached:1.6 >/dev/null

for ((attempt = 0; attempt < 60; attempt++)); do
  if docker_local exec "$db" pg_isready -h 127.0.0.1 -U openproject -d openproject >/dev/null; then
    break
  fi
  sleep 2
done
if (( attempt == 60 )); then
  docker_local logs --tail 40 "$db" >&2
  exit 1
fi

common_env=(
  -e SECRET_KEY_BASE=replan_throwaway_runtime_check_secret_key_base
  -e DATABASE_URL=postgres://openproject:openproject@"$db":5432/openproject
  -e RAILS_ENV=production
  -e OPENPROJECT_RAILS__CACHE__STORE=memcache
  -e OPENPROJECT_CACHE__MEMCACHE__SERVER="$cache":11211
  -e OPENPROJECT_HOST__NAME=127.0.0.1:"$PORT"
  -e OPENPROJECT_HTTPS=false
)

runner() {
  docker_local run --pull never --rm --network "$network" "${common_env[@]}" "$@"
}

echo "Seeding fresh OpenProject database" >&2
runner "$IMAGE" ./docker/prod/seeder >"$scratch/seeder.log" 2>&1 \
  || { tail -40 "$scratch/seeder.log" >&2; exit 1; }
runner -v "$ROOT_DIR/scripts/tests/runtime/relates_throwaway_seed.rb:/replan-seed.rb:ro" "$IMAGE" \
  bundle exec rails runner /replan-seed.rb >"$scratch/seed.log" 2>&1 \
  || { sed '/^SEED_JSON=/d' "$scratch/seed.log" | tail -40 >&2; exit 1; }

echo "Starting disposable OpenProject web server" >&2
docker_local run --pull never -d --name "$web" --network "$network" "${common_env[@]}" \
  -p 127.0.0.1:"$PORT":8080 "$IMAGE" ./docker/prod/web >/dev/null

for ((attempt = 0; attempt < 120; attempt++)); do
  if curl --noproxy '*' -fsS --max-time 2 -o /dev/null "http://127.0.0.1:$PORT/health_checks/default" 2>/dev/null; then
    PYTHONPATH="$ROOT_DIR/scripts/lib${PYTHONPATH:+:$PYTHONPATH}" PYTHONDONTWRITEBYTECODE=1 \
      python3 "$ROOT_DIR/scripts/tests/runtime/relates_throwaway_cases.py" "$PORT" "$scratch/seed.log"
    exit
  fi
  [[ "$(docker_local inspect -f '{{.State.Running}}' "$web")" == true ]] || break
  sleep 2
done
docker_local logs --tail 60 "$web" >&2
echo "Disposable web server did not become healthy" >&2
exit 1
