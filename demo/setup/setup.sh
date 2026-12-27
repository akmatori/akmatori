#!/bin/sh
# Talks to the Akmatori API for demo.sh. usage: setup.sh start [--llm] | remove
set -eu

API=http://akmatori-api:3000
HOST=media-01
# The agent sees these two names. They must not say that this is a demo.
CONNECTOR=media-servers
SOURCE=media-monitoring

die() { echo "ERROR: $*" >&2; exit 1; }
step() { echo; echo "==> $*"; }

ask() { # ask <text>; prints the typed value
  [ -t 0 ] || die "no terminal to ask for: $1 (see the variables in demo.sh)"
  printf '%s: ' "$1" >&2
  read -r value
  printf '%s' "$value"
}
ask_hidden() {
  [ -t 0 ] || die "no terminal to ask for: $1 (see the variables in demo.sh)"
  stty -echo; printf '%s: ' "$1" >&2
  read -r value; stty echo
  echo >&2
  printf '%s' "$value"
}

pick() { # pick <value from the environment> <stored value> <text>
  if [ -n "$1" ]; then printf '%s' "$1"; return; fi
  typed=
  [ ! -t 0 ] || typed=$(ask "$3${2:+, Enter for $2}")
  printf '%s' "${typed:-$2}"
}

: > /tmp/auth
request() { # request <method> <path> [json]; sets $code, the answer is in /tmp/answer
  code=$(printf '%s' "${3:-}" | curl -s --noproxy '*' -m 60 -o /tmp/answer -w '%{http_code}' \
    -X "$1" -H @/tmp/auth -H 'Content-Type: application/json' ${3:+--data-binary @-} "$API$2") || code=000
}
api() { # like request, but prints the answer and stops on an error
  : > /tmp/answer
  request "$@"
  case $code in
    2*) cat /tmp/answer ;;
    *) die "$1 $2 answered $code: $(head -c 500 /tmp/answer)" ;;
  esac
}
wait_for() { # wait_for <seconds> <text> <command>...
  left=$1; text=$2; shift 2
  until "$@"; do
    left=$((left - 2)); [ "$left" -gt 0 ] || die "timeout: $text $(cat /tmp/ssh-error 2>/dev/null)"
    sleep 2
  done
}

# --- Akmatori: password, LLM, worker -----------------------------------------

api_up() { request GET /auth/setup-status; [ "$code" = 200 ]; }

login() {
  wait_for 120 "the Akmatori API does not answer" api_up
  if [ "$(jq -r .setup_required /tmp/answer)" = true ]; then
    password=${AKMATORI_PASSWORD:-}
    while [ -z "$password" ]; do
      password=$(ask_hidden "Choose an admin password for Akmatori (at least 8 characters)")
      if [ "${#password}" -lt 8 ]; then echo "Too short."; password=; continue; fi
      [ "$password" = "$(ask_hidden "Type it again")" ] || { echo "Not the same."; password=; }
    done
    answer=$(P=$password jq -n '{password: env.P, confirm_password: env.P}')
    answer=$(api POST /auth/setup "$answer")
    echo "Admin password set. User name: admin"
  else
    password=${AKMATORI_PASSWORD:-}
    [ -n "$password" ] || password=$(ask_hidden "Akmatori admin password")
    request POST /auth/login "$(P=$password jq -n '{username: "admin", password: env.P}')"
    [ "$code" = 200 ] || die "login failed ($code): $(head -c 300 /tmp/answer)"
    answer=$(cat /tmp/answer)
  fi
  echo "Authorization: Bearer $(printf '%s' "$answer" | jq -r .token)" > /tmp/auth
}

choose_llm() {
  all=$(api GET /api/settings/llm)
  active=$(printf '%s' "$all" | jq -r '.active_id as $id | .configs[]
    | select(.id == $id and .is_configured) | "\(.provider) / \(.model)"')
  if [ -z "${LLM_API_KEY:-}" ] && [ -n "$active" ] && [ "${1:-}" != --llm ]; then
    echo "Akmatori uses $active (choose again: demo.sh start --llm)"
    return
  fi

  provider=${LLM_PROVIDER:-}
  if [ -z "$provider" ]; then
    echo "Which LLM should investigate? Its provider bills you for the calls."
    echo "  1 Anthropic   2 OpenAI   3 Google   4 OpenRouter   5 another OpenAI-compatible endpoint"
  fi
  while [ -z "$provider" ]; do
    number=$(ask "Number")
    case $number in
      1) provider=anthropic ;; 2) provider=openai ;; 3) provider=google ;;
      4) provider=openrouter ;; 5) provider=custom ;;
    esac
  done
  row=$(printf '%s' "$all" | jq -c --arg p "$provider" '[.configs[] | select(.provider == $p)][0] // empty')
  [ -n "$row" ] || die "Akmatori has no LLM configuration for '$provider'. Add one in Settings, AI models."
  url=${LLM_BASE_URL:-}
  if [ "$provider" = custom ]; then
    url=$(pick "$url" "$(printf '%s' "$row" | jq -r '.base_url // ""')" "Base URL (like http://192.168.1.10:8000/v1)")
    [ -n "$url" ] || die "no base URL given"
  fi
  key=${LLM_API_KEY:-}
  while [ -z "$key" ]; do key=$(ask_hidden "API key (stored only in your Akmatori)"); done
  model=$(pick "${LLM_MODEL:-}" "$(printf '%s' "$row" | jq -r .model)" "Model")
  [ -n "$model" ] || die "no model given"

  id=$(printf '%s' "$row" | jq -r .id)
  body=$(K=$key M=$model U=$url jq -n '{api_key: env.K, model: env.M} + (if env.U == "" then {} else {base_url: env.U} end)')
  answer=$(api PUT "/api/settings/llm/$id" "$body")
  answer=$(api PUT "/api/settings/llm/$id/activate")
  echo "Akmatori uses $provider / $model"
}

worker_up() { request GET /api/system/status; [ "$(jq -r .worker.connected /tmp/answer 2>/dev/null)" = true ]; }

# --- What the demo creates in Akmatori ---------------------------------------

drop_old() { # closes earlier demo incidents and deletes both connectors
  sources=$(api GET /api/alert-sources)
  for source in $(printf '%s' "$sources" | jq -r --arg n "$SOURCE" '.[] | select(.name == $n) | .uuid'); do
    open=$(api GET "/api/incidents?per_page=200")
    for id in $(printf '%s' "$open" | jq -r --arg s "$source" \
        '.data[] | select(.source_uuid == $s and .status != "closed" and .status != "merged") | .uuid'); do
      answer=$(api POST "/api/incidents/$id/close" '{"confirm": true}')
      echo "closed earlier incident $id"
    done
    answer=$(api DELETE "/api/alert-sources/$source")
    echo "removed alert connector $SOURCE"
  done
  tools=$(api GET /api/tools)
  for id in $(printf '%s' "$tools" | jq -r --arg n "$CONNECTOR" '.[] | select(.logical_name == $n) | .id'); do
    answer=$(api DELETE "/api/tools/$id")
    echo "removed SSH connector $CONNECTOR"
  done
}

connect_host() { # new key, read-only SSH connector, alert connector
  rm -f /tmp/key /tmp/key.pub
  ssh-keygen -q -t ed25519 -N '' -C media -f /tmp/key
  cp /tmp/key.pub /keys/media && chmod 644 /keys/media

  types=$(api GET /api/tool-types)
  type=$(printf '%s' "$types" | jq '.[] | select(.name == "ssh") | .id')
  body=$(jq -n --argjson t "$type" --arg n "$CONNECTOR" --arg h "$HOST" '{tool_type_id: $t, name: $n, logical_name: $n,
    settings: {ssh_hosts: [{hostname: $h, address: $h, user: "media", port: 22, allow_write_commands: false}]}}')
  tool=$(api POST /api/tools "$body")
  body=$(jq -n --rawfile k /tmp/key '{name: "media", private_key: $k, is_default: true}')
  answer=$(api POST "/api/tools/$(printf '%s' "$tool" | jq -r .id)/ssh-keys" "$body")
  echo "SSH connector $CONNECTOR: media@$HOST, read-only, new key"

  secret=$(head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n')
  body=$(S=$secret jq -n --arg n "$SOURCE" '{source_type_name: "alertmanager", name: $n, webhook_secret: env.S}')
  source=$(api POST /api/alert-sources "$body")
  source=$(printf '%s' "$source" | jq -r .uuid)
  echo "alert connector $SOURCE (Prometheus Alertmanager)"
}

uploads_fail() { # the last 10 uploads on the host answered HTTP 500
  n=$(ssh -i /tmp/key -o BatchMode=yes -o ConnectTimeout=5 -o LogLevel=ERROR -o StrictHostKeyChecking=no \
    -o UserKnownHostsFile=/dev/null "media@$HOST" tail -n 10 /var/log/media/upload-api.log 2>/tmp/ssh-error \
    | grep -c ' 500 ') || true
  [ "$n" = 10 ]
}

send_alert() {
  body=$(jq -n --arg h "$HOST" --arg now "$(date -u +%FT%TZ)" \
    --arg f "$(head -c 8 /dev/urandom | od -An -tx1 | tr -d ' \n')" '
    {alertname: "UploadErrorRateHigh", instance: $h, job: "upload-api", severity: "critical"} as $labels
    | {version: "4", status: "firing", groupKey: "{}:{alertname=\"UploadErrorRateHigh\"}",
       groupLabels: {alertname: "UploadErrorRateHigh"}, commonLabels: $labels, commonAnnotations: {},
       alerts: [{status: "firing", labels: $labels, startsAt: $now, fingerprint: $f, annotations: {
         summary: "More than 90% of uploads to upload-api fail with HTTP 500",
         description: "Partners cannot deliver media files. GET /healthz still answers 200. upload-api listens on 127.0.0.1:8085, services are in /srv/media, logs in /var/log/media."}}]}')
  code=$(printf '%s' "$body" | curl -s --noproxy '*' -m 60 -o /tmp/answer -w '%{http_code}' \
    -H "X-Alertmanager-Secret: $secret" -H 'Content-Type: application/json' --data-binary @- "$API/webhook/alert/$source") || code=000
  [ "$code" = 200 ] || die "the webhook answered $code: $(cat /tmp/answer)"
  printf '%s' "$body" | jq -r '.alerts[0] | "\(.labels.alertname) on \(.labels.instance): \(.annotations.summary)"'
}

incident_open() {
  request GET "/api/incidents?per_page=50"
  [ "$code" = 200 ] || return 1
  incident=$(jq -r --arg s "$source" '[.data[] | select(.source_uuid == $s)][0].uuid // empty' /tmp/answer)
  [ -n "$incident" ]
}

watch() { # prints the report when the investigation ends
  began=$(date +%s); shown=0
  while :; do
    request GET "/api/incidents/$incident"
    status=$(jq -r .status /tmp/answer 2>/dev/null) || status=
    case $status in ''|pending|running|diagnosed) ;; *) break ;; esac
    passed=$(($(date +%s) - began))
    if [ $((passed - shown)) -ge 30 ]; then echo "    still investigating, $passed s"; shown=$passed; fi
    sleep 3
  done
  step "Akmatori's report"
  jq -r '.response // "(no answer)"' /tmp/answer
  echo
  if [ "$status" = failed ]; then
    die "the investigation failed. If the API key or the model is wrong, run: demo/demo.sh start --llm"
  fi
}

# --- Commands ----------------------------------------------------------------

case ${1:-} in
  start)
    step "Akmatori login"; login
    step "LLM"; choose_llm "${2:-}"
    wait_for 120 "the agent worker is not connected, see: docker logs akmatori-agent" worker_up
    step "Connect the server $HOST"; drop_old; connect_host
    step "Wait until uploads fail on $HOST (one to two minutes)"
    wait_for 600 "uploads do not fail, or no SSH access." uploads_fail
    echo "the last 10 uploads failed"
    step "Send the alert"; send_alert
    wait_for 180 "no incident, see: docker logs akmatori-api" incident_open
    step "Akmatori investigates. Watch it live (user name admin):"
    echo "    ${AKMATORI_URL:-http://localhost:8080}/incidents/$incident"
    echo "    The report also appears here. Ctrl-C stops only this output.
    Then compare it with: demo/demo.sh answer"
    watch
    ;;
  remove)
    step "Akmatori login"; login
    drop_old
    ;;
  *) die "usage: setup.sh start [--llm] | remove" ;;
esac
