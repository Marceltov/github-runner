# Deployment & operations

Detailed reference for the `github-runner` stack. If you just want to get a
runner going, start with the [README](README.md) — this document is the
deep dive.

## Contents

- [PATs and `config.env`](#pats-and-configenv)
- [The state directory](#the-state-directory)
- [Command reference](#command-reference)
- [Labels: one is enough](#labels-one-is-enough)
- [Per-runner isolation depends on DOCKER_HOST](#per-runner-isolation-depends-on-docker_host)
- [Fresh dind state between jobs](#fresh-dind-state-between-jobs)
- [Ephemeral vs persistent runners (the EPHEMERAL gotcha)](#ephemeral-vs-persistent-runners-the-ephemeral-gotcha)
- [Why the workdir isn't under /tmp](#why-the-workdir-isnt-under-tmp)
- [Disk management](#disk-management)
- [Disk writes: what a workflow keeps between jobs](#disk-writes-what-a-workflow-keeps-between-jobs)
- [Running on macOS](#running-on-macos)
- [Native macOS runners](#native-macos-runners)
- [Moving from the shell scripts](#moving-from-the-shell-scripts)
- [Why Docker instead of a bare-metal install](#why-docker-instead-of-a-bare-metal-install)
- [Why no job-container DNS workaround (unlike Gitea)](#why-no-job-container-dns-workaround-unlike-gitea)

## PATs and `config.env`

Each PAT is a fine-grained GitHub token, scoped to one org/owner:

- org-scoped runners: **Organization permissions → Self-hosted runners: Read and write**
- repo-scoped runners: **Repository permissions → Administration: Read and write**

Since a fine-grained PAT only ever covers one owner, registering against multiple orgs/owners means storing multiple
variables in `config.env` (one per owner) and telling `register` which one to use with `--pat-name`:

```bash
GH_PAT=...                 # default org/owner
GH_PAT_MYORG=...           # a second org/owner
```

`--token <PAT>` uses a PAT directly instead. A 401, 403 or 404 from GitHub ends with the permission the PAT is missing.

For the read-only token used by the
[fallback selector action](README.md#never-get-stuck-on-an-offline-runner) (`RUNNER_CHECK_TOKEN`), see the
[action's README](https://github.com/Marceltov/self-hosted-runner-selector#token).

## The state directory

Everything the program keeps lives in one directory: `--state-dir`, else `$GITHUB_RUNNER_STATE_DIR`, else
`/var/lib/github-runner` on Linux and `~/Library/Application Support/github-runner` on macOS.

```
config.env          PATs (mode 600)
compose.yaml        the shared network and registry mirror (Docker runners)
runners/<name>/     one directory per runner; its .env holds the PAT it was registered with (mode 600)
cache/              downloaded actions/runner archives (macOS runners), kept only after their SHA-256 matched
```

The program writes every file there from templates built into it; nothing is read from a checkout.

## Command reference

```bash
github-runner register docker|macos (--org <ORG> | --repo <owner>/<repo>) --name <name> --labels <a,b> [flags]
github-runner deregister <name> [--org <ORG> | --repo <owner>/<repo>] [--token <PAT>]
github-runner deregister --pattern <regex> [--org <ORG> | --repo <owner>/<repo>]
github-runner list
github-runner prune [--dind-only] [--max-age 24h] [--threshold 80]
github-runner schedule [--remove]
github-runner run <name>                                 # launchd runs this for a macOS runner
github-runner hook job-started|job-completed <name>      # a macOS runner runs this around every job
github-runner version
```

Every command takes `--state-dir`.

| `register` flag            | Meaning                                                                                                                                                |
| -------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `--org <ORG>`              | Register in an organization.                                                                                                                           |
| `--repo <owner>/<repo>`    | Register in one repository.                                                                                                                            |
| `--name <name>`            | Runner name, prefixed with the machine's hostname.                                                                                                     |
| `--labels a,b,c`           | Custom labels (see below: one is usually enough).                                                                                                      |
| `--count <N>`              | Register N runners; `--name` becomes a prefix, numbered after whatever already exists on GitHub matching `<hostname>-<name>-NN`.                       |
| `--group <name>`           | Runner group, `--org` only (default `Default`).                                                                                                        |
| `--ephemeral`              | One job per registration (see the gotcha below for Docker runners).                                                                                    |
| `--pat-name <VAR>`         | `config.env` variable holding the PAT (default `GH_PAT`).                                                                                              |
| `--token <PAT>`            | Use this PAT instead of `config.env`.                                                                                                                  |
| `--image <image>`          | Docker runners: the runner image (default `myoung34/github-runner:ubuntu-noble`).                                                                      |
| `--runner-version <X.Y.Z>` | macOS runners: the `actions/runner` release (default: the latest).                                                                                     |
| `--simulator <dev>,<rt>`   | macOS runners: the simulator created for every job, as `xcrun simctl list` names them (e.g. `iPhone 17,iOS 26.1`; default: the newest iPhone and iOS). |

`register` checks the PAT against the GitHub API first, then creates `runners/<name>/` and starts the runner. For a Docker
runner that is the `github-dind-<name>` + `github-runner-<name>` pair; follow its log with
`docker logs -f github-runner-<name>`.

`deregister <name>` stops the runner (it de-registers from GitHub on a graceful shutdown), deletes `runners/<name>/`, and
then asks GitHub whether the registration is really gone, removing it if not. For a name with no directory here, pass
`--org` or `--repo`. `--pattern` does the same for every local runner whose name matches; with `--org` or `--repo` it also
removes matching registrations that have no directory here (orphans from another machine). Without them it touches only
local runners.

## Labels: one is enough

GitHub auto-adds `self-hosted`, the OS (`Linux`), and the arch (`X64`) to every
runner. Since every runner in this stack is built identically (same image, same
DinD sidecar), one custom label — `docker` — is all you need to target it;
extra labels like `linux`/`builder` add no selectivity over the auto labels.

## Per-runner isolation depends on DOCKER_HOST

Each runner addresses its sidecar by **container name**:

```yaml
DOCKER_HOST: tcp://github-dind-${RUNNER_NAME}:2375
```

Not `tcp://dind:2375`. This is load-bearing, and the failure it prevents is
silent.

Every runner pair is its own Compose project, but they all join the same
external `github_runner_network`, and Compose registers each service's **name**
as a network alias on that network. So on a host running N runners there are N
containers all answering to the alias `dind`, and Docker's embedded DNS
round-robins between them:

```
runner-01$ getent hosts dind
172.21.0.5   dind     <- dind-02  (!)
172.21.0.2   dind     <- dind-01
```

A runner would then drive a _randomly chosen_ daemon, frequently not its own —
which defeats the entire point of the sidecar design. Observed consequences
before this was fixed:

- a job building an image on one dind and failing to run it, because the next
  call landed on the other (`No such image: myapp:latest`)
- unrelated jobs colliding on container names and published ports
  (`container name /myapp-db-1 is already in use`, `port 5432 already allocated`)
- two jobs sharing one Postgres: one holding an open transaction while the
  other's `ALTER TABLE` waited for `ACCESS EXCLUSIVE`, every later query queued
  behind it, and both jobs hanging until timeout
- plausibly some BuildKit `no active session ... context deadline exceeded`
  failures — a session opened against one daemon with a follow-up call routed
  to the other looks exactly like that

It also explains why **single-runner hosts look perfectly healthy** (one dind on
the network, alias unambiguous) and why the trouble starts the moment a second
runner is registered.

To verify a host is wired correctly, compare daemon IDs rather than trusting
DNS — each `dockerd` reports a unique one:

```bash
docker exec github-dind-<name> docker -H tcp://localhost:2375 info --format '{{.ID}}'
docker exec github-runner-<name> docker info --format '{{.ID}}'
# these two must match, for every runner on the host
```

The ambiguous `dind` alias still exists — Compose always registers it — but
nothing resolves it any more.

## Fresh dind state between jobs

`job-completed-hook.sh` runs after **every** job, pass or fail, via the runner's
native `ACTIONS_RUNNER_HOOK_JOB_COMPLETED` support. It force-removes every
container and prunes unused networks on that runner's own dind, so the next job
starts from an empty daemon.

This exists because dind is shared across every job scheduled onto a runner
slot and is _not_ recreated between them, even with `--ephemeral` (which
recycles only the runner container — see the next section). A job that fails
before reaching its own cleanup, or whose `docker compose down` silently fails
to actually stop something, would otherwise leave containers that block the
next job on a port or a name — including a job from a completely different
workflow.

Images and build cache are deliberately **not** touched (no `system prune`), so
builds stay warm across jobs; disk is handled separately by the hourly prune
(see [Disk management](#disk-management)).

`register docker` writes the hook into each `runners/<name>/` directory and the
compose template mounts it read-only, so it needs no setup. You can confirm it
is running from a job's own log on GitHub:

```
A job completed hook has been configured by the self-hosted runner administrator
==> job-completed-hook: clearing dind (DOCKER_HOST=tcp://github-dind-...:2375)
==> job-completed-hook: done
```

## Ephemeral vs persistent runners (the EPHEMERAL gotcha)

Pass `--ephemeral` to `register docker` for a runner that de-registers after one
job — worth it for anything that might see untrusted/fork-PR code. It
self-sustains via `restart: unless-stopped`: the runner process exits after a
job, the container restarts, and the entrypoint re-registers fresh with
`--replace`. Note the `dind` sidecar is _not_ recycled on that cycle — only the
runner container restarts — so a job's Docker **layers** can still be visible to
the next job on the same daemon even with `--ephemeral`. Leftover _containers_
and networks are handled separately, by the job-completed hook (see
[Fresh dind state between jobs](#fresh-dind-state-between-jobs)); images and
build cache are intentionally kept so builds stay warm.

**The gotcha:** `myoung34/github-runner`'s entrypoint checks `-n "$EPHEMERAL"`
— i.e. _is the variable set to anything_ — not its value. So `EPHEMERAL=false`
(a non-empty string) still passes `--ephemeral`, silently self-destructing
every runner after its first job. A **persistent** runner needs the variable
left **empty**, which is why the generated `.env` and the compose template's
`${EPHEMERAL:-}` default both leave it blank rather than `false`. (`${VAR:-default}`
substitutes the default for an _empty_ value too, not just an unset one — so a
stale per-runner compose file copied before this was fixed must be refreshed
from the template, not just have its `.env` edited.)

## Why the workdir isn't under /tmp

`RUNNER_WORKDIR` and the `runner` service's volume mount both point at
`/runner/work`, not `/tmp/runner/work` — the dind sidecar mirrors this exact
path so a job's own bind mounts (e.g. `./report:/x` in a `services:` compose
file) resolve to the same real host directory on both sides (see the
mirrored-mount comment on the `dind` service). `/tmp` doesn't work for this:
`docker:27-dind` mounts its own tmpfs directly over `/tmp` during startup,
which shadows anything bind-mounted under it at container-creation time —
verified by inspecting `/proc/self/mountinfo` inside the container, a mount
at `/tmp/runner/work` is silently hidden by the later tmpfs mount at `/tmp`,
while the same mount at `/runner/work` is untouched.

## Disk management

Each dind sidecar keeps its own image cache; the shared `registry-mirror`
service (Docker Hub pull-through cache) means only the first runner to pull an
image hits the internet. Prune per-runner caches on a schedule: `github-runner schedule`
installs the hourly job, a root crontab line on Linux and a LaunchAgent on macOS (see
[Running on macOS](#running-on-macos)):

```
0 * * * * '/usr/bin/github-runner' prune >> /var/log/prune-github-runner.log 2>&1
```

`github-runner prune` discovers all `github-dind-*` containers dynamically, so it
doesn't need updating as runners are added/removed. The registry-mirror volume
is never pruned — it's the long-lived shared cache.

Each run is age-based, not unconditional: it only removes containers/images/
build cache untouched for longer than `PRUNE_MAX_AGE` (default `24h`), so an
image a job just pulled survives until the _next_ job on that runner instead
of being gone before the job even finishes with it — a full `-af` sweep every
hour was forcing every job to re-pull its images from scratch, which had been
adding to resource contention on small runner hosts. It escalates to an
unconditional sweep for a target only once that target's docker data-root is
at or above `PRUNE_DISK_THRESHOLD_PCT` (default `80`) percent full — the
actual condition a prune is protecting against.

By default `prune` also runs the host-level prune after the sidecars
— fine on a dedicated runner host, but on a machine you also develop on it can
still touch images/build cache from unrelated projects. Pass `--dind-only` to
prune just the `github-dind-*` sidecar caches and skip the host-level prune.
The macOS schedule uses `--dind-only` for exactly this reason. `--max-age` and `--threshold` override the two
environment variables.

## Disk writes: what a workflow keeps between jobs

A runner keeps its state between jobs, ephemeral or not: the runner
container only restarts, so its filesystem stays (`~/.npm`, `~/.cache`,
`/opt/hostedtoolcache`), the checkout under `./data` stays, and each dind
keeps its images and build cache. A workflow written for GitHub's hosted
runners, which start empty, rewrites all of it in every job. On a runner
host's SSD that is wear, not just time: measured per job from each
container's cgroup, one Next.js repository's e2e job wrote 10.6 GB, about
7 GB of it thrown away or already there; after the changes below, 3.2 GB.

What a workflow does on these runners:

- **Keep `node_modules`.** `actions/checkout` with `clean: false`, then
  `git clean -ffdx -e /node_modules`, and `npm ci` only when the lockfile's
  hash or the Node version differs from what `node_modules` was installed
  from. A plain checkout's `git clean -ffdx` deletes it for every later job
  on that runner.
- **No cache restores of what the runner keeps** (`setup-node`'s `cache:`,
  `actions/cache` for `~/.cache/ms-playwright`); restore only when
  `runner.environment == 'github-hosted'`.
- **Images on the runner's own dind:** `docker/setup-buildx-action` with
  `driver: docker`, no `type=gha` cache. A `docker-container` builder is a
  new buildkit container every job (the job-completed hook removes it) and
  pulls the whole remote cache into it.
- **Test databases on tmpfs:** `options: --tmpfs /var/lib/postgresql` on a
  Postgres service.
- **Coverage only from the process that matters:** `NODE_V8_COVERAGE` is
  inherited by every child process, each writing its own file with all its
  source maps.

To measure: `io.stat` of each container's cgroup
(`/sys/fs/cgroup/system.slice/docker-<id>.scope`, nested job containers
under `…/docker/<id>`), the physical disk's line only — inside a VM or LXC
guest every device-mapper layer counts the same write again.

The rule and its reasons: [CI writes only what a job needs](https://engineering-conventions.marceltov.de/repo-setup/ci-runner-writes/).

## Running on macOS

Docker runners work unmodified via Docker Desktop: `docker:29-dind` (privileged) and `myoung34/github-runner` both run
fine inside Docker Desktop's Linux VM.

```bash
brew install --cask docker   # if Docker Desktop isn't already installed
brew install marceltov/tap/github-runner
github-runner register docker --org <ORG> --name <name> --labels docker
```

**Hourly prune on macOS: launchd, not cron.** Modern macOS (Ventura+) restricts background `cron` unless the app running
it has **Full Disk Access**, so a cron job silently doesn't run. `github-runner schedule` on macOS installs a per-user
LaunchAgent (`com.github-runner.prune-dind`, `~/Library/LaunchAgents/`) that runs `github-runner prune --dind-only`
hourly, logging to `~/Library/Logs/prune-github-runner.log`. No root, no Full Disk Access. Its `PATH` includes Docker
Desktop's locations. Test a run immediately with:

```bash
launchctl kickstart -p gui/$(id -u)/com.github-runner.prune-dind
```

## Native macOS runners

The Docker runners are Linux, also on a Mac. A job that needs macOS itself (`xcodebuild`, the iOS simulators) needs a
runner on the Mac's own macOS ([ADR 0002](docs/adr/0002-native-macos-runners-on-the-bare-mac.md)):

```bash
github-runner register macos --org <ORG> --name xcode --labels xcode --count 2 --ephemeral --group macos
```

`register macos` first checks that `xcrun simctl` works (Xcode installed, license accepted, first launch done). It
downloads GitHub's `actions/runner` build for the Mac, checks it against the SHA-256 in the release notes, unpacks it
into `runners/<name>/runner/`, and installs and starts a per-user LaunchAgent `com.github-runner.<name>` that runs
`github-runner run <name>`. GitHub adds the labels `self-hosted`, `macOS` and `ARM64` (or `X64`) itself, so a workflow
asks for `runs-on: [self-hosted, macOS, xcode]`. Logs go to `~/Library/Logs/github-runner-<name>.log`.

**What `run` does.** It does for the bare runner what the `myoung34` image does in a container: it fetches a
registration token with the runner's PAT, runs `config.sh --replace` and then `run.sh`. It registers on **every start**,
so a registration GitHub dropped (a runner offline for 14 days, or deleted in the UI) comes back by itself. An ephemeral
runner registers again after every job. It waits 60 s after a failed registration and 30 s after a failed run before
trying again; a persistent runner leaves restarting to launchd. launchd's SIGTERM (logging out, `deregister`) is passed
to the runner, which de-registers when idle. The runner **updates itself**: GitHub stops sending jobs to a runner more
than 30 days behind the newest release.

**Several Xcode jobs at once.** Each runner has its own folders and simulator, given to every job through
`runners/<name>/runner/.env`, which `actions/runner` passes into the job's environment:

- `DERIVED_DATA_PATH`: the runner's own build folder, kept between jobs so builds stay warm. Pass it as
  `-derivedDataPath "$DERIVED_DATA_PATH"`; a job that doesn't shares Xcode's default folder with every other runner.
- `SIMULATOR_NAME`: before every job, `hook job-started` deletes any simulator of that name and creates a fresh one
  (`--simulator`, default the newest iPhone and the newest iOS installed); `hook job-completed` deletes it again. Use it as
  `-destination "platform=iOS Simulator,name=$SIMULATOR_NAME"`. A hook never fails the job; problems show in the job's
  log.

```yaml
jobs:
  test:
    runs-on: [self-hosted, macOS, xcode]
    steps:
      - uses: actions/checkout@v6
      - run: >
          xcodebuild test -scheme App
          -derivedDataPath "$DERIVED_DATA_PATH"
          -destination "platform=iOS Simulator,name=$SIMULATOR_NAME"
```

A LaunchAgent runs only while its user is logged in. That is what Xcode needs: the simulators and the login keychain
belong to a logged-in session, and a LaunchDaemon gets neither.

**There is no isolation.** A job runs as the user who registered the runner, directly on the host: it can read that
user's home directory, SSH keys, keychain, other repositories, and the runner's own `.env` with its PAT. What it
installs or leaves in `~/Library` stays for the next job. `--ephemeral` gives a fresh _registration_ per job, not a fresh
machine. So:

- **Runner group:** put the runners in a group limited to the repositories that need them, never one public
  repositories can use: a `pull_request` workflow runs the workflow file from the pull request, so a fork could change
  `runs-on` to `[self-hosted, macOS]`. `register macos` warns when `--group` is `Default`.
- **PAT:** a fine-grained PAT that can only manage self-hosted runners of that one organization, so a job that reads it
  can do nothing else.
- **User:** where you can, register under a separate macOS user that has nothing else on it, and leave it logged in (fast
  user switching).
- **Xcode:** install Xcode and the simulator runtimes yourself, once; `sudo xcodebuild -license accept` and
  `xcodebuild -runFirstLaunch` keep a job from hanging on a prompt.

Codesigning and notarization are not set up for jobs yet.

## Moving from the shell scripts

Before version 0.1 this repository was a set of shell scripts (`register.sh`, `deregister.sh`, `prune-dind.sh`,
`install-cron.sh`, `install-launchd.sh`) run from a checkout, with runners in the checkout's `runners/`. The program keeps
its runners in the state directory instead and does not manage the old ones. To move a machine:

1. In the old checkout: `./deregister.sh --pattern '<names>' --scope org --org <ORG>`, and remove the old prune schedule
   (`./install-cron.sh --remove` or `./install-launchd.sh --remove`).
2. Install the program, put the PAT into `config.env`, and register again with `github-runner register docker …` and
   `github-runner schedule`.

The shared network and registry mirror keep their names (`github_runner_network`, `github-runner-registry-mirror`), so
the mirror's cache survives the move.

## Why Docker instead of a bare-metal install

GitHub itself only ships a tarball + `config.sh`/`run.sh`, not a container
image. The Docker runners use the `myoung34/github-runner` image, which wraps that
same tarball and additionally exchanges the long-lived PAT for a short-lived
registration token automatically (org tokens expire in ~1h). Chosen over a
bare-metal systemd install because:

- a uniform compose lifecycle and a shared registry-mirror/prune pattern across
  all runners
- it avoids putting the runner user in the host's `docker` group — DinD sidecar
  isolation means the runner container never touches the host socket

## Why no job-container DNS workaround (unlike Gitea)

Gitea's `act_runner` spawns a _separate_ container per job with its own Docker
client, which is why that setup needs `network: ""` + `host.docker.internal`
gymnastics to reach the DinD daemon. GitHub's own runner binary runs job steps
as its own process and talks to Docker directly — `DOCKER_HOST=tcp://dind:2375`
on the runner container is the only wiring needed; service containers get
GitHub's normal per-job bridge network and DNS with no extra config.
