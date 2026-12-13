---
status: accepted
date: 2026-12-13
decision-makers: Marcel Bruckner
---

# One Go program, released with goreleaser, replaces the shell scripts

## Context and Problem Statement

Runners were set up by `register.sh` and `deregister.sh` (about 480 lines of bash with inline Python for JSON) run from a
checkout of this repository, plus `prune-dind.sh` and two schedulers. A second kind of runner, native macOS runners for
Xcode jobs, would have added a third again (https://github.com/Marceltov/github-runner/pull/16). The homelab's Ansible
role checks the repository out at a pinned commit to run the scripts. How should the tool be built and installed, so a
second and later a third kind of runner fit cleanly, and others can install it?

## Decision Drivers

- One implementation per kind of runner behind one interface; shared flag parsing, PAT lookup, numbering and GitHub calls
  written once.
- Installable without a checkout, an interpreter or a compiler on the host.
- Little code: a rewrite is cheap now and gets dearer with every kind.

## Considered Options

- Keep the shell scripts and add `--macos`.
- Python, run from a checkout with `uv`.
- Go, released as binaries.
- Rust, released as binaries.

## Decision Outcome

Chosen: Go, released as binaries. One static binary per platform with its templates embedded (`go:embed`), its state in
one directory per host instead of the checkout. Releases follow Spanwire/station, the sibling Go project: a tag `vX.Y.Z`
on `main`, goreleaser builds archives for Linux and macOS on amd64 and arm64, `checksums.txt`, CycloneDX SBOMs, a `.deb`
and a Homebrew cask in Marceltov/homebrew-tap, and CI attests their provenance. Python would need a checkout and `uv` on
every host; Rust gives the same distribution as Go with more effort and no sibling project to copy from.

### Consequences

- Good, because hosts install a package (`brew install marceltov/tap/github-runner`, the `.deb`) and nothing else.
- Good, because a kind of runner is one package implementing `runner.Runner`; the GitHub API, the process calls and the
  state directory are shared and tested without Docker, launchd or GitHub.
- Good, because the Ansible role installs a released version instead of tracking a commit.
- Bad, because there is a release pipeline to keep working: a deploy key for the tap, goreleaser and syft versions.
- Bad, because the engineering conventions have no Go page; station is the reference, and its choices are copied rather
  than decided once for every repository.
- Bad, because the binary is not notarized: the cask removes the quarantine attribute, as station's does.
- Bad, because runners registered by the shell scripts live in the old checkout's `runners/`; they are removed with the
  old `deregister.sh` and registered again (DEPLOYMENT.md, "Moving from the shell scripts").
