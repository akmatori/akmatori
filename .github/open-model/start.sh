#!/bin/bash
# Starts Akmatori in ./akmatori from the images that the job "build" made, and
# checks that the containers run exactly these images.
# usage: start.sh <folder of the artifact> <commit of the build>
set -euo pipefail
from=$1 commit=$2
here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)

(cd "$from" && sha256sum -c files.sha256)
[ "$(cat "$from/commit.txt")" = "$commit" ]
echo "BUILD COMMIT $commit"
zstd -dc "$from/images.tar.zst" | docker load
mapfile -t images < <(cut -d' ' -f1 "$from/images.txt")
[ "${#images[@]}" = 4 ]
echo "== images: name, id, sha256 of layers and settings"
bash "$here/images.sh" "${images[@]}" | tee loaded.txt
echo "== the same in the build job"; cat "$from/images.txt"
diff <(cut -d' ' -f1,3 loaded.txt) <(cut -d' ' -f1,3 "$from/images.txt")
echo "SAME CONTENT as in the build job"
if diff loaded.txt "$from/images.txt"; then echo "SAME IDS as in the build job"; else echo "other ids, same content"; fi

mkdir -p akmatori/proxy
cp "$from/docker-compose.yml" akmatori/
cp "$from/nginx.conf" akmatori/proxy/
cd akmatori
# A tag that exists only on this machine, so that nothing can be pulled instead.
echo "AKMATORI_VERSION=${images[0]##*:}" > .env
docker compose pull --quiet postgres proxy init-dirs
docker compose up -d --pull missing --quiet-pull
docker compose images
echo "== containers: name, image, image id"
for c in akmatori-api akmatori-mcp-gateway akmatori-agent akmatori-frontend; do
  line=$(docker inspect -f '{{.Config.Image}} {{.Image}}' "$c")
  echo "CONTAINER $c $line"
  cut -d' ' -f1,2 ../loaded.txt | grep -qxF "$line" || { echo "ERROR: $c does not run a built image"; exit 1; }
done
echo "ALL 4 CONTAINERS RUN THE BUILT IMAGES"
