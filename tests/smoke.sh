#!/usr/bin/env bash
# Usage: tests/smoke.sh IMAGE, for example tests/smoke.sh ghcr.io/owner/headscale-acl-sync:latest
set -euo pipefail
umask 022

IMAGE="${1:?usage: tests/smoke.sh IMAGE}"
NAME="acl-sync-smoke-$$"
LABEL="acl-sync-smoke=$$"
WORKDIR="$(mktemp -d)"
chmod 755 "$WORKDIR"  # the container runs as a non-root user and must read mounted files
FAKE_PID=
cleanup() {
  docker ps -aq --filter "label=$LABEL" | xargs -r docker rm -f >/dev/null 2>&1 || true
  [ -z "$FAKE_PID" ] || kill "$FAKE_PID" 2>/dev/null || true
  rm -rf "$WORKDIR"
}
trap cleanup EXIT

section() { printf '\n== %s\n' "$*"; }
pass()    { echo "   ok    $*"; }
fail()    { echo "   FAIL  $*" >&2; exit 1; }

# Start a hardened acl-sync container: [ISSUER=URL] [ACCESS_GROUP=NAME] start NAME AUTHENTIK_TOKEN [docker run flags...]
start() {
  local name=$1 token=$2; shift 2
  mkdir "$WORKDIR/$name"
  printf %s "$token" > "$WORKDIR/$name/acl_sync_authentik_token"
  printf %s headscale-key > "$WORKDIR/$name/acl_sync_headscale_api_key"
  docker run -d --name "$name" --label "$LABEL" \
    --network host \
    --read-only \
    --cap-drop=ALL \
    --security-opt=no-new-privileges:true \
    -v "$WORKDIR/$name:/run/secrets:ro,z" \
    -e "AUTHENTIK_URL=$API" \
    -e "HEADSCALE_URL=$API" \
    -e "OIDC_ISSUER=${ISSUER:-https://sso.test/}" \
    -e "ACCESS_GROUP=${ACCESS_GROUP:-headscale}" \
    "$@" "$IMAGE" >/dev/null
}

healthcheck() { docker exec "$1" /acl-sync healthcheck 2>&1; }

has_log() { grep -qF "$2" <<< "$(docker logs "$1" 2>&1)"; }

# Retries a command for up to 10 seconds.
poll() {
  for _ in {1..20}; do
    "$@" && return
    sleep 0.5
  done
  return 1
}

wait_until_healthy() {
  if poll healthcheck "$1" >/dev/null; then pass "healthy    $2"; return; fi
  docker logs "$1" >&2
  fail "$2: container did not become healthy"
}

expect_log() {
  if poll has_log "$1" "$2"; then pass "log        $2"; return; fi
  docker logs "$1" >&2
  fail "log of $1 lacks: $2"
}

writes() { cat "$WORKDIR/writes" 2>/dev/null || echo 0; }
expired() { paste -sd, "$WORKDIR/expired" 2>/dev/null || true; }
expired_keys() { paste -sd, "$WORKDIR/expired_keys" 2>/dev/null || true; }

section "Image"

config="$(docker image inspect --format '{{.Config.User}} {{json .Config.Entrypoint}} {{json .Config.Healthcheck.Test}}' "$IMAGE")"
[ "$config" = '65534:65534 ["/acl-sync"] ["CMD","/acl-sync","healthcheck"]' ] || fail "image config: $config"
pass "runs /acl-sync as 65534:65534 with a healthcheck"

container="$(docker create --label "$LABEL" "$IMAGE")"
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
for want in "AUTHENTIK_URL: is required" "HEADSCALE_URL: is required" "OIDC_ISSUER: is required" "ACCESS_GROUP: is required" "AUTHENTIK_TOKEN_FILE"; do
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
cp "$WORKDIR/policy" "$WORKDIR/policy.orig"

start "$NAME-dry" authentik-token -e DRY_RUN=true
wait_until_healthy "$NAME-dry" "dry run: synced"
expect_log "$NAME-dry" 'group=group:admins from=[old@example.com] to=[alice@example.com] dry_run=true'
expect_log "$NAME-dry" 'msg="node expired" node=bob-phone owner=bob@example.com dry_run=true'
expect_log "$NAME-dry" 'msg="pre-auth key expired" key=1 owner=bob@example.com dry_run=true'
[ "$(writes)" = 0 ] || fail "dry run wrote the policy"
cmp -s "$WORKDIR/policy" "$WORKDIR/policy.orig" || fail "dry run changed the policy"
pass "dry run: policy not written"
[ -z "$(expired)$(expired_keys)" ] || fail "dry run expired nodes $(expired), keys $(expired_keys)"
pass "dry run: no node or key expired"
docker rm -f "$NAME-dry" >/dev/null

ISSUER=https://wrong.test/ start "$NAME-wrong-issuer" authentik-token
expect_log "$NAME-wrong-issuer" 'refusing to sync: no Headscale user is a member of access group'
[ -z "$(expired)$(expired_keys)" ] || fail "wrong issuer: expired nodes $(expired), keys $(expired_keys)"
pass "wrong issuer: no node or key expired"
[ "$(writes)" = 0 ] || fail "wrong issuer: policy written"
pass "wrong issuer: policy not written"
docker rm -f "$NAME-wrong-issuer" >/dev/null

start "$NAME-live" authentik-token
wait_until_healthy "$NAME-live" "live: synced"
[ "$(writes)" = 1 ] || fail "live: policy written $(writes) times, want 1"
expected='// Managed by hand, except for the groups
{
	"groups": {
		"group:admins": [
			"https://sso.test/alice-uid@", // alice@example.com
		],
		"group:dev": [],
		"group:ops": [
			"https://sso.test/carol-uid@", // carol@example.com
		],
		"group:retired": [],
	},
	"acls": [
		{"action": "accept", "src": ["group:admins"], "dst": ["10.0.0.0/24:*"]},
	],
}'
[ "$(cat "$WORKDIR/policy")" = "$expected" ] || fail "live: policy:"$'\n'"$(cat "$WORKDIR/policy")"
pass "live: groups rewritten, policy formatted, comment kept"
expect_log "$NAME-live" 'msg="group changed" group=group:ops from=[] to=[carol@example.com]'
expect_log "$NAME-live" 'msg="skipping Authentik group member: not in the access group" group=headscale-dev member=bob@example.com'
expect_log "$NAME-live" 'msg="skipping Authentik group member: not in the access group" group=headscale-ops member=frank@example.com'
expect_log "$NAME-live" 'msg="group changed" group=group:retired from=[alice@example.com] to=[]'
expect_log "$NAME-live" 'msg="node expired" node=bob-phone owner=bob@example.com'
[ "$(expired)" = 2 ] || fail "live: expired nodes $(expired), want only bob-phone (2)"
pass "live: only the OIDC node outside the access group expired, not the tagged or CLI one"
expect_log "$NAME-live" 'msg="pre-auth key expired" key=1 owner=bob@example.com'
[ "$(expired_keys)" = 1 ] || fail "live: expired keys $(expired_keys), want only bob's untagged key (1)"
pass "live: only the OIDC key outside the access group expired, not the tagged or CLI one"
if docker logs "$NAME-live" 2>&1 | grep -qE 'authentik-token|headscale-key'; then fail "live: a secret is in the logs"; fi
pass "live: no secret in the logs"
docker stop -t 5 "$NAME-live" >/dev/null
[ "$(docker inspect -f '{{.State.ExitCode}}' "$NAME-live")" = 143 ] || fail "live: did not stop on SIGTERM"
pass "live: stops on SIGTERM"

start "$NAME-again" authentik-token
wait_until_healthy "$NAME-again" "again: synced"
[ "$(writes)" = 1 ] || fail "again: unchanged policy written again"
pass "again: unchanged policy not written"
[ "$(expired)" = 2 ] || fail "again: expired nodes $(expired), want no new ones"
[ "$(expired_keys)" = 1 ] || fail "again: expired keys $(expired_keys), want no new ones"
pass "again: expired node and key not expired again"
docker rm -f "$NAME-again" >/dev/null

ACCESS_GROUP=nonexistent start "$NAME-nogroup" authentik-token
expect_log "$NAME-nogroup" 'group \"nonexistent\" not found in Authentik'
[ "$(expired)" = 2 ] && [ "$(expired_keys)" = 1 ] || fail "nogroup: expired nodes $(expired), keys $(expired_keys)"
pass "nogroup: no node or key expired"

start "$NAME-denied" wrong-token
expect_log "$NAME-denied" 'msg="sync failed"'
expect_log "$NAME-denied" '401 Unauthorized'
if healthcheck "$NAME-denied" >/dev/null; then fail "denied: healthy without a successful sync"; fi
pass "unhealthy  denied: no successful sync"
if docker logs "$NAME-denied" 2>&1 | grep -qE 'wrong-token|headscale-key'; then fail "denied: a secret is in the logs"; fi
pass "denied: no secret in the logs"
[ "$(writes)" = 1 ] || fail "denied: policy written"

printf '\nAll smoke tests passed for %s.\n' "$IMAGE"
