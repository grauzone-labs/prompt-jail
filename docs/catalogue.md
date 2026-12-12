# Catalogue

Run `prompt-jail agent list --available` to see available agents or
`prompt-jail module list` to see modules. Both commands show the catalogue
version and source. You need no sandbox.
Neither command lists tools. To inspect one, [preview its local YAML file](definitions.md#preview-a-definition).

## Where the catalogue comes from

The **embedded baseline** is the signed catalogue in the binary. To use it
directly, run `prompt-jail module list --offline` or `prompt-jail agent list --available --offline`.

- A **source build** always reads the baseline. Its heading says `no catalogue server configured`.
  The repository ships an empty baseline. [Try a nonempty catalogue locally](catalogue-build.md#try-a-download-with-go).
- A **configured build** includes a server URL, a trusted public key and a signed baseline.
  Each list downloads the full catalogue unless you use `--offline`.

## Reading JSON output

Run `prompt-jail module list --offline --output json`. For `server_configured`,
`true` means a configured build. This example shows a source build.

```json
{"source":"embedded","catalogue_version":1,"server_configured":false,"fallback":false,"modules":[]}
```

| JSON field | Meaning |
| --- | --- |
| `source` | `remote` for a verified download or `embedded` for the baseline. |
| `catalogue_version` | Revision number, independent of the CLI version. |
| `server_configured` | Whether the CLI has a server, even with `--offline`. |
| `fallback` | `true` only after automatic fallback to the baseline. |
| `agents` or `modules` | Entries sorted by `name`, with `version` and `description`. |

## Troubleshooting downloads

**Warning with a list (exit 0).** With no reply, the CLI warns on standard
error and shows the possibly outdated baseline.

**Error with no list (exit 1).** Retry with `--offline` to see the baseline.
HTTP errors, redirects, certificate failures, unexpected replies, incomplete
data and failed verification stop the command. Sign in if your network requires it.
If `--offline` fails too, ask whoever supplied your CLI for a corrected build
or [check your own build](catalogue-build.md#build-errors).

[Find your message, proxy settings or support contact](catalogue-errors.md).

## Limits of verification

A signed download must have a higher version than the baseline or match its
document byte for byte at the same version. The CLI keeps no history. A server
can replay a signed revision at or above that floor. Blocking the connection can force fallback.
Either can hide a security fix. Changing the trusted key requires
[a new build with a matching baseline](catalogue-build.md).
