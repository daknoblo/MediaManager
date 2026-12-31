#!/usr/bin/env bash
# Starts the image the way an installation does and checks what a unit test
# cannot: ownership of ./appdata, giving up root, the setup page, the refusal of
# unsigned requests, the emergency sign-in, reading media without changing it, showing
# what sorting would do, and sorting once an administrator has switched that on.
set -euo pipefail

image=${1:-mediamanager-smoke:local}
helper=${SMOKE_HELPER_IMAGE:-docker.io/library/alpine:3}
suffix=$$
name=mediamanager-smoke-$suffix
volume=mediamanager-smoke-$suffix
media=mediamanager-smoke-media-$suffix
catalog=mediamanager-smoke-catalog-$suffix
network=mediamanager-smoke-$suffix

cleanup() {
  status=$?
  trap - EXIT
  if [ "$status" -ne 0 ]; then docker logs "$name" 2>&1 || true; fi
  docker rm -f "$name" "$catalog" >/dev/null 2>&1 || true
  docker volume rm "$volume" "$media" "$catalog" >/dev/null 2>&1 || true
  docker network rm "$network" >/dev/null 2>&1 || true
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
post() { # path, fields; prints where it leads
  local to=$1; shift
  curl -fsS -o /dev/null -w '%{redirect_url}' -H "Cookie: $cookie" "$@" "$url$to" | sed "s|^$url||"
}
# What the form of an entry sends if nothing is changed in it.
order() {
  local html i=0 path
  html=$(page "$1")
  printf '%s\n' --data-urlencode "signature=$(sed -n 's/.*name="signature" value="\([^"]*\)".*/\1/p' <<<"$html")"
  while read -r path; do
    printf '%s\n' --data-urlencode "path=$path" --data-urlencode "action.$i=$(grep -o "name=\"action.$i\".*" <<<"$html" | grep -o 'value="[a-z]*" selected' | head -n1 | cut -d'"' -f2)"
    i=$((i + 1))
  done < <(grep -o 'name="path" value="[^"]*"' <<<"$html" | cut -d'"' -f4)
}
sort_entry() { # name, further fields; prints the page of the plan
  local id field fields=(); id=$(entry "$1"); shift
  while IFS= read -r field; do fields+=("$field"); done < <(order "/intake/$id")
  post "/intake/$id/sort" "${fields[@]}" "$@"
}
entry() { page "/intake?show=$(state_of "$1")" | tr '\n' ' ' | grep -o "href=\"/intake/[0-9]*\">$1<" | grep -o '[0-9]*' | head -n1; }
state_of() {
  local show
  for show in review certain waiting "done"; do
    if grep -q ">$1<" <<<"$(page "/intake?show=$show")"; then echo "$show"; return; fi
  done
}
wait_for() { # what, command
  local what=$1; shift
  for _ in $(seq 100); do
    if "$@"; then return 0; fi
    sleep 1
  done
  fail "never: $what"
}
is_state() { [ "$(state_of "$1")" = "$2" ]; }
finished() { grep -q 'data-step-state="done"' <<<"$(page "$1")" && ! grep -q 'data-step-state="\(planned\|working\)"' <<<"$(page "$1")"; }
in_media() { docker run --rm -v "$media:/data" "$helper" sh -c "$1"; }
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
grep -q 'admin@example.com .*admin' <<<"$(docker exec "$name" /app/mediamanager user list)" || fail "the administrator is missing"
docker exec "$name" /app/mediamanager user set-role second@example.com user wish
sign_in
expect 200 "users page with the session" -H "Cookie: $cookie" "$url/users"
expect 403 "second use of the link" "$url$used"
token=$(curl -fsS -H "Cookie: $cookie" -d "name=smoke&module=library.view" "$url/tokens" | sed -n 's/.*data-new-token>\(mm_[^<]*\)<.*/\1/p')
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
grep -q 'second@example.com .*user .*wish' <<<"$(docker exec "$name" /app/mediamanager user list)" || fail "accounts or modules were lost"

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

echo "== downloads and a catalog of titles"
docker network create "$network" >/dev/null
docker volume create "$catalog" >/dev/null
docker run -i --rm -v "$catalog:/c" "$helper" sh -c '
  apk add -q --no-cache openssl
  openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 2 -subj /CN=api.themoviedb.org \
    -addext subjectAltName=DNS:api.themoviedb.org -keyout /c/key.pem -out /c/cert.pem 2>/dev/null
  chmod 644 /c/*.pem; cat > /c/catalog.py' <<'PYTHON'
import http.server, json, ssl, urllib.parse
titles = {1: ("Tidewater", "2015-01-01"), 2: ("Kite Season", "2012-01-01"), 3: ("Paper Harbour", "2018-01-01")}
class Catalog(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        url = urllib.parse.urlparse(self.path)
        words = urllib.parse.parse_qs(url.query).get("query", [""])[0].lower()
        movie = lambda i: {"id": i, "title": titles[i][0], "original_title": titles[i][0], "original_language": "en", "release_date": titles[i][1], "runtime": 0}
        number = url.path.rsplit("/", 1)[-1]
        if url.path == "/3/search/movie":
            answer = {"results": [movie(i) for i in titles if titles[i][0].lower() == words]}
        elif url.path.startswith("/3/movie/") and number.isdigit() and int(number) in titles:
            answer = movie(int(number))
        else:
            answer = {"results": [], "genres": []}
        self.send_response(200); self.end_headers(); self.wfile.write(json.dumps(answer).encode())
    def log_message(self, *a): pass
server = http.server.HTTPServer(("", 443), Catalog)
tls = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER); tls.load_cert_chain("/c/cert.pem", "/c/key.pem")
server.socket = tls.wrap_socket(server.socket, server_side=True)
server.serve_forever()
PYTHON
docker run -d --name "$catalog" --network "$network" --network-alias api.themoviedb.org -v "$catalog:/c:ro" "${SMOKE_PYTHON_IMAGE:-docker.io/library/python:3-alpine}" python /c/catalog.py >/dev/null
in_media '
  set -e
  mkdir -p /data/loading/Paper.Harbour.2018.1080p.WEB.x264-GRP/Subs /data/loading/Tidewater.2015.1080p.WEB.x264-GRP
  cd /data/loading
  cp "/data/films/Tidewater (2015)/Tidewater.2015.720p.mkv" Paper.Harbour.2018.1080p.WEB.x264-GRP/Paper.Harbour.2018.1080p.WEB.x264-GRP.mkv
  echo 1 > Paper.Harbour.2018.1080p.WEB.x264-GRP/Paper.Harbour.2018.1080p.WEB.x264-GRP.de.srt
  cp "/data/films/Tidewater (2015)/Tidewater.2015.720p.mkv" Tidewater.2015.1080p.WEB.x264-GRP/Tidewater.2015.1080p.WEB.x264-GRP.mkv
  echo more >> Tidewater.2015.1080p.WEB.x264-GRP/Tidewater.2015.1080p.WEB.x264-GRP.mkv
  chown -R 1000:1000 /data/loading; chmod -R u+rwX,g+rwX /data/loading'
before=$(media_state)
online=("${config[@]}" --network "$network" -v "$catalog:/ca:ro" -e SSL_CERT_FILE=/ca/cert.pem)
fresh=Paper.Harbour.2018.1080p.WEB.x264-GRP
known=Tidewater.2015.1080p.WEB.x264-GRP
small() { page /versions | tr '\n' ' ' | grep -o 'name="file" value="[0-9]*"/*>[^>]*>Tidewater.2015.360p' | grep -o 'value="[0-9]*"' | grep -o '[0-9]*'; }

# Everything a person can ask for, and nothing may change.
try_everything() {
  local plan file
  for plan in "$(sort_entry "$fresh")" "$(sort_entry "$known" -d clash.0=replace)" "$(sort_entry "$known" -d clash.0=both)" "$(sort_entry "$known" -d clash.0=discard)"; do
    [[ $plan == /plans/* ]] || fail "sorting shows no plan but $plan"
    grep -q 'data-step=' <<<"$(page "$plan")" || fail "$plan shows no steps"
    post "$plan/confirm" -d x=1 >/dev/null
  done
  file=$(small)
  [ -n "$file" ] || fail "the version to delete is missing"
  plan=$(post /versions/removal -d "file=$file")
  [[ $plan == /plans/* ]] || fail "deleting a version shows no plan but $plan"
  post "$plan/confirm" -d x=1 >/dev/null
  grep -q data-outcome <<<"$(page /intake/compare)" || fail "the comparison remembers nothing"
  sleep 3
  [ "$(media_state)" = "$before" ] || { diff <(echo "$before") <(media_state) || true; fail "$1: the media changed"; }
}

echo "== everything can be tried with media that are mounted for reading only"
start "${online[@]}" -v "$media:/data:ro"
sign_in
expect 200 "key for the catalog" -X POST -H "Cookie: $cookie" -d "tab=metadata&tmdb_api_key=smoke&tmdb_language=en-US&tmdb_region=DE" "$url/settings"
expect 303 "choosing the download folder" -X POST -H "Cookie: $cookie" -d "path=loading&role=download" "$url/folders"
expect 303 "scan with titles" -X POST -H "Cookie: $cookie" "$url/files/scan"
scanned
post /settings/sorting -d "threshold=90&quiet=1&rescan=1" >/dev/null
wait_for "the download is recognized" is_state "$fresh" certain
wait_for "the other download is recognized" is_state "$known" review
grep -q 'data-preview="read_only"' <<<"$(page /intake)" || fail "the page does not say that the media are read only"
try_everything "read only, preview mode"
[ "$(post /settings/safety -d sure=1)" = "/settings/safety?done=saved" ] || fail "the preview mode cannot be switched off"
try_everything "read only, preview mode off"
[ "$(post /settings/safety -d what_if=1)" = "/settings/safety?done=saved" ] || fail "the preview mode cannot be switched on"

echo "== the same with writable media in preview mode"
start "${online[@]}" -v "$media:/data"
sign_in
wait_for "the download is still recognized" is_state "$fresh" certain
grep -q 'data-preview="what_if"' <<<"$(page /intake)" || fail "the page does not say that the preview mode is on"
try_everything "writable, preview mode"

echo "== sorting and deleting after an administrator has switched the preview mode off"
[ "$(post /settings/safety -d x=1)" = "/settings/safety?error=sure" ] || fail "the preview mode was switched off by accident"
[ "$(post /settings/safety -d sure=1)" = "/settings/safety?done=saved" ] || fail "the preview mode cannot be switched off"
sleep 65
[ "$(media_state)" = "$before" ] || fail "files were changed although nobody asked"
content() { in_media "cd /data && find . -type f -exec md5sum {} +" | sort; }
was=$(content)
plan=$(sort_entry "$fresh"); plan=${plan%%\?*}
wait_for "sorted" finished "$plan"
in_media "[ -f '/data/films/Paper Harbour (2018)/$fresh.mkv' ] && [ -f '/data/films/Paper Harbour (2018)/$fresh.de.srt' ] && [ ! -e /data/loading/$fresh ]" || fail "the download was not sorted"
plan=$(sort_entry "$known" -d clash.0=both); plan=${plan%%\?*}
wait_for "sorted next to the others" finished "$plan"
[ "$(content | cut -d' ' -f1 | sort)" = "$(cut -d' ' -f1 <<<"$was" | sort)" ] || fail "a file was lost or changed while it was moved"
scanned
file=$(small)
plan=$(post /versions/removal -d "file=$file")
[ "$(content | wc -l)" -eq "$(wc -l <<<"$was")" ] || fail "a version was deleted without confirmation"
post "$plan/confirm" -d x=1 >/dev/null
wait_for "deleted" finished "$plan"
[ "$(content | wc -l)" -eq $(($(wc -l <<<"$was") - 1)) ] || fail "not exactly one version was deleted"
in_media "[ -z \"\$(find /data -name '.mm-*')\" ]" || fail "something is left behind"
kept=$(count_files)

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
grep -q '/data' <<<"$(page /folders)" || fail "the page does not explain how to mount the media"
[ "$(count_files)" = "$kept" ] || fail "files count as gone while nothing is mounted"

echo "== development mode never starts in the image"
if docker run --rm -e MM_AUTH_MODE=dev "$image" >/dev/null 2>&1; then
  fail "development mode started on a public address"
fi
echo "Container smoke test passed."
