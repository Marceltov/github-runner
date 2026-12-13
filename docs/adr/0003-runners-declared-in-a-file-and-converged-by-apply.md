---
status: accepted
date: 2026-12-13
decision-makers: Marcel Bruckner
---

# Runners are declared in a file and converged by `apply`

## Context and Problem Statement

The shell scripts, and the first cut of the Go program, changed runners with commands: `register` added runners,
`deregister` removed them, `schedule` installed the prune. What a machine should run lived nowhere but in the commands
someone had typed, or in an Ansible role that had to work out itself which runners to add or remove. With two kinds of
runners and several machines, how should a machine's runners be described and changed?

## Decision Drivers

- The runners a machine should have are written down where everyone finds them, and a change to them is reviewable.
- Running the same thing twice changes nothing, so Ansible (or a person) can run it on every deploy.
- What a run will change can be seen before it changes anything, like Ansible's check mode.
- No secret in what is written down.

## Considered Options

- Imperative commands (`register`, `deregister`, `schedule`), with Ansible working out the difference.
- A runners file and `apply`, with the imperative commands kept beside it.
- A runners file and `apply` as the only way.

## Decision Outcome

Chosen: a runners file and `apply` as the only way. The file lists every runner a machine should have (kind, org or
repository, labels, count, group, ephemeral, the name of the PAT variable, kind-specific settings) and whether the hourly
prune is installed. `github-runner apply <file>` resolves every PAT and checks the machine first, prints a plan (remove,
recreate, create; GitHub registrations of this machine left offline; the prune), and carries it out; `--check` or
`--dry-run` stops after the plan. Each runner's `.env` keeps the settings it was created with, so a changed entry
recreates exactly the runners it covers. Keeping `register` and `deregister` beside `apply` would let a machine drift
from its file, and the next `apply` would undo the change.

### Consequences

- Good, because the file is the whole truth about a machine's runners; the homelab's Ansible role writes it and runs
  `apply`, with no logic of its own.
- Good, because `apply` is idempotent and `--check` shows a change before it happens.
- Good, because PATs stay in `config.env`; the file names only the variable.
- Bad, because a runner can't be added for a moment without editing the file.
- Bad, because a changed setting recreates the runner: a job running on it at that moment is cut off.
- Bad, because names are fixed as `<host>-<name>-NN`; GitHub leftovers are deleted only when offline, since another
  machine's hostname can begin with this one's.
