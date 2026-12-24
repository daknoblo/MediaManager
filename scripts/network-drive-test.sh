#!/usr/bin/env bash
# Moves and deletes files on a real network drive: a Samba server and the Linux client in
# one container, with the options such a drive usually has. The connection breaks at
# random while something is going on. Needs Docker with --privileged and the kernel
# module cifs (sudo modprobe cifs). Only touches directories inside the container.
set -euo pipefail

cd "$(dirname "$0")/.."
docker=${DOCKER:-docker}
image=${SMOKE_HELPER_IMAGE:-docker.io/library/alpine:3}
arch=$($docker run --rm "$image" uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')
tests=$(mktemp -d "${TMPDIR:-/tmp}/mm-network.XXXXXX")
trap 'rm -rf "$tests"' EXIT
for package in fileops sorting; do
  GOOS=linux GOARCH=$arch CGO_ENABLED=0 go test -c -o "$tests/$package.test" "./internal/$package"
done

cat > "$tests/run.sh" <<'RUN'
set -eu
apk add -q --no-cache samba cifs-utils
mkdir -p /share /mnt/drive
adduser -D -H tester
printf 'test\ntest\n' | smbpasswd -a -s tester >/dev/null
cat > /etc/samba/smb.conf <<CONF
[global]
  server min protocol = SMB3_11
[media]
  path = /share
  read only = no
  valid users = tester
  force user = root
CONF
smbd -D
sleep 1
mount -t cifs //127.0.0.1/media /mnt/drive -o vers=3.1.1,nounix,serverino,soft,echo_interval=1,username=tester,password=test,uid=0,gid=0
grep cifs /proc/mounts
cd /tmp
export MM_TEST_DRIVE=/mnt/drive
export MM_TEST_BREAK='pkill -9 smbd; (sleep 1; smbd -D) >/dev/null 2>&1 &'
/tests/fileops.test -test.timeout 30m "$@"
sleep 2
/tests/sorting.test -test.timeout 30m
RUN
$docker run --rm --privileged -v "$tests:/tests:ro" "$image" sh /tests/run.sh "$@"
echo "Network drive test passed."
