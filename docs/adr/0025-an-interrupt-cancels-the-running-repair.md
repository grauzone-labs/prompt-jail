---
status: accepted
---

# An interrupt cancels the running repair and reports step outcomes without a recheck

A user who presses Ctrl-C during `setup` wants to stop and learn what changed. The CLI cancels the command's context on the first SIGINT or SIGTERM. On Windows, Ctrl-C and Ctrl-Break both count as SIGINT. A running repair receives the cancellation and can stop or finish. It may already have changed the workstation. Setup marks that step `interrupted`, skips later automatic fixes and reports the outcomes without checking the workstation again. The error message names `prompt-jail setup --backend <name> --dry-run` so the user can see what remains.

The command reports the `interrupted` failure described in [JSON output ADR 0024](0024-json-output-is-one-document-on-stdout.md). It exits with 130 after SIGINT (Ctrl-C) or 143 after SIGTERM. On Windows, Ctrl-Break also gives 130. A second signal forces immediate exit with the first signal's exit code. In text mode the CLI writes one final line to stderr, which can interrupt a report already being written. In JSON mode a forced exit can leave stdout empty or truncate a document being written.

On Windows, [Go reports console close, logoff and shutdown events as SIGTERM](https://pkg.go.dev/os/signal#hdr-Windows). Windows can terminate the process before it finishes reporting or exits with 143.

## Considered options

- **Skip later steps without sending cancellation to the running repair.** Rejected: a package install can take minutes after the user asked to stop.
- **Recheck after the interrupt, bounded or not.** Rejected: checks can be slow (Proxmox over SSH), the user asked to stop, and the step outcomes already say which fixes were applied; `setup --dry-run` shows the current state on demand.
- **Handle signals in `setup` only.** Rejected: an interrupted `--output json` run of another command would print no document.
- **One new exit code, or exit code 1.** Rejected: 130 and 143 are what shells and CI runners already read as "stopped by a signal".

## Consequences

- The CLI listens for SIGINT and SIGTERM even if a parent shell ignored SIGINT when starting a background job. A Ctrl-C sent to the whole process group can cancel that job too.
- Every interrupted command returns the `interrupted` failure. Only `setup` adds a report, and only once it starts applying fixes. An interrupt during the initial inspection, confirmation or a dry run produces no report. A cancelled `doctor` inspection also produces no report, so its unfinished checks never appear as ERROR results.
- If a command panics while responding to cancellation, the interrupt still determines the exit code. The error message reports the bug without revealing the panic value.
- A terminal read or a wait to open a named pipe can stay blocked after cancellation. The CLI stops waiting for that read, publishes the interrupt result and exits. Process exit releases the read. Repairs run on the command goroutine so shutdown waits for them.
- A repair that ignores cancellation can delay shutdown. A second signal forces prompt-jail to exit and can prevent or truncate the report. A child process such as an installer may continue running, especially if only prompt-jail received the signal. Checking the workstation or retrying setup while the installer is still running can give misleading results or start a second installation.
- In an interrupted repair report, `shared` and `checks` are null. A script can distinguish an unavailable inspection from a completed inspection with empty lists. The error details include any additional repair diagnostic and warn when a restart may be needed.
- The CLI buffers each command's stdout until the action returns so it can replace the result with an interrupt report. A signal received before the CLI commits the result can replace even a successful run. In that case setup still reports the completed steps and exits with 130 or 143. A future command that streams output will need a separate decision about interruption.
