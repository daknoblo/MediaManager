#!/usr/bin/env bash
# The example must stay valid, publish the port on loopback only and mount
# nothing but ./appdata.
set -euo pipefail

file=deploy/docker-compose.example.yml
docker compose --env-file /dev/null -f "$file" config --format json | jq -e '
  (.services | keys) == ["mediamanager"] and
  (.services.mediamanager
    | .image == "ghcr.io/daknoblo/mediamanager:latest"
    and (.ports | map({host_ip, target})) == [{host_ip: "127.0.0.1", target: 8080}]
    and (.volumes | map({type, target})) == [{type: "bind", target: "/appdata"}]
    and (.networks | keys) == ["docker_global"])
  and .networks.docker_global.external' >/dev/null
echo "Compose example is valid."
