# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

github-runner: one Go program that registers GitHub Actions self-hosted runners on a machine, as Docker runners with their own Docker-in-Docker or as native macOS runners for Xcode jobs.

## Commands

- Test: `go test -race ./...`; one test: `go test -race -run TestName ./internal/runner/macos/`
- Vet: `go vet ./... && GOOS=darwin go vet ./... && GOOS=linux go vet ./...`
- Format: `gofmt -w .` (CI fails on unformatted files); docs: `npx prettier@3 --write '*.md' docs`
- ShellCheck (CI): `shellcheck internal/runner/docker/templates/job-completed-hook.sh`
- Local release build: `go run github.com/goreleaser/goreleaser/v2@latest release --snapshot --clean`
- Release: `git tag -a vX.Y.Z -m "<headline>" && git push origin vX.Y.Z` on `main`; `.github/workflows/release.yml` does the rest.

## Architecture

- `cmd/github-runner/main.go`: the subcommands; `run()` is main without the process, which the tests call.
- `internal/runner`: the `Runner` interface (`Preflight`, `Register`, `Stop`), the runner directory, deregistering. One package per kind: `internal/runner/docker`, `internal/runner/macos`. A new kind is a new package and a line in `kinds()` and `cmdRegister`.
- `internal/system` is the only place that runs other programs; `internal/github` the only place that calls GitHub. Tests use `system.Recorder` and `httptest`.
- Everything the program writes comes from `templates/` folders embedded with `go:embed`. State lives in one directory (`internal/config.StateDir`), never in the checkout.
- Docker runner templates (`internal/runner/docker/templates/`) carry the reasons for their settings in comments: read them before changing one.

## Rules

- Follows Marceltov/engineering-conventions; the rules here win where they differ. No Go page there: Spanwire/station is the model (ADR 0001).
- A runner's `.env` keys are read back by `deregister`, `list` and `run`: change `runner.CommonEnv` and the readers together.
- Changing a command or flag changes README.md and DEPLOYMENT.md in the same PR.
- Code, docs and output in English.
- Architectural decisions go to `docs/adr/NNNN-*.md` (MADR).
