---
status: accepted
date: 2026-12-13
decision-makers: Marcel Bruckner
---

# Native macOS runners on the bare Mac, one LaunchAgent each, with their own build folder and simulator

## Context and Problem Statement

Spanwire will get a native macOS and iOS app. Its CI needs Xcode on real macOS: unit tests, builds for both platforms and
end-to-end tests in the iOS simulator. The Docker runners can't run those: on a Mac they are Linux in Docker Desktop's
VM. The Mac should run several such jobs side by side, as it runs three Docker runners. The jobs come from one private
repository, Spanwire/spanwire.

## Decision Drivers

- Several Xcode jobs at once on one Mac.
- Jobs are trusted code (one private repository); no public repository may reach these runners.
- A runner must not silently stop taking jobs.

## Considered Options

- GitHub's `actions/runner` on the bare Mac, one per-user LaunchAgent per runner.
- A throwaway macOS VM per job (Tart).
- Fixing and merging the shell version (https://github.com/Marceltov/github-runner/pull/16).

## Decision Outcome

Chosen: `actions/runner` on the bare Mac. `apply` downloads it for a `kind: macos` runner (checked against the SHA-256 in the release
notes), and a LaunchAgent `com.github-runner.<name>` runs `github-runner run <name>`, which registers with `--replace` on
every start (a registration GitHub dropped comes back by itself), runs `run.sh`, and for an ephemeral runner registers
again after every job. The runner updates itself (no `--disableupdate`), since GitHub stops sending jobs to a runner more
than 30 days behind. A LaunchAgent, not a LaunchDaemon: the simulators and the keychain need a logged-in session.

Jobs on different runners stay apart where Xcode would let them collide: each runner has its own build folder
(`$DERIVED_DATA_PATH`, kept between jobs) and, through `ACTIONS_RUNNER_HOOK_JOB_STARTED` and `_COMPLETED`, a fresh
simulator named after it (`$SIMULATOR_NAME`) for every job. The runners go in a runner group limited to the repositories
that need them; `apply` warns about the Default group.

A VM per job isolates completely, but Apple's license allows 2 macOS VMs per Mac at once and an Xcode image is 60–100 GB;
it can be added later as another kind. The shell version would have been written twice.

### Consequences

- Good, because the number of runners is limited only by the Mac's CPU and memory.
- Good, because builds stay warm between jobs and the simulator starts clean every job.
- Bad, because there is no isolation from the host: a job runs as the user who registered the runner, can read that
  user's files and keychain, including the runner's PAT, and what it installs stays.
- Bad, because a workflow must pass `-derivedDataPath "$DERIVED_DATA_PATH"` and use `$SIMULATOR_NAME`; one that doesn't
  shares Xcode's default build folder with other runners.
- Bad, because codesigning and notarization are not covered; they get their own decision when the app ships.
- Bad, because the runners run only while their user is logged in.
