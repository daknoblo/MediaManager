#!/usr/bin/env bash
# Starts the image the way an installation does and checks what a unit test
# cannot: ownership of ./appdata, giving up root, the setup page, the refusal of
# unsigned requests and the emergency sign-in.
set -euo pipefail

image=${1:-mediamanager-smoke:local}
helper=${SMOKE_HELPER_IMAGE:-docker.io/library/alpine:3}
suffix=$$
name=mediamanager-smoke-$suffix
volume=mediamanager-smoke-$suffix

cleanup() {
  status=$?
  trap - EXIT
  if [ "$status" -ne 0 ]; then docker logs "$name" 2>&1 || true; fi
  docker rm -f "$name" >/dev/null 2>&1 || true
  docker volume rm "$volume" >/dev/null 2>&1 || true
  exit "$status"
}
trap cleanup EXIT

fail() { echo "smoke test: $*" >&2; exit 1; }
in_volume() { docker run --rm -v "$volume:/appdata" "$helper" sh -c "$1"; }
start() {
  docker rm -f "$name" >/dev/null 2>&1 || true
  docker run -d --name "$name" -p 127.0.0.1::8080 -v "$volume:/appdata" "$@" "$image" >/dev/null
  url="http://$(docker port "$name" 8080/tcp | head -n1)"
  curl -fsS --retry 30 --retry-all-errors --retry-delay 1 "$url/healthz" >/dev/null || fail "not healthy"
  docker exec "$name" /container-init -healthcheck || fail "health check failed"
}
status() { curl -s -o /dev/null -w '%{http_code}' "$@"; }
expect() {
  local want=$1 what=$2; shift 2
  local got; got=$(status "$@")
  [ "$got" = "$want" ] || fail "$what: status $got, want $want"
}
all_owned() {
  local foreign
  foreign=$(in_volume "find /appdata ! \( -user 65532 -a -group 65532 \)")
  [ -z "$foreign" ] || fail "$1 left files of another owner: $foreign"
  [ "$(in_volume 'stat -c %a /appdata')" = 700 ] || fail "$1: /appdata is not private"
}

echo "== empty, root-owned data directory without configuration"
docker volume create "$volume" >/dev/null
in_volume "chown 0:0 /appdata && chmod 755 /appdata"
start
all_owned "first start"
uids=$(docker top "$name" -eo pid,uid,args | awk 'NR > 1 {print $2}' | sort -u) # Docker insists on the PID
[ "$uids" = 65532 ] || fail "the server runs as uid '$uids'"
expect 503 "setup page" "$url/"
grep -q MM_ACCESS_AUD <<<"$(curl -s "$url/")" || fail "the setup page does not name the missing variables"

echo "== configured: nothing opens without a signed token"
config=(-e MM_ACCESS_TEAM_DOMAIN=example.cloudflareaccess.com -e MM_ACCESS_AUD=0123456789abcdef -e MM_ADMIN_EMAIL=admin@example.com)
start "${config[@]}"
expect 401 "plain email header" -H "Cf-Access-Authenticated-User-Email: admin@example.com" "$url/"
expect 401 "settings" "$url/settings"
expect 421 "unexpected host" -H "Host: rebind.example.com" "$url/"

echo "== emergency sign-in as the operator"
grep -q 'admin@example.com .*Admin' <<<"$(docker exec "$name" /app/mediamanager user list)" || fail "the administrator is missing"
docker exec "$name" /app/mediamanager user set-role second@example.com User
link=$(docker exec "$name" /app/mediamanager user login-link admin@example.com | grep -o '/auth/link?token=[A-Za-z0-9_-]*')
cookie=$(curl -s -o /dev/null -D - "$url$link" | tr -d '\r' | sed -n 's/^[Ss]et-[Cc]ookie: \(mm_session=[^;]*\).*/\1/p')
[ -n "$cookie" ] || fail "the link opened no session"
expect 200 "users page with the session" -H "Cookie: $cookie" "$url/users"
expect 403 "second use of the link" "$url$link"
all_owned "the command line"

echo "== restart with files restored as root"
docker stop "$name" >/dev/null
[ "$(docker inspect -f '{{.State.ExitCode}}' "$name")" = 0 ] || fail "unclean shutdown"
in_volume "chown -R 0:0 /appdata"
start "${config[@]}"
all_owned "restart"
grep -q second@example.com <<<"$(docker exec "$name" /app/mediamanager user list)" || fail "accounts were lost"

echo "== development mode never starts in the image"
if docker run --rm -e MM_AUTH_MODE=dev "$image" >/dev/null 2>&1; then
  fail "development mode started on a public address"
fi
echo "Container smoke test passed."
