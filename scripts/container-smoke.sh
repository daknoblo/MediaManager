#!/usr/bin/env bash
# Starts the image the way an installation does and checks what a unit test
# cannot: ownership of ./appdata, giving up root, the setup page, the refusal of
# unsigned requests, the emergency sign-in and reading media without changing it.
set -euo pipefail

image=${1:-mediamanager-smoke:local}
helper=${SMOKE_HELPER_IMAGE:-docker.io/library/alpine:3}
suffix=$$
name=mediamanager-smoke-$suffix
volume=mediamanager-smoke-$suffix
media=mediamanager-smoke-media-$suffix

cleanup() {
  status=$?
  trap - EXIT
  if [ "$status" -ne 0 ]; then docker logs "$name" 2>&1 || true; fi
  docker rm -f "$name" >/dev/null 2>&1 || true
  docker volume rm "$volume" "$media" >/dev/null 2>&1 || true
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
all_owned() { # what uid gid
  local foreign
  foreign=$(in_volume "find /appdata ! \( -user $2 -a -group $3 \)")
  [ -z "$foreign" ] || fail "$1 left files of another owner: $foreign"
  [ "$(in_volume 'stat -c %a /appdata')" = 700 ] || fail "$1: /appdata is not private"
}
runs_as() {
  local uids
  uids=$(docker top "$name" -eo pid,uid,args | awk 'NR > 1 {print $2}' | sort -u) # Docker insists on the PID
  [ "$uids" = "$1" ] || fail "the server runs as uid '$uids', want $1"
}
sign_in() {
  local link
  link=$(docker exec "$name" /app/mediamanager user login-link admin@example.com | grep -o '/auth/link?token=[A-Za-z0-9_-]*')
  cookie=$(curl -s -o /dev/null -D - "$url$link" | tr -d '\r' | sed -n 's/^[Ss]et-[Cc]ookie: \(mm_session=[^;]*\).*/\1/p')
  [ -n "$cookie" ] || fail "the link opened no session"
  used=$link
}
page() { curl -fsS -H "Cookie: $cookie" "$url$1"; }
scanned() { # waits until no scan runs or waits
  sleep 2
  for _ in $(seq 60); do
    grep -q /files/scan/cancel <<<"$(page /files)" || return 0
    sleep 1
  done
  fail "the scan did not finish"
}
count_files() { page /files | grep -o 'data-file=' | wc -l | tr -d ' '; }
# Owner, permissions, size and times of everything, and what is inside.
media_state() {
  docker run --rm -v "$media:/data:ro" "$helper" sh -c \
    'find /data | sort | while read -r f; do stat -c "%n %u:%g %a %s %Y %Z" "$f"; [ -d "$f" ] || md5sum "$f"; done'
}

echo "== empty, root-owned data directory without configuration"
docker volume create "$volume" >/dev/null
in_volume "chown 0:0 /appdata && chmod 755 /appdata"
start
all_owned "first start" 65532 65532
runs_as 65532
expect 503 "setup page" "$url/"
grep -q MM_ACCESS_AUD <<<"$(curl -s "$url/")" || fail "the setup page does not name the missing variables"

echo "== configured: nothing opens without a signed token"
config=(-e MM_ACCESS_TEAM_DOMAIN=example.cloudflareaccess.com -e MM_ACCESS_AUD=0123456789abcdef -e MM_ADMIN_EMAIL=admin@example.com)
start "${config[@]}"
expect 401 "plain email header" -H "Cf-Access-Authenticated-User-Email: admin@example.com" "$url/"
expect 401 "settings" "$url/settings"
expect 421 "unexpected host" -H "Host: rebind.example.com" "$url/"

echo "== programs have a port of their own that needs a token"
expect 404 "MCP on the port of the pages" -X POST "$url/mcp"
expect 404 "HTTP interface on the port of the pages" "$url/api/v1/overview"
[ "$(docker inspect -f '{{json .NetworkSettings.Ports}}' "$name" | grep -c 8081)" = 0 ] || fail "the port for programs is exposed"
internal() { docker exec "$name" wget -S -q -O /dev/null "$@" 2>&1 | awk '$1 ~ /^HTTP/ { code = $2 } END { print code }'; }
for path in mcp api/v1/overview settings healthz; do
  [ "$(internal "http://127.0.0.1:8081/$path")" = 401 ] || fail "/$path on the port for programs answers without a token"
done

echo "== emergency sign-in as the operator"
grep -q 'admin@example.com .*Admin' <<<"$(docker exec "$name" /app/mediamanager user list)" || fail "the administrator is missing"
docker exec "$name" /app/mediamanager user set-role second@example.com User
sign_in
expect 200 "users page with the session" -H "Cookie: $cookie" "$url/users"
expect 403 "second use of the link" "$url$used"
token=$(curl -fsS -H "Cookie: $cookie" -d "name=smoke&role=1" "$url/tokens" | sed -n 's/.*data-new-token>\(mm_[^<]*\)<.*/\1/p')
[ -n "$token" ] || fail "no token was created"
[ "$(internal --header "Authorization: Bearer $token" http://127.0.0.1:8081/api/v1/overview)" = 200 ] || fail "the token does not work"
[ "$(internal --header "Authorization: Bearer $token" http://127.0.0.1:8081/settings)" = 404 ] || fail "the port for programs shows pages"
all_owned "the command line" 65532 65532

echo "== restart with files restored as root"
docker stop "$name" >/dev/null
[ "$(docker inspect -f '{{.State.ExitCode}}' "$name")" = 0 ] || fail "unclean shutdown"
in_volume "chown -R 0:0 /appdata"
start "${config[@]}"
all_owned "restart" 65532 65532
grep -q second@example.com <<<"$(docker exec "$name" /app/mediamanager user list)" || fail "accounts were lost"

echo "== media of another user, read only, with the data directory of before"
docker volume create "$media" >/dev/null
docker run --rm -v "$media:/data" --entrypoint sh "$image" -c '
  set -e
  mkdir -p "/data/films/Tidewater (2015)" "/data/films/Kite Season (2012)" /data/private
  video() { ffmpeg -v error -f lavfi -i "testsrc=size=$1:rate=5:duration=20" -f lavfi -i "sine=duration=20" -c:v "$2" -preset ultrafast -pix_fmt "$3" -c:a aac -metadata:s:a:0 language=eng "$4"; }
  video 1280x720 libx264 yuv420p "/data/films/Tidewater (2015)/Tidewater.2015.720p.mkv"
  video 640x360 libx265 yuv420p10le "/data/films/Tidewater (2015)/Tidewater.2015.360p.mp4"
  video 640x360 libx264 yuv420p "/data/films/Kite Season (2012)/Kite.Season.2012.mkv"
  echo "no video" > "/data/films/Kite Season (2012)/Broken.2012.mkv"
  cp "/data/films/Kite Season (2012)/Kite.Season.2012.mkv" /data/private/Secret.mkv
  ffmpeg -v error -i /data/private/Secret.mkv -an -c copy -movflags frag_keyframe+empty_moov+default_base_moof -f mp4 /data/private/Secret.mp4
  cat > "/data/films/Playlist (2014).mkv" <<XML
<?xml version="1.0"?>
<MPD xmlns="urn:mpeg:dash:schema:mpd:2011" type="static" mediaPresentationDuration="PT20S" profiles="urn:mpeg:dash:profile:isoff-on-demand:2011">
<Period><AdaptationSet mimeType="video/mp4"><Representation id="1" bandwidth="1" width="640" height="360" codecs="avc1.42c00d"><BaseURL>file:///data/private/Secret.mp4</BaseURL></Representation></AdaptationSet></Period></MPD>
XML
  chown -R 1000:1000 /data
  find /data -type d -exec chmod 770 {} + && find /data -type f -exec chmod 660 {} +'
before=$(media_state)
start "${config[@]}" -v "$media:/data:ro"
runs_as 1000
all_owned "the owner of the media" 1000 1000
grep -q second@example.com <<<"$(docker exec "$name" /app/mediamanager user list)" || fail "accounts were lost with the new user"
all_owned "the command line for another user" 1000 1000
sign_in
grep -q films <<<"$(page /folders)" || fail "the folder browser does not list the media"
expect 303 "choosing a folder" -X POST -H "Cookie: $cookie" -d "path=films&role=movies" "$url/folders"
expect 303 "choosing a private folder" -X POST -H "Cookie: $cookie" -d "path=private&role=other" "$url/folders"
scanned
files=$(page /files)
grep -q HEVC <<<"$files" || fail "the scan did not read the technical details"
grep -q 'H\.264' <<<"$files" || fail "the scan did not read every video"
[ "$(count_files)" = 7 ] || fail "the scan found another number of files"
grep -q 'file.failed.invalid\|damaged or not a video\|besch' <<<"$(page "/files?q=Playlist")" || fail "ffprobe followed a playlist to another file"
grep -q Secret <<<"$(docker logs "$name" 2>&1)" && fail "the log names a file of a private folder"
if docker exec -u 1000:1000 "$name" sh -c 'touch /data/films/x' 2>/dev/null; then fail "/data is writable"; fi
[ "$(media_state)" = "$before" ] || fail "the media changed"

echo "== the same media mounted writable stay unchanged as well"
start "${config[@]}" -v "$media:/data"
sign_in
expect 303 "another scan" -X POST -H "Cookie: $cookie" "$url/files/scan"
scanned
[ "$(media_state)" = "$before" ] || fail "the media changed although nothing may write to them"

echo "== chosen user"
start "${config[@]}" -e MM_UID=1200 -e MM_GID=1300 -v "$media:/data:ro"
runs_as 1200
all_owned "the chosen user" 1200 1300
if docker run --rm "${config[@]}" -e MM_UID=0 "$image" >/dev/null 2>&1; then fail "started as root"; fi

echo "== back without media"
start "${config[@]}"
runs_as 65532
all_owned "the way back" 65532 65532
sign_in
grep -q '/data:ro' <<<"$(page /folders)" || fail "the page does not explain how to mount the media"
[ "$(count_files)" = 7 ] || fail "files count as gone while nothing is mounted"

echo "== development mode never starts in the image"
if docker run --rm -e MM_AUTH_MODE=dev "$image" >/dev/null 2>&1; then
  fail "development mode started on a public address"
fi
echo "Container smoke test passed."
