#!/usr/bin/env bash
# macos-runner.sh — what launchd runs for a native macOS runner. Copied
# verbatim into runners/<name>/ by `register.sh --macos`; reads that
# directory's .env and runs the actions/runner build in runner/ next to it.
#
# A Linux runner gets a fresh registration whenever its container restarts:
# the myoung34 image fetches a registration token from the PAT and calls
# config.sh each time. Nothing does that for the bare runner, so this does,
# in a loop: fetch a registration token, configure, run. An ephemeral runner
# takes one job and then GitHub removes it, so it is configured again before
# every job; a non-ephemeral one is configured once and launchd restarts
# run.sh (KeepAlive) if it ever exits.
#
# launchd stops it with SIGTERM (`./deregister.sh <name>`, or logging out);
# that is passed on to the runner, which deregisters gracefully when idle.
set -euo pipefail

cd "$(dirname "${BASH_SOURCE[0]}")"

env_value() {
  grep -E "^$1=" .env | head -n1 | cut -d= -f2-
}

ACCESS_TOKEN="$(env_value ACCESS_TOKEN)"
RUNNER_SCOPE="$(env_value RUNNER_SCOPE)"
ORG_NAME="$(env_value ORG_NAME)"
REPO_URL="$(env_value REPO_URL)"
RUNNER_NAME="$(env_value RUNNER_NAME)"
RUNNER_GROUP="$(env_value RUNNER_GROUP)"
LABELS="$(env_value LABELS)"
EPHEMERAL="$(env_value EPHEMERAL)"

if [[ "$RUNNER_SCOPE" == "org" ]]; then
  url="https://github.com/${ORG_NAME}"
  token_url="https://api.github.com/orgs/${ORG_NAME}/actions/runners/registration-token"
else
  url="$REPO_URL"
  token_url="https://api.github.com/repos/${REPO_URL#https://github.com/}/actions/runners/registration-token"
fi

child=""
stop() {
  [[ -n "$child" ]] && kill -TERM "$child" 2>/dev/null && wait "$child" || true
  exit 0
}
trap stop TERM INT

log() {
  echo "$(date '+%Y-%m-%dT%H:%M:%S%z') $*"
}

configure() {
  local reg_token
  reg_token="$(curl -sf -X POST -H "Authorization: Bearer ${ACCESS_TOKEN}" -H "Accept: application/vnd.github+json" "$token_url" \
    | python3 -c 'import json, sys; print(json.load(sys.stdin)["token"])')" || return 1

  # An ephemeral registration is gone after its job, but its files stay and
  # config.sh refuses to run over them.
  rm -f runner/.runner runner/.credentials runner/.credentials_rsaparams

  local args=(--unattended --url "$url" --token "$reg_token" --name "$RUNNER_NAME" --labels "$LABELS"
    --work "$PWD/work" --replace --disableupdate)
  [[ "$RUNNER_SCOPE" == "org" ]] && args+=(--runnergroup "$RUNNER_GROUP")
  [[ -n "$EPHEMERAL" ]] && args+=(--ephemeral)
  runner/config.sh "${args[@]}"
}

while true; do
  if [[ -n "$EPHEMERAL" || ! -f runner/.runner ]]; then
    log "Registering ${RUNNER_NAME} with ${url}"
    if ! configure; then
      log "Registration failed — retrying in 60 s (check the PAT in .env and the network)."
      sleep 60 &
      child=$!
      wait "$child" || true
      continue
    fi
  fi

  log "Starting ${RUNNER_NAME}"
  runner/run.sh &
  child=$!
  status=0
  wait "$child" || status=$?
  child=""
  log "Runner exited with status ${status}"

  # Non-ephemeral: let launchd's KeepAlive restart us after its throttle
  # instead of spinning here if run.sh keeps failing.
  [[ -n "$EPHEMERAL" ]] || exit "$status"
  # Ephemeral and failed (not "done with its one job"): don't re-register in a
  # tight loop.
  if [[ "$status" -ne 0 ]]; then
    sleep 30 &
    child=$!
    wait "$child" || true
  fi
done
