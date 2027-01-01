#!/usr/bin/env bash
# One-time model seeding. This is the ONLY step that needs internet access.
#
#   ./seed.sh
#
set -euo pipefail
cd "$(dirname "$0")"

# docker compose reads .env on its own; a bash script does not, and the API key
# has to be shared between the two. Load .env.local after .env so it wins,
# mirroring the Makefile.
set -a
[ -f .env ] && . ./.env
[ -f .env.local ] && . ./.env.local
set +a

# --env-file replaces the default .env auto-load, so pass both explicitly; the
# local file is optional.
ENV_FILES=(--env-file .env)
[ -f .env.local ] && ENV_FILES+=(--env-file .env.local)
SEED=("${ENV_FILES[@]}" -f compose.yml -f compose.seed.yml)

# The router answers /health as soon as it is up, with no model loaded yet; the
# presets are downloaded and loaded by load-on-startup in compose/models.ini.
# Docker does not restart anything for an unhealthy container, so waiting on the
# status eventually going green is correct, and --wait would not be.
wait_ready() {
  local name="$1" timeout="${2:-600}" waited=0 status
  printf '  waiting on %s ' "$name"
  while :; do
    status=$(docker inspect --format '{{if .State.Health}}{{.State.Health.Status}}{{else}}none{{end}}' "$name" 2>/dev/null || echo gone)
    case "$status" in
      healthy) echo "healthy"; return 0 ;;
      none)    echo "no health check, assuming up"; return 0 ;;
      gone)    echo "container missing"; return 1 ;;
    esac
    if (( waited >= timeout )); then echo "still $status after ${timeout}s -- check 'docker logs $name'"; return 1; fi
    printf '.'
    sleep 10
    waited=$((waited + 10))
  done
}

# A preset counts as seeded once the router reports it as loaded. Read that from
# the router's control endpoint /models (not /v1/models: that one lists every
# preset even when nothing has been downloaded, so it also matches an empty
# cache). The JSON is one line, so split it into one line per model first.
model_state() {
  docker exec va-llm wget -qO- --header="Authorization: Bearer ${LLM_API_KEY:-sk-xxxx}" \
      "http://127.0.0.1:11434/models" 2>/dev/null \
    | sed 's/{"id":"/\n{"id":"/g' \
    | grep -m1 "\"id\":\"$1\"" \
    | grep -o '"value":"[a-z]*"' | head -1 | cut -d'"' -f4
}

# Ask the router to load a preset. load-on-startup normally already did this;
# sending it again is a no-op when the model is loading or loaded, and it is what
# recovers a download that failed while the router was up.
trigger_model() {
  docker exec va-llm wget -qO- --header="Authorization: Bearer ${LLM_API_KEY:-sk-xxxx}" \
      --header='Content-Type: application/json' --post-data="{\"model\":\"$1\"}" \
      "http://127.0.0.1:11434/models/load" >/dev/null 2>&1 || true
}

# How often the router reported an instance of this preset dying. llama.cpp
# reports a signal-killed child as "exited with status 1", with no other trace.
crash_count() {
  docker logs va-llm 2>&1 | grep -c "instance name=$1 exited with status" || true
}

# Keep the names in sync with compose/models.ini.
wait_model() {
  local model="$1" timeout="${2:-3600}" waited=0 state crashes baseline
  baseline=$(crash_count "$model")
  printf '  waiting on model %s ' "$model"
  trigger_model "$model"
  while :; do
    state=$(model_state "$model")
    if [ "$state" = "loaded" ]; then echo "loaded"; return 0; fi
    # A model whose download failed is never retried by the router; nudge it.
    [ "$state" = "failed" ] && trigger_model "$model"
    # An instance that keeps dying never loads. One crash is tolerated: the
    # nudge above recovers an interrupted download.
    crashes=$(crash_count "$model")
    if (( crashes >= baseline + 2 )); then
      echo
      docker logs va-llm 2>&1 | grep "instance name=$model exited with status" |
          tail -2 | sed 's/^/    /'
      echo "  model $model died while loading: status 1 means it was killed by a"
      echo "  signal, usually the memory limit (see 'c' in compose/models.ini)"
      return 1
    fi
    if (( waited >= timeout )); then
      echo "still '${state:-unknown}' after ${timeout}s -- check 'docker logs va-llm'"
      return 1
    fi
    printf '.'
    sleep 10
    waited=$((waited + 10))
  done
}

echo "==> starting the llama.cpp router with downloads enabled (~2.6 GB of GGUFs)"
docker compose "${SEED[@]}" up -d llm

wait_ready va-llm 600
for model in qwen3 asr tts tts-de; do
  wait_model "$model" 3600
done

echo
echo "==> cached model sizes"
docker compose "${ENV_FILES[@]}" exec -T llm du -sh /models 2>/dev/null || true

echo
echo "==> shutting down"
docker compose "${SEED[@]}" down

echo
echo "==> Setup completed. To build the assistant image and start the offline stack:"
echo "    make build-server   # once, and after code changes"
echo "    make start          # docker compose up -d"
