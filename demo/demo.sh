#!/bin/sh
# Akmatori investigates a broken server on your own machine.
#
#   demo.sh start          start the server, connect it, send the alert, show the report
#   demo.sh start --llm    the same, but choose the LLM again
#   demo.sh answer         print the true cause: read it after the report
#   demo.sh remove         remove the server and its connectors, keep Akmatori
#   demo.sh remove --all   remove Akmatori too, with all its data (--yes: do not ask)
#
# "start" asks for what is missing. To run it without questions, set:
#   AKMATORI_PASSWORD, LLM_PROVIDER (anthropic, openai, google, openrouter, custom),
#   LLM_API_KEY, and if needed LLM_MODEL and LLM_BASE_URL
#
# The alert is handled like a real one: a connected Slack gets a message. On a
# second start the agent may find its earlier report. For a fresh try, use
# "remove --all" and install Akmatori again.
# Needs: Docker with Compose v2 and a running Akmatori (quick start in the README).
set -eu

here=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
die() { echo "ERROR: $*" >&2; exit 1; }
demo() { docker compose -f "$here/docker-compose.yml" --profile setup "$@"; }
running() { [ "$(docker inspect -f '{{.State.Running}}' "$1" 2>/dev/null)" = true ]; }
setup() {
  if [ -t 0 ] && [ -t 1 ]; then tty=; else tty=-T; fi
  demo run --rm $tty setup "$@"
}

start() {
  if ! running akmatori-api || ! running akmatori-proxy; then
    die "Akmatori is not running. First do the quick start in the README up to 'docker compose up -d'."
  fi
  port=$(docker port akmatori-proxy 80/tcp | head -n 1)
  export AKMATORI_URL="http://localhost:${port##*:}"
  echo "==> Build and start the server (slower the first time)"
  demo build --quiet
  demo up -d --force-recreate media-01
  setup start "$@"
  echo "Was it right? Compare: $0 answer"
}

remove_demo() {
  demo down -v --rmi all --remove-orphans
}

remove_all() {
  dir=$(docker inspect -f '{{index .Config.Labels "com.docker.compose.project.working_dir"}}' akmatori-api 2>/dev/null) ||
    dir=$(dirname "$here")
  [ -f "$dir/docker-compose.yml" ] || die "no docker-compose.yml in $dir: run this from your Akmatori folder"
  echo "This deletes Akmatori in $dir: its containers, its images, and ALL its data"
  echo "(database, settings, API keys, incidents, $dir/akmatori_data)."
  if [ "${1:-}" != --yes ]; then
    printf 'Type yes to go on: '; read -r reply
    [ "$reply" = yes ] || die "nothing was removed"
  fi
  remove_demo
  (cd "$dir" && docker compose down -v --remove-orphans)
  # The files belong to the user of the containers, so a container deletes them.
  if [ -d "$dir/akmatori_data" ]; then
    docker run --rm -v "$dir/akmatori_data:/data" alpine:3.19 find /data -mindepth 1 -delete
    rmdir "$dir/akmatori_data"
  fi
  images=$(docker images -q --filter 'reference=ghcr.io/akmatori/*' | sort -u)
  # shellcheck disable=SC2086 # one argument per image
  [ -z "$images" ] || docker rmi -f $images > /dev/null || true
  echo "Removed. Left: the folder $dir, the public images (alpine, nginx, postgres)"
  echo "and Docker's build cache (delete it with: docker builder prune)."
}

case "${1:-} ${2:-}" in
  "start ") start ;;
  "start --llm") start --llm ;;
  "answer ") cat "$here/answer.txt" ;;
  "remove ")
    if running akmatori-api; then
      setup remove
      left="Its closed incidents stay in Akmatori."
    else
      left="Akmatori is not running: delete its connectors media-servers and media-monitoring yourself."
    fi
    remove_demo
    echo "Removed the demo server. $left" ;;
  "remove --all") remove_all "${3:-}" ;;
  *) sed -n '2,/^set /{/^set /d;s/^# \{0,1\}//;p;}' "$0"; exit 2 ;;
esac
