#!/usr/bin/env bash
set -euo pipefail

config="$(mktemp)"
trap 'rm "$config"' EXIT
if sudo test -f /etc/docker/daemon.json; then
  sudo cat /etc/docker/daemon.json
else
  echo '{}'
fi | jq '. + {"registry-mirrors": ["https://mirror.gcr.io"]}' > "$config"
sudo mkdir -p /etc/docker
sudo install -m 0644 "$config" /etc/docker/daemon.json
sudo systemctl restart docker
