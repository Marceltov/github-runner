# github-runner

[![Pairs with self-hosted-runner-selector](https://img.shields.io/badge/pairs_with-self--hosted--runner--selector-2088FF?logo=githubactions&logoColor=white)](https://github.com/Marceltov/self-hosted-runner-selector)
[![License: MIT](https://img.shields.io/badge/license-MIT-green)](LICENSE)

One program that keeps a machine's GitHub Actions self-hosted runners as a file describes them, in two kinds:

- **Docker runners**, each with **its own Docker-in-Docker daemon**, so jobs can build and run containers without
  touching the host or each other. Linux and macOS (Docker Desktop).
- **Native macOS runners** for jobs that need macOS itself: Xcode, the iOS simulators. Each runs as a LaunchAgent with its
  own build folder and a fresh simulator for every job, so several Xcode jobs run side by side on one Mac.

> 🔗 **Pairs with [`self-hosted-runner-selector`](https://github.com/Marceltov/self-hosted-runner-selector)**, a
> companion action that routes a workflow to these runners when they are online and falls back to GitHub-hosted runners
> when they aren't. See [Never get stuck on an offline runner](#never-get-stuck-on-an-offline-runner).

> Deep detail, tuning and design rationale live in **[DEPLOYMENT.md](DEPLOYMENT.md)**; decisions in
> [docs/adr](docs/adr).

## Install

```bash
brew install marceltov/tap/github-runner                      # macOS (and Linuxbrew)
sudo apt install ./github-runner_<version>_<arch>.deb          # Debian/Ubuntu, from the release page
```

Or download an archive for your platform from the [releases](https://github.com/Marceltov/github-runner/releases).
Every file there is in `checksums.txt` and has a build provenance attestation
(`gh attestation verify <file> --repo Marceltov/github-runner`).

## Prerequisites

- **Docker runners:** Docker Engine (Linux) or Docker Desktop (macOS). On Linux, run `github-runner` as root; it needs systemd.
- **macOS runners:** Xcode, then `sudo xcodebuild -license accept` and `xcodebuild -runFirstLaunch`, and the simulator
  runtimes your jobs need.
- **A fine-grained GitHub PAT** for the owner you register against:
  - organization runners: **Organization permissions → Self-hosted runners: Read and write**
  - repository runners: **Repository permissions → Administration: Read and write**

## Quick start

Put the PAT into `config.env` in the state directory (`/var/lib/github-runner` on Linux,
`~/Library/Application Support/github-runner` on macOS; `--state-dir` or `$GITHUB_RUNNER_STATE_DIR` to change it):

```bash
GH_PAT=github_pat_...
```

Describe the runners in a file, `runners.yaml`:

```yaml
runners:
  - name: builder
    kind: docker
    org: <ORG>
    labels: [docker]
    count: 2
prune:
  schedule: true
```

See what would change, then make it so:

```bash
github-runner apply runners.yaml --check
github-runner apply runners.yaml
```

This machine now has two Docker runners, `<host>-builder-01` and `-02`, and the hourly prune. Target them from a workflow
by their label:

```yaml
jobs:
  build:
    runs-on: [self-hosted, docker]
    steps:
      - uses: actions/checkout@v6
      - run: docker compose build
```

`github-runner list` shows the runners on this machine and whether GitHub sees them.

## Native macOS runners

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

A workflow asks for `runs-on: [self-hosted, macOS, xcode]` and keeps to its runner's build folder and simulator:

```yaml
- run: >
    xcodebuild test -scheme App
    -derivedDataPath "$DERIVED_DATA_PATH"
    -destination "platform=iOS Simulator,name=$SIMULATOR_NAME"
```

**Jobs run on the Mac without isolation.** Put these runners in a runner group limited to the repositories that need
them, never one that public repositories can use. See
[DEPLOYMENT.md](DEPLOYMENT.md#native-macos-runners) before adding one.

## Never get stuck on an offline runner

A job that targets a self-hosted runner **queues for up to 24h** if no matching runner is online; it does not fail over to
a GitHub-hosted runner on its own. Pair the runners with
**[self-hosted-runner-selector](https://github.com/Marceltov/self-hosted-runner-selector)**, a small action that checks
the runners API and hands back a `runs-on` value: your self-hosted labels when a matching runner is online, a
GitHub-hosted fallback when none are.

```yaml
jobs:
  choose-runner:
    runs-on: ubuntu-latest
    outputs:
      runner: ${{ steps.select.outputs.runner }}
    steps:
      - id: select
        uses: Marceltov/self-hosted-runner-selector@v1
        with:
          org: <ORG>
          primary-labels: self-hosted,docker
          fallback-labels: ubuntu-latest
          token: ${{ secrets.RUNNER_CHECK_TOKEN }}

  build:
    needs: choose-runner
    runs-on: ${{ fromJson(needs.choose-runner.outputs.runner) }}
    steps:
      - uses: actions/checkout@v6
      - run: docker compose build
```

`RUNNER_CHECK_TOKEN` is a **read-only** PAT (**Self-hosted runners: Read-only** for organization runners,
**Administration: Read-only** for repository runners). Full inputs and outputs are in the
[action's README](https://github.com/Marceltov/self-hosted-runner-selector).

## Managing runners

The runners file is the only way to create, change or remove runners, like any infrastructure as code: change the
file, run `apply` again. It removes the runners the file no longer lists, recreates the ones whose settings changed,
creates the new ones and leaves the rest alone; a run with nothing to change changes nothing. `--check` (or
`--dry-run`) prints the plan and stops. [examples/runners.yaml](examples/runners.yaml) shows every key.

Names get this machine's hostname as prefix, `<host>-<name>-NN`, so one file works on every machine.

**Several organizations:** a fine-grained PAT covers one owner, so keep one variable per owner in `config.env`
(`GH_PAT`, `GH_PAT_MYORG`, …) and name it in the entry with `pat: GH_PAT_MYORG`.

**What a job can read:** the PAT stays on the host. A Docker runner's container gets a registration for one job and nothing
that could register another runner. Its Docker-in-Docker is privileged, though: see
[what stays open](DEPLOYMENT.md#what-a-job-can-read).

**Disk:** each Docker runner's daemon keeps its own image cache; `prune: {schedule: true}` installs the hourly prune
(cron on Linux, a LaunchAgent on macOS), `dind_only: true` leaves the host's own Docker alone. Details:
[DEPLOYMENT.md](DEPLOYMENT.md#disk-management).

Every key, command and flag is in [DEPLOYMENT.md](DEPLOYMENT.md#the-runners-file); `github-runner <command> -h` lists a
command's flags.

## Contributing

```bash
go test -race ./...
go vet ./... && GOOS=darwin go vet ./...
gofmt -l .
```

CI runs these and ShellCheck on the Docker runners' job hook. A release is a tag `vX.Y.Z` on `main`.
