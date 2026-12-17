#!/usr/bin/env bash
# Usage: tests/smoke.sh IMAGE, for example tests/smoke.sh ghcr.io/owner/headscale-acl-sync:latest
set -euo pipefail
umask 022

IMAGE="${1:?usage: tests/smoke.sh IMAGE}"
NAME="acl-sync-smoke-$$"
WORKDIR="$(mktemp -d)"
chmod 755 "$WORKDIR"  # the container runs as a non-root user and must read mounted files
FAKE_PID=
cleanup() {
  docker rm -f "$NAME-dry" "$NAME-live" "$NAME-again" "$NAME-denied" "$NAME-nogroup" >/dev/null 2>&1 || true
  [ -z "$FAKE_PID" ] || kill "$FAKE_PID" 2>/dev/null || true
  rm -rf "$WORKDIR"
}
trap cleanup EXIT

section() { printf '\n== %s\n' "$*"; }
pass()    { echo "   ok    $*"; }
fail()    { echo "   FAIL  $*" >&2; exit 1; }

# Start a hardened acl-sync container: start NAME AUTHENTIK_TOKEN [docker run flags...]
start() {
  local name=$1 token=$2; shift 2
  mkdir "$WORKDIR/$name"
  printf %s "$token" > "$WORKDIR/$name/acl_sync_authentik_token"
  printf %s headscale-key > "$WORKDIR/$name/acl_sync_headscale_api_key"
  printf %s https://discord.com/api/webhooks/1/s3cr3t > "$WORKDIR/$name/acl_sync_discord_webhook_url"
  docker run -d --name "$name" \
    --network host \
    --read-only \
    --cap-drop=ALL \
    --security-opt=no-new-privileges:true \
    -v "$WORKDIR/$name:/run/secrets:ro,z" \
    -e "AUTHENTIK_URL=$API" \
    -e "HEADSCALE_URL=$API" \
    "$@" "$IMAGE" >/dev/null
}

healthcheck() { docker exec "$1" /acl-sync healthcheck 2>&1; }

wait_until_healthy() {
  for _ in {1..20}; do
    healthcheck "$1" >/dev/null && { pass "healthy    $2"; return; }
    sleep 0.5
  done
  docker logs "$1" >&2
  fail "$2: container did not become healthy"
}

expect_log() {
  for _ in {1..20}; do
    grep -qF "$2" <<< "$(docker logs "$1" 2>&1)" && { pass "log        $2"; return; }
    sleep 0.5
  done
  docker logs "$1" >&2
  fail "log of $1 lacks: $2"
}

writes() { cat "$WORKDIR/writes" 2>/dev/null || echo 0; }
expired() { paste -sd, "$WORKDIR/expired" 2>/dev/null || true; }

section "Image"

config="$(docker image inspect --format '{{.Config.User}} {{json .Config.Entrypoint}} {{json .Config.Healthcheck.Test}}' "$IMAGE")"
[ "$config" = '65534:65534 ["/acl-sync"] ["CMD","/acl-sync","healthcheck"]' ] || fail "image config: $config"
pass "runs /acl-sync as 65534:65534 with a healthcheck"

container="$(docker create "$IMAGE")"
files="$(docker export "$container" | tar -tvf - | awk '$1 !~ /^d/ {print $1, $2, $6}')"
docker rm "$container" >/dev/null
# Runtimes add their own files (/.dockerenv, /dev/console, /etc/hosts, ...); only the image's are compared.
files="$(grep -vE ' (\.dockerenv|dev/.*|etc/(hosts|hostname|resolv\.conf|mtab)|run/\.containerenv)$' <<< "$files")"
expected="$(printf '%s\n' '-rwxr-xr-x 0/0 acl-sync' '-rw-r--r-- 0/0 etc/ssl/certs/ca-certificates.crt')"
[ "$files" = "$expected" ] || fail "unexpected files in the image:"$'\n'"$files"
pass "contains only the root-owned binary and CA certificates"

if docker run --rm --entrypoint /bin/sh "$IMAGE" -c true >/dev/null 2>&1; then fail "image has a shell"; fi
pass "has no shell"

if output="$(docker run --rm "$IMAGE" 2>&1)"; then fail "started without configuration"; fi
for want in "AUTHENTIK_URL: is required" "HEADSCALE_URL: is required" "AUTHENTIK_TOKEN_FILE"; do
  grep -qF "$want" <<< "$output" || fail "missing configuration: $output"
done
pass "refuses to start without URLs and secrets"

section "Sync against fake Authentik and Headscale APIs"

cat > "$WORKDIR/policy" <<'EOF'
// Managed by hand, except for the groups
{
  "groups": {
    "group:admins": ["old@example.com"],
    "group:retired": ["alice@example.com"]
  },
  "acls": [
    { "action": "accept", "src": ["group:admins"], "dst": ["10.0.0.0/24:*"] }
  ]
}
EOF
python3 "$(dirname "$0")/fake_api.py" "$WORKDIR" & FAKE_PID=$!
for _ in {1..20}; do [ -s "$WORKDIR/port" ] && break; sleep 0.25; done
[ -s "$WORKDIR/port" ] || fail "fake API did not start"
API="http://127.0.0.1:$(cat "$WORKDIR/port")"
original_policy="$(cat "$WORKDIR/policy")"

start "$NAME-dry" authentik-token -e DRY_RUN=true -e ACCESS_GROUP=headscale
wait_until_healthy "$NAME-dry" "dry run: synced"
expect_log "$NAME-dry" 'group=group:admins from=[old@example.com] to=[alice@example.com] dry_run=true'
expect_log "$NAME-dry" 'msg="node expired" node=bob-phone owner=bob@example.com dry_run=true'
[ "$(writes)" = 0 ] && [ "$(cat "$WORKDIR/policy")" = "$original_policy" ] || fail "dry run wrote the policy"
pass "dry run: policy not written"
[ -z "$(expired)" ] || fail "dry run expired nodes $(expired)"
pass "dry run: no node expired"
docker rm -f "$NAME-dry" >/dev/null

# discord.com points to this host, where posting fails without leaving it.
start "$NAME-live" authentik-token -e ACCESS_GROUP=headscale \
  -e DISCORD_WEBHOOK_URL_FILE=/run/secrets/acl_sync_discord_webhook_url --add-host discord.com:127.0.0.1
wait_until_healthy "$NAME-live" "live: synced"
[ "$(writes)" = 1 ] || fail "live: policy written $(writes) times, want 1"
expected='// Managed by hand, except for the groups
{
  "groups": {
    "group:admins": ["alice@example.com"],
    "group:retired": [],
    "group:dev": ["bob@example.com"],
    "group:ops": ["carol@example.com"]
  },
  "acls": [
    { "action": "accept", "src": ["group:admins"], "dst": ["10.0.0.0/24:*"] }
  ]
}'
[ "$(cat "$WORKDIR/policy")" = "$expected" ] || fail "live: policy:"$'\n'"$(cat "$WORKDIR/policy")"
pass "live: only the changed groups rewritten"
expect_log "$NAME-live" 'msg="group changed" group=group:ops from=[] to=[carol@example.com]'
expect_log "$NAME-live" 'msg="node expired" node=bob-phone owner=bob@example.com'
[ "$(expired)" = 2 ] || fail "live: expired nodes $(expired), want only bob-phone (2)"
pass "live: only the OIDC node outside the access group expired, not the tagged or CLI one"
expect_log "$NAME-live" 'level=WARN msg="notification failed"'
if grep -qF s3cr3t <<< "$(docker logs "$NAME-live" 2>&1)"; then fail "live: logged the webhook URL"; fi
pass "live: a failed notification is only a warning and doesn't log the webhook URL"
docker stop -t 5 "$NAME-live" >/dev/null
[ "$(docker inspect -f '{{.State.ExitCode}}' "$NAME-live")" = 143 ] || fail "live: did not stop on SIGTERM"
pass "live: stops on SIGTERM"

start "$NAME-again" authentik-token -e ACCESS_GROUP=headscale
wait_until_healthy "$NAME-again" "again: synced"
[ "$(writes)" = 1 ] || fail "again: unchanged policy written again"
pass "again: unchanged policy not written"
[ "$(expired)" = 2 ] || fail "again: expired nodes $(expired), want no new ones"
pass "again: expired node not expired again"

start "$NAME-nogroup" authentik-token -e ACCESS_GROUP=nonexistent
expect_log "$NAME-nogroup" 'group \"nonexistent\" not found in Authentik'
[ "$(expired)" = 2 ] || fail "nogroup: expired nodes $(expired)"
pass "nogroup: no node expired"

start "$NAME-denied" wrong-token
expect_log "$NAME-denied" 'msg="sync failed"'
expect_log "$NAME-denied" '401 Unauthorized'
if healthcheck "$NAME-denied" >/dev/null; then fail "denied: healthy without a successful sync"; fi
pass "unhealthy  denied: no successful sync"
[ "$(writes)" = 1 ] || fail "denied: policy written"

printf '\nAll smoke tests passed for %s.\n' "$IMAGE"
