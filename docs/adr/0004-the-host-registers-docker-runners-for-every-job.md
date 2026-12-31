---
status: accepted
date: 2026-12-31
decision-makers: Marcel Bruckner
---

# The host registers Docker runners for every job; the container never holds a credential that can register

## Context and Problem Statement

A Docker runner's container held the PAT that manages the organization's self-hosted runners, because the image registers
the runner itself, again after every job. Jobs run as root in that container, so any step can read the PAT from the
environment or from `/proc/1/environ`. With it a job can register runners in any runner group and edit the groups: a
group's limits to repositories or workflows then protect nothing. How does a runner register for every job without giving
the job the means to register others?

## Decision Drivers

- Nothing a job can reach may register another runner: environment, files, mounts, process arguments, services.
- A runner lands in the group the runners file names or nowhere, never in Default instead.
- `apply` upgrades an existing machine, and stays the only way to change runners (ADR 0003).
- What a job leaves for the next one to reuse (tool cache, browsers, npm cache) stays: rewriting it wears the disk.

## Considered Options

- Unset the variable before the runner starts (the image's `UNSET_CONFIG_VARS`).
- Give the container a registration token instead of the PAT.
- A token broker in a container next to the runner.
- A service on the host that gets a just-in-time configuration per job and starts the container with it.

## Decision Outcome

Chosen: a service on the host. `github-runner run <name>`, a systemd unit on Linux and a LaunchAgent on macOS, as macOS
runners already had, looks up the runner group's ID, asks GitHub for a just-in-time configuration
(`generate-jitconfig`), starts the runner's container with only that, waits for it to end and begins again.

- Unsetting changes the shell's children, not PID 1's environment, which root reads in `/proc/1/environ`.
- A registration token lasts an hour, can be used again, and its holder chooses the group. A broker that a job can reach
  hands out the same thing.
- A just-in-time configuration is for one runner, whose group and labels GitHub fixed when it was made, and for one job.

Such a registration always takes one job, so a Docker runner has no persistent registration any more; `ephemeral: false`
is accepted and changes nothing. The same container is started again for the next job, so its filesystem stays as before.
The runners' `SETTINGS` say `registration: jit`, which makes the next `apply` recreate every runner that got the PAT.
`apply` also checks that the group exists before it changes anything, and writes a changed PAT into the runners' `.env`,
since a leaked PAT is only harmless once it is replaced.

### Consequences

- Good, because neither container holds, mounts or can ask for the PAT or a registration token.
- Good, because a mistyped group stops `apply` instead of a runner turning up in the wrong one.
- Good, because the service brings back a runner whose container is gone.
- Good, because the PAT needs no more permission than before.
- Bad, because Docker runners on Linux now need systemd, and a stopped service means no new jobs.
- Bad, because the first `apply` recreates every Docker runner and cuts off the jobs running then.
- Bad, because the privileged Docker-in-Docker sidecar stays: on bare metal or in a VM, a job that sets out to can reach the host
  through it, and the PAT there. Every job can also reach the other runners' sidecars on the shared network. This decision
  takes away the PAT that lay open, not that way out; it needs a decision of its own.
- Bad, because native macOS runners stay as they are: their jobs run as the user who owns the PAT's file (ADR 0002).
