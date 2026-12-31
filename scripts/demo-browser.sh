#!/usr/bin/env bash
# Starts the demo, which only has invented data, and lets a script open it in a browser.
# Usage: scripts/demo-browser.sh <script> [arguments]. CHROME names another browser.
set -euo pipefail

script=${1:?usage: scripts/demo-browser.sh <script> [arguments]}
shift
address=127.0.0.1:${DEMO_PORT:-8099}
work=$(mktemp -d)
demo=
trap '[[ -z $demo ]] || kill "$demo" 2>/dev/null || true; [[ -z $demo ]] || wait "$demo" 2>/dev/null || true; rm -rf "$work"' EXIT

go build -o "$work/demo" ./cmd/demo
"$work/demo" -listen "$address" ${DEMO_EMPTY:+-empty} &
demo=$!
for _ in $(seq 60); do
  kill -0 "$demo" 2>/dev/null || { echo "the demo did not start" >&2; exit 1; }
  curl -sf -o /dev/null "http://$address/healthz" && break
  sleep 0.5
done
node "$script" "http://$address" "$@"
