#!/usr/bin/env bash
# ACTIONS_RUNNER_HOOK_JOB_COMPLETED — the runner binary invokes this after
# every job (regardless of outcome), before going back to "Listening for
# Jobs". Forcibly clears every container and unused network on this
# runner's own dind sidecar via the same DOCKER_HOST the runner itself
# uses, so the next job never inherits one left behind by this one.
#
# Why this exists: dind is shared across every job scheduled onto this
# runner slot — it is not recreated between jobs, even with --ephemeral
# (see DEPLOYMENT.md "Ephemeral vs persistent runners"). A job that fails
# before its own `docker compose down`, or whose down step itself fails
# silently (observed live: Compose reporting a container "Removed" when
# `docker stop` had actually errored and left it running), leaves
# containers that block the next job on the same port or name — including
# a *different* job/workflow scheduled onto this same slot later. This
# hook makes that structurally impossible: whatever the next job needs,
# it starts from a daemon with zero containers on it, independent of
# whether any workflow's own cleanup step ran or worked.
#
# Deliberately does NOT touch images or build cache (no `system prune`)
# — only running/stopped containers and unused networks are cleared, so
# builds stay warm across jobs.
#
# It also finishes what an interrupted apt left behind in the runner's own
# container, which keeps its filesystem between jobs too. A job cancelled
# while a step installs packages (e.g. `npx playwright install --with-deps`,
# when a newer push cancels the run) leaves dpkg half-configured, and every
# later apt on this runner fails with "dpkg was interrupted, you must
# manually run 'dpkg --configure -a'".
#
# And it empties the runner container's /tmp, which survives between jobs for
# the same reason. A killed job leaves its lock files there with its PID, and in
# the restarted container that PID can belong to another process: Vitest then
# refuses to run ("The coverage report directory ... is already in use by
# another Vitest process"), on every later job of this runner.
set -uo pipefail # not -e: best-effort cleanup must never fail the runner

repair_dpkg() {
  command -v dpkg >/dev/null 2>&1 || return 0
  local sudo=()
  [[ "$(id -u)" == 0 ]] || sudo=(sudo -n)
  # Does nothing when apt finished; otherwise configures what it left, journal included.
  "${sudo[@]}" env DEBIAN_FRONTEND=noninteractive dpkg --configure -a ||
    echo "==> job-completed-hook: dpkg --configure -a failed"
}

repair_dpkg

clear_tmp() {
  local sudo=()
  [[ "$(id -u)" == 0 ]] || sudo=(sudo -n)
  # The runner's own .NET processes keep their diagnostic sockets here while they run.
  "${sudo[@]}" find /tmp -mindepth 1 -maxdepth 1 ! -name 'clr-debug-pipe-*' ! -name 'dotnet-diagnostic-*' -exec rm -rf {} + ||
    echo "==> job-completed-hook: clearing /tmp failed"
}

clear_tmp

echo "==> job-completed-hook: clearing dind (DOCKER_HOST=${DOCKER_HOST:-unset}) before next job"

containers="$(docker ps -aq 2>/dev/null || true)"
if [[ -n "$containers" ]]; then
  # shellcheck disable=SC2086
  docker rm -f $containers || true
fi

docker network prune -f >/dev/null 2>&1 || true

echo "==> job-completed-hook: done"
exit 0
