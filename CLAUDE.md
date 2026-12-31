# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

github-runner: one Go program that keeps a machine's GitHub Actions self-hosted runners as a runners file describes them (`github-runner apply <file>`), as Docker runners with their own Docker-in-Docker or as native macOS runners for Xcode jobs.

## Commands

- Test: `go test -race ./...`; one test: `go test -race -run TestName ./internal/runner/macos/`
- Vet: `go vet ./... && GOOS=darwin go vet ./... && GOOS=linux go vet ./...`
- Format: `gofmt -w .` (CI fails on unformatted files); docs: `npx prettier@3 --write '*.md' docs`
- ShellCheck (CI): `shellcheck internal/runner/docker/templates/job-completed-hook.sh`
- Local release build: `go run github.com/goreleaser/goreleaser/v2@latest release --snapshot --clean`
- Release: `git tag -a vX.Y.Z -m "<headline>" && git push origin vX.Y.Z` on `main`; `.github/workflows/release.yml` does the rest.

## Architecture

- `cmd/github-runner/main.go`: the subcommands; `run()` is main without the process, which the tests call.
- `internal/manifest` reads and checks the runners file; `internal/apply` compares it with the runners here (`Plan`) and converges (`Apply`). The file is the only way to create or remove runners (ADR 0003).
- `internal/runner`: the `Runner` interface (`Preflight`, `Register`, `Stop`), the runner directory, deregistering. One package per kind: `internal/runner/docker`, `internal/runner/macos`. A new kind is a new package, a `kind` value in `manifest` and a line in `apply.kindFor`.
- `internal/service` keeps `github-runner run <name>` running for every runner: a systemd unit on Linux, a LaunchAgent on macOS. `docker.Loop` and `macos.Loop` are what it runs.
- `internal/system` is the only place that runs other programs; `internal/github` the only place that calls GitHub. Tests use `system.Recorder` and `httptest`.
- Everything the program writes comes from `templates/` folders embedded with `go:embed`. State lives in one directory (`internal/config.StateDir`), never in the checkout; only a macOS runner's job hooks and work directory live outside it, in paths without whitespace (`macos.hooksDir`, `macos.workDir`).
- Docker runner templates (`internal/runner/docker/templates/`) carry the reasons for their settings in comments: read them before changing one.

## Rules

- A Docker runner's container and its dind never get the PAT or a registration token, in any form (ADR 0004): a job is root there.
- Follows Marceltov/engineering-conventions; the rules here win where they differ. No Go page there: Spanwire/station is the model (ADR 0001).
- A runner's `.env` keys are read back by `apply` (`SETTINGS`), `list` and `run`: change `runner.CommonEnv` and the readers together. Changing what goes into `SETTINGS` recreates every runner on the next `apply`.
- Changing a command, flag or runners-file key changes README.md, DEPLOYMENT.md and `examples/runners.yaml` in the same PR.
- Code, docs and output in English.
- Architectural decisions go to `docs/adr/NNNN-*.md` (MADR).
