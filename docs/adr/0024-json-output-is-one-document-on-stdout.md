---
status: accepted
---

# JSON output uses one document on stdout for success or failure

Scripts that pass `--output json` must tell a missing prerequisite from a failed repair or a misread command line without parsing prose. We print exactly one JSON document on stdout per run, for success and failure alike, and leave stderr empty; the exit code keeps its meaning. Help remains plain text. A second interrupt forces an immediate exit and can prevent or truncate output (see [ADR 0025](0025-an-interrupt-cancels-the-running-repair.md)). In text mode, error messages stay plain text on stderr.

A failure document is an object with a top-level `"error"` key holding `"code"`, `"message"` and `"details"` (an array with one string per detail line, or an empty array if there are none). A command whose failure comes with a report, such as `doctor` or `setup`, puts the report's usual fields beside `"error"`. Success documents keep their shapes and never carry `"error"`, so a script can test for that key or the exit code.

Each release has a closed set of documented codes. The current codes are `usage`, `check_failed`, `no_checks`, `repair_failed`, `prerequisites_unmet`, `confirmation_required`, `cancelled`, `interrupted`, `definition_invalid`, `file_unreadable`, `dry_run_unsupported`, and `internal`. Scripts should treat an unrecognized code as a failure and show the message and details. A later release can add a code without breaking that fallback. Renaming or removing a code is a breaking change. The exit code for `usage` is 2. For `interrupted` it is 130 after SIGINT (Ctrl-C) or 143 after SIGTERM. On Windows, Ctrl-Break also gives 130. Every other failure exits with 1.

## Considered options

- **Only the exit-code classes as codes.** Rejected: a script still cannot tell a missing prerequisite from a failed repair.
- **One code per failure site** (`setup.confirmation_too_long`). Rejected: refactoring the program could change the error codes and break scripts.
- **One envelope for every document** (`{"ok":…,"result":…,"error":…}`). Rejected: breaks every documented success shape for no gain over the `"error"` key and the exit code.
- **A bare `{"error":…}` failure without the report.** Rejected: a failed `doctor` or `setup` would lose its observations.
- **Failure JSON on stderr, success on stdout.** Rejected: keeps the text-mode split, but a script has to capture and parse two streams.
- **Text error on stderr plus failure JSON on stdout.** Rejected: this prints the failure twice. A script that combines the two streams with `2>&1` would receive invalid JSON.

## Consequences

- The root help's "error messages go to stderr" holds for text mode only and must say so.
- The root help documents the failure shape and every code with a one-line meaning, and a test keeps that list equal to the code set; the README's rules table summarizes it. Commands' own help does not list codes, so the list cannot drift per command.
- With `--output json`, `setup` never asks a question and prints no plan before applying it: it needs `--yes` or `--dry-run`, and without either it fails with `confirmation_required` and changes nothing. A person or script can review the plan with `--dry-run` first. The final document carries the plan.
- A command line that fails before cobra reads `--output` is still reported as JSON when the last `--output` before `--` is `--output json` or `--output=json`. This scan decides only the format of the error, never what runs; `--output` with any other value, such as `yaml`, gives the usual plain-text usage error.
- A programming error can produce a report that cannot be encoded as a JSON object or that uses the reserved `"error"` field. The CLI omits the invalid report and explains why in `error.details`. It preserves the original failure code, message and exit status. If the command would otherwise have succeeded, it fails with `internal` and exit code 1.
- A broken output stream can prevent delivery of the document. If writing a JSON failure document fails, the output failure takes precedence and the CLI exits with 1. After a partial write it never appends a second document.
- The code set includes `cancelled` for a declined, unreadable or overlong answer. Today only text mode prompts or discards terminal input. In JSON mode, missing approval gives `confirmation_required`.
