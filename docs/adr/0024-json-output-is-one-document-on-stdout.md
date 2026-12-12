---
status: accepted
---

# With --output json, every run prints one JSON document on stdout

Scripts that pass `--output json` must tell a missing prerequisite from a failed repair or a misread command line without parsing prose. We print exactly one JSON document on stdout per run, for success and failure alike, and leave stderr empty; the exit code keeps its meaning. In text mode, error messages stay plain text on stderr.

A failure document is an object with a top-level `"error"` key holding `"code"`, `"message"` and `"details"` (a list of strings, one per detail line). A command whose failure comes with a report, such as `doctor` or `setup`, puts the report's usual fields beside `"error"`. Success documents keep their shapes and never carry `"error"`, so a script can test for that key or the exit code.

The code is one of a closed, documented set, each naming what a script would do differently: `usage`, `check_failed`, `no_checks`, `repair_failed`, `prerequisites_unmet`, `confirmation_required`, `cancelled`, `interrupted`, `definition_invalid`, `file_unreadable`, `dry_run_unsupported`, `internal`. Adding a code is compatible; renaming or removing one is breaking. `usage` always pairs with exit code 2, `interrupted` with 130 after SIGINT (and Ctrl-C or Ctrl-Break on Windows) or 143 after SIGTERM, every other code with exit code 1.

## Considered options

- **Only the exit-code classes as codes.** Rejected: a script still cannot tell a missing prerequisite from a failed repair.
- **One code per failure site** (`setup.confirmation_too_long`). Rejected: the codes would follow the code's structure, so refactoring would break scripts.
- **One envelope for every document** (`{"ok":…,"result":…,"error":…}`). Rejected: breaks every documented success shape for no gain over the `"error"` key and the exit code.
- **A bare `{"error":…}` failure without the report.** Rejected: a failed `doctor` or `setup` would lose its observations.
- **Failure JSON on stderr, success on stdout.** Rejected: keeps the text-mode split, but a script has to capture and parse two streams.
- **Text error on stderr plus failure JSON on stdout.** Rejected: changes what stdout means while printing every message twice.

## Consequences

- A diagnostic that fails, such as `doctor` with a check that reports ERROR, puts its report inside the failure document instead of on stderr.
- The root help's "error messages go to stderr" holds for text mode only and must say so.
- The root help documents the failure shape and every code with a one-line meaning, and a test keeps that list equal to the code set; the README's rules table summarises it. Commands' own help does not list codes, so the list cannot drift per command.
- With `--output json`, `setup` never asks a question and prints no plan before applying it: it needs `--yes` or `--dry-run`, and without either it fails with `confirmation_required` and changes nothing. A person reviews the plan with `--dry-run --output json` first; the final document carries the plan.
- A command line that fails before cobra reads `--output` is still reported as JSON when the raw words before `--` end with `--output json` or `--output=json` as the last `--output`. This scan decides only the format of the error, never what runs; `--output` with any other value, such as `yaml`, gives a text `usage` error.
