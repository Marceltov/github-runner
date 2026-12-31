# Deployment & operations

Detailed reference for the `github-runner` stack. If you just want to get a
runner going, start with the [README](README.md) — this document is the
deep dive.

## Contents

- [PATs and `config.env`](#pats-and-configenv)
- [The state directory](#the-state-directory)
- [The runners file](#the-runners-file)
- [Command reference](#command-reference)
- [Labels: one is enough](#labels-one-is-enough)
- [Per-runner isolation depends on DOCKER_HOST](#per-runner-isolation-depends-on-docker_host)
- [Fresh dind state between jobs](#fresh-dind-state-between-jobs)
- [One job per registration](#one-job-per-registration)
- [What a job can read](#what-a-job-can-read)
- [Why the workdir isn't under /tmp](#why-the-workdir-isnt-under-tmp)
- [Disk management](#disk-management)
- [Disk writes: what a workflow keeps between jobs](#disk-writes-what-a-workflow-keeps-between-jobs)
- [Running on macOS](#running-on-macos)
- [Native macOS runners](#native-macos-runners)
- [Upgrading from 0.1.4 or older](#upgrading-from-014-or-older)
- [Moving from the shell scripts](#moving-from-the-shell-scripts)
- [Why Docker instead of a bare-metal install](#why-docker-instead-of-a-bare-metal-install)
- [Why no job-container DNS workaround (unlike Gitea)](#why-no-job-container-dns-workaround-unlike-gitea)

## PATs and `config.env`

Each PAT is a fine-grained GitHub token, scoped to one org/owner:

- org-scoped runners: **Organization permissions → Self-hosted runners: Read and write**
- repo-scoped runners: **Repository permissions → Administration: Read and write**

Since a fine-grained PAT only ever covers one owner, runners for several orgs/owners need one variable per owner in
`config.env`; a runner's `pat:` in the runners file names the variable (default `GH_PAT`):

```bash
GH_PAT=...                 # default org/owner
GH_PAT_MYORG=...           # a second org/owner: pat: GH_PAT_MYORG
```

**To replace a PAT**, change it in `config.env` and run `apply`. It writes the new one into the runners that use it without
restarting them; they use it from their next registration on.

The PATs stay out of the runners file, so the file can live in a repository. A 401, 403 or 404 from GitHub ends with the
permission the PAT is missing.

For the read-only token used by the
[fallback selector action](README.md#never-get-stuck-on-an-offline-runner) (`RUNNER_CHECK_TOKEN`), see the
[action's README](https://github.com/Marceltov/self-hosted-runner-selector#token).

## The state directory

Everything the program keeps lives in one directory: `--state-dir`, else `$GITHUB_RUNNER_STATE_DIR`, else
`/var/lib/github-runner` on Linux and `~/Library/Application Support/github-runner` on macOS. Two exceptions: a macOS
runner's two job hooks live in `~/.local/share/github-runner/hooks/<name>/` and its work directory in
`~/.local/share/github-runner/work/<name>/`, because actions/runner runs a hook and every `run:` step (a script in the
work directory's `_temp`) as `bash -e <path>` without quoting the path, and `Application Support` has a space.

```
config.env          PATs (mode 600)
compose.yaml        the shared network and registry mirror (Docker runners)
runners/<name>/     one directory per runner; its .env holds the PAT it was registered with and the
                    runners file's settings for it (SETTINGS), mode 600, and is never mounted into a container
cache/              downloaded actions/runner archives (macOS runners), kept only after their SHA-256 matched
```

The program writes every file there from templates built into it; nothing is read from a checkout. The runners file
itself can live anywhere.

## The runners file

The runners file says which runners a machine has; [examples/runners.yaml](examples/runners.yaml) shows every key.
It is the only way to create or remove runners: what the file doesn't list, `apply` removes.

| Key               | Meaning                                                                                                                                                   |
| ----------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `name`            | Lowercase letters, digits and dashes. The runners are named `<hostname>-<name>-NN`, `01` up to `count`, so one file works on every machine.               |
| `kind`            | `docker` or `macos` (macOS only).                                                                                                                         |
| `org` / `repo`    | Register in an organization, or in one repository (`owner/name`). One of the two.                                                                         |
| `labels`          | Custom labels, a list (see below: one is usually enough).                                                                                                 |
| `count`           | How many runners (default 1).                                                                                                                             |
| `group`           | Runner group, `org` only (default `Default`).                                                                                                             |
| `ephemeral`       | macOS runners: one job per registration. A Docker runner always works that way ([below](#one-job-per-registration)).                                      |
| `pat`             | The `config.env` variable holding the PAT (default `GH_PAT`).                                                                                             |
| `image`           | Docker runners: the runner image (default `myoung34/github-runner:ubuntu-noble`).                                                                         |
| `runner_version`  | macOS runners: the `actions/runner` release, `X.Y.Z` (default: the latest).                                                                               |
| `simulator`       | macOS runners: the simulator created for every job, as `xcrun simctl list` names them (e.g. `iPhone 17,iOS 26.1`; default: the newest iPhone and iOS).    |
| `prune.schedule`  | Install the hourly [prune](#disk-management) (cron on Linux, a LaunchAgent on macOS); `false` removes it. Without `prune:` the schedule is left as it is. |
| `prune.dind_only` | The prune leaves the host's own Docker alone.                                                                                                             |

An unknown key or an invalid entry fails with its line, before anything changes. A file that lists no runners is valid and removes every runner here; `apply` warns before the plan.

`github-runner apply runners.yaml` then:

1. reads every PAT the file names from `config.env` and checks the machine for every kind it will create (Xcode for
   macOS runners, systemd for Docker runners on Linux) and that the runner groups exist; a missing PAT or a failed check
   stops it before the first change;
2. compares the file with `runners/`: a runner the file doesn't list is **removed**, one whose settings changed (its
   `.env` keeps them as `SETTINGS`) is **recreated**, a missing one is **created**, the rest stay untouched, except that a PAT that changed in
   `config.env` is replaced in place;
3. prints the plan, for example:

   ```
     - remove h-spanwire-04
     ~ recreate h-xcode-01 (labels: ["xcode"] → ["ios","xcode"])
     + create h-xcode-02
     - delete h-old-01 from org Spanwire (offline, no runner here)
     ~ install the hourly prune (--dind-only)
     (3 unchanged)
   ```

4. carries it out in that order. Removing stops the runner, which cuts off a job it is running, deletes
   `runners/<name>/`, and removes the registration from GitHub if it is still there. Creating starts the runner: for a
   Docker runner the `github-dind-<name>` + `github-runner-<name>` pair (`docker logs -f github-runner-<name>`) and the
   service that starts it for every job, for a
   macOS runner its LaunchAgent;
5. deletes registrations left on GitHub, in the scopes the file names, that carry this machine's prefix, are offline and
   have neither a runner here nor an entry in the file (a machine that lost its state directory). Online ones are left
   alone: another machine whose hostname begins with this one's may own them;
6. installs, updates or removes the hourly prune as `prune:` says; a file without `prune:` leaves it alone.

A run with nothing to change prints `Nothing to change.` and runs no command but reads. `--check` (or `--dry-run`)
stops after the plan. A step that fails doesn't stop the others; `apply` reports every failure and exits 1.

## Command reference

```bash
github-runner apply <file> [--check | --dry-run]
github-runner list
github-runner prune [--dind-only] [--max-age 24h] [--threshold 80]
github-runner run <name>                                 # launchd or systemd runs this
github-runner hook job-started|job-completed <name>      # a macOS runner runs this around every job
github-runner version
```

Every command takes `--state-dir`. `list` shows the runners in `runners/` and what GitHub says about each.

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
slot and is _not_ recreated between them, though every job has its own registration
(see the next section). A job that fails
before reaching its own cleanup, or whose `docker compose down` silently fails
to actually stop something, would otherwise leave containers that block the
next job on a port or a name — including a job from a completely different
workflow.

Images and build cache are deliberately **not** touched (no `system prune`), so
builds stay warm across jobs; disk is handled separately by the hourly prune
(see [Disk management](#disk-management)).

Before that, the hook runs `dpkg --configure -a` in the runner's own container, which also keeps its filesystem between
jobs. A job cancelled while a step installs packages (`npx playwright install --with-deps` when a newer push cancels the
run) leaves dpkg half-configured, and every later `apt` on that runner fails with "dpkg was interrupted, you must
manually run 'dpkg --configure -a'". When apt finished, the command does nothing.

It also empties the runner container's `/tmp`, which survives between jobs as well, except the runner's own .NET diagnostic sockets. A killed job leaves its lock files there with its process ID, and in the restarted container that ID can belong to another process: Vitest then refuses to run on every later job of that runner ("The coverage report directory ... is already in use by another Vitest process").

`apply` writes the hook into each Docker runner's `runners/<name>/` directory and the
compose template mounts it read-only, so it needs no setup. It is written when the runner is created: a runner made by
an older version keeps its hook until it is recreated. You can confirm it
is running from a job's own log on GitHub:

```
A job completed hook has been configured by the self-hosted runner administrator
==> job-completed-hook: clearing dind (DOCKER_HOST=tcp://github-dind-...:2375)
==> job-completed-hook: done
```

## One job per registration

A Docker runner takes one job per registration, whatever `ephemeral` says; the key matters only to macOS runners. Its
service on the host, `github-runner run <name>`, repeats four steps
([ADR 0004](docs/adr/0004-the-host-registers-docker-runners-for-every-job.md)):

1. look up the runner group's ID. An unknown group is an error, never the Default group;
2. delete a registration with the runner's name that got no job (after a reboot, for example), then ask GitHub for a
   just-in-time configuration: a registration for this name, group and labels, for one job;
3. write it to `runners/<name>/jitconfig` and start the runner container, which gets nothing else;
4. wait for the container to end.

After a failure it waits 5 seconds, then twice as long each time, up to 5 minutes. On Linux the service is the systemd unit
`github-runner-<name>.service` (log: `journalctl -u github-runner-<name>`), on macOS the LaunchAgent
`com.github-runner.<name>`. Restarting the service does not touch a running job: it waits for the container that is
there. To pause a runner, stop the service, then the container; stopping only the container starts the next round.

The container is started again for the next job, not recreated, so its filesystem stays between jobs. The `dind` sidecar
keeps running, so a job's Docker **layers** can be visible to the next job on the same daemon; containers and networks are
removed by the job-completed hook (see [Fresh dind state between jobs](#fresh-dind-state-between-jobs)).

The runner image must have actions/runner in `/actions-runner`, as `myoung34/github-runner` has. That image's own
entrypoint is not run, so its variables (`RUN_AS_ROOT`, `START_DOCKER_SERVICE`, …) have no effect.

## What a job can read

A job is root in its runner container. There it finds no PAT and no registration token: not in the environment (also not
in `/proc/1/environ`), the mounted files or the command line, and no service it can reach hands one out. It can read its own
runner's just-in-time configuration, which GitHub issues for this one runner and one job.

To check from inside a job, printing only whether something is readable:

```yaml
- run: |
    pat='github_pat_[A-Za-z0-9_]{20}|ghp_[A-Za-z0-9]{20}'
    if cat /proc/[0-9]*/environ /proc/[0-9]*/cmdline 2>/dev/null | tr '\0' '\n' |
      grep -qE "^(ACCESS_TOKEN|RUNNER_TOKEN)=.|$pat"; then
      echo "processes: a credential is readable"
    else
      echo "processes: none"
    fi
    files="$(grep -rIlE "$pat" / --exclude-dir=proc --exclude-dir=sys 2>/dev/null || true)"
    echo "files with a credential: ${files:-none}"
```

**What stays open:**

- **The Docker-in-Docker sidecar is privileged.** A job controls its daemon and can start privileged containers on it. On
  a bare-metal machine or in a VM that is as good as root on the host: such a container can mount the host's disk and read
  `config.env`. An unprivileged LXC guest gives the sidecar no block devices, which closes that way but is no
  proof against others. A job that sets out to get the PAT is stopped by the machine's boundary, not by the sidecar.
- **Every sidecar on the machine is reachable from every job**, without a password, on the shared network. A job can work
  in another runner's daemon and its work directory.
- **The container's filesystem stays**, so a job can change what the next job on the same runner finds, the runner program
  included.
- **Native macOS runners** are not isolated at all (see [Native macOS runners](#native-macos-runners)).

So put runners whose jobs hold valuable secrets on a machine of their own, and use a PAT that can only manage self-hosted
runners. A PAT that jobs could read before (any version up to 0.1.4) should be replaced once every runner is recreated.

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
image hits the internet. Prune per-runner caches on a schedule: `prune: {schedule: true}` in the runners file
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
prune just the `github-dind-*` sidecar caches and skip the host-level prune;
`prune: {dind_only: true}` makes the schedule do the same. `--max-age` and `--threshold` override the two
environment variables.

## Disk writes: what a workflow keeps between jobs

A Docker runner keeps its state between jobs: the runner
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
github-runner apply runners.yaml   # with a kind: docker entry
```

**Hourly prune on macOS: launchd, not cron.** Modern macOS (Ventura+) restricts background `cron` unless the app running
it has **Full Disk Access**, so a cron job silently doesn't run. On macOS `prune: {schedule: true}` installs a per-user
LaunchAgent (`com.github-runner.prune-dind`, `~/Library/LaunchAgents/`) that runs `github-runner prune` hourly (with
`--dind-only` when `dind_only: true`, which a Mac you also work on wants), logging to `~/Library/Logs/prune-github-runner.log`. No root, no Full Disk Access. Its `PATH` includes Docker
Desktop's locations. Test a run immediately with:

```bash
launchctl kickstart -p gui/$(id -u)/com.github-runner.prune-dind
```

## Native macOS runners

The Docker runners are Linux, also on a Mac. A job that needs macOS itself (`xcodebuild`, the iOS simulators) needs a
runner on the Mac's own macOS ([ADR 0002](docs/adr/0002-native-macos-runners-on-the-bare-mac.md)):

```yaml
runners:
  - name: xcode
    kind: macos
    org: <ORG>
    group: macos
    labels: [xcode]
    count: 2
    ephemeral: true
```

For a macOS runner, `apply` first checks that `xcrun simctl` works (Xcode installed, license accepted, first launch done). It
downloads GitHub's `actions/runner` build for the Mac, checks it against the SHA-256 in the release notes, unpacks it
into `runners/<name>/runner/`, and installs and starts a per-user LaunchAgent `com.github-runner.<name>` that runs
`github-runner run <name>`. GitHub adds the labels `self-hosted`, `macOS` and `ARM64` (or `X64`) itself, so a workflow
asks for `runs-on: [self-hosted, macOS, xcode]`. Logs go to `~/Library/Logs/github-runner-<name>.log`.

**What `run` does.** It fetches a
registration token with the runner's PAT, runs `config.sh --replace` and then `run.sh`. It registers on **every start**,
so a registration GitHub dropped (a runner offline for 14 days, or deleted in the UI) comes back by itself. An ephemeral
runner registers again after every job. It waits 60 s after a failed registration and 30 s after a failed run before
trying again; a persistent runner leaves restarting to launchd. launchd's SIGTERM (logging out, `apply` removing the runner) is passed
to the runner, which finishes or cancels its job and stops; it keeps its registration, which `apply` then deletes on GitHub. The runner **updates itself**: GitHub stops sending jobs to a runner more
than 30 days behind the newest release.

**Several Xcode jobs at once.** Each runner has its own folders and simulator, given to every job through
`runners/<name>/runner/.env`, which `actions/runner` passes into the job's environment:

- `DERIVED_DATA_PATH`: the runner's own build folder, kept between jobs so builds stay warm. Pass it as
  `-derivedDataPath "$DERIVED_DATA_PATH"`; a job that doesn't shares Xcode's default folder with every other runner.
- `SIMULATOR_NAME`: before every job, `hook job-started` deletes any simulator of that name and creates a fresh one
  (`simulator:`, default the newest iPhone and the newest iOS installed); `hook job-completed` deletes it again. Use it as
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
installs or leaves in `~/Library` stays for the next job. `ephemeral: true` gives a fresh _registration_ per job, not a fresh
machine. So:

- **Runner group:** put the runners in a group limited to the repositories that need them, never one public
  repositories can use: a `pull_request` workflow runs the workflow file from the pull request, so a fork could change
  `runs-on` to `[self-hosted, macOS]`. `apply` warns when a macOS runner's `group` is `Default`.
- **PAT:** a fine-grained PAT that can only manage self-hosted runners of that one organization, so a job that reads it
  can do nothing else.
- **User:** where you can, register under a separate macOS user that has nothing else on it, and leave it logged in (fast
  user switching).
- **Xcode:** install Xcode and the simulator runtimes yourself, once; `sudo xcodebuild -license accept` and
  `xcodebuild -runFirstLaunch` keep a job from hanging on a prompt.

Codesigning and notarization are not set up for jobs yet.

## Upgrading from 0.1.4 or older

Those versions gave a Docker runner's container the PAT. The next `apply` recreates every Docker runner (`apply --check`
shows `registration: (none) → "jit"`): it stops the old pair, which **cuts off a running job**, removes its registration,
work directory and container, and creates the new pair with its service. Run it when the runners are idle. If GitHub still
thinks a job runs, it refuses to delete the registration: `apply` reports that and exits 1, but creates the runner, whose
service takes the name over as soon as GitHub lets go. Afterwards, [replace the PAT](#pats-and-configenv).

Going back to an older version leaves the systemd units behind: stop and delete them first
(`systemctl disable --now 'github-runner-*'`, then the files in `/etc/systemd/system/`).

## Moving from the shell scripts

Before version 0.1 this repository was a set of shell scripts (`register.sh`, `deregister.sh`, `prune-dind.sh`,
`install-cron.sh`, `install-launchd.sh`) run from a checkout, with runners in the checkout's `runners/`. The program keeps
its runners in the state directory instead and does not manage the old ones. To move a machine:

1. In the old checkout: `./deregister.sh --pattern '<names>' --scope org --org <ORG>`, and remove the old prune schedule
   (`./install-cron.sh --remove` or `./install-launchd.sh --remove`).
2. Install the program, put the PAT into `config.env`, write a runners file (with `prune: {schedule: true}` if the
   machine had the prune), and run `github-runner apply` on it.

The shared network and registry mirror keep their names (`github_runner_network`, `github-runner-registry-mirror`), so
the mirror's cache survives the move.

## Why Docker instead of a bare-metal install

GitHub itself only ships a tarball + `config.sh`/`run.sh`, not a container
image. The Docker runners use the `myoung34/github-runner` image, which wraps that
same tarball. Chosen over a bare-metal systemd install because:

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
