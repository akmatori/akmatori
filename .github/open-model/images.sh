#!/bin/bash
# One line per image: name, id, sha256 of its layers and settings. usage: images.sh <image>...
set -euo pipefail
for image in "$@"; do
  id=$(docker image inspect -f '{{.Id}}' "$image")
  content=$(docker image inspect -f '{{json .RootFS.Layers}} {{json .Config.Env}} {{json .Config.Entrypoint}} {{json .Config.Cmd}} {{json .Config.User}} {{json .Config.WorkingDir}}' "$image" | sha256sum)
  echo "$image $id ${content%% *}"
done
