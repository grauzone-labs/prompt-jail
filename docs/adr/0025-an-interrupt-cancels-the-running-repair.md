---
status: accepted
---

# An interrupt cancels the running repair and reports step outcomes without a recheck

A user who presses Ctrl-C during `setup` wants it to stop and to learn what changed. The CLI cancels every command's context on the first SIGINT or SIGTERM: the running repair's `Apply` receives the cancellation and stops or finishes, as its contract already requires it to leave the prerequisite safe to check and retry; later steps are skipped. `setup` then reports each step's outcome, with `interrupted` for a step cancelled while running, and does not inspect the workstation again. A second signal ends the process at once. The command exits with 130 after SIGINT (Ctrl-C or Ctrl-Break on Windows) or 143 after SIGTERM, and fails with the `interrupted` code of [0024](0024-json-output-is-one-document-on-stdout.md).

## Considered options

- **Let the running repair finish, cancel only later steps.** Rejected: a package install can take minutes after the user asked to stop.
- **Recheck after the interrupt, bounded or not.** Rejected: checks can be slow (Proxmox over SSH), the user asked to stop, and the step outcomes already say which fixes were applied; `setup --dry-run` shows the current state on demand.
- **Handle signals in `setup` only.** Rejected: an interrupted `--output json` run of another command would print no document.
- **One new exit code, or exit code 1.** Rejected: 130 and 143 are what shells and CI runners already read as "stopped by a signal".

## Consequences

- Every command ends an interrupt with the `interrupted` failure; only `setup` adds a report. `doctor` reports nothing, so checks cancelled by the signal never pass for ERROR results.
- A repair that ignores cancellation keeps running until the second signal, which ends the process without a report.
