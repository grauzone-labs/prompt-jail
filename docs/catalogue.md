# Catalogue

Run `prompt-jail agent list --available` to see available agents or
`prompt-jail module list` to see modules. Both commands show the catalogue
version and source. You need no sandbox.
Neither command lists tools. If you have a tool’s local YAML file,
[preview its definition](definitions.md#preview-a-definition).

## Where the catalogue comes from

The **embedded baseline** is the signed catalogue in the binary. To use it
directly, run `prompt-jail module list --offline` or `prompt-jail agent list --available --offline`.

- A **source build** always reads the baseline. Its heading says `no catalogue server configured`.
  The repository ships an empty baseline. [Try a nonempty catalogue locally](catalogue-build.md#try-a-download-with-go).
- A **configured build** includes a server URL, a trusted public key and a signed baseline.
  Each list downloads the full catalogue unless you use `--offline`.

## Reading JSON output

Check `server_configured` in `prompt-jail module list --offline --output json`.
`true` means a configured build. The example below shows a source build (`false`).

```json
{"source":"embedded","catalogue_version":1,"server_configured":false,"fallback":false,"modules":[]}
```

| JSON field | Meaning |
| --- | --- |
| `source` | `remote` for a verified download or `embedded` for the baseline. |
| `catalogue_version` | Revision number, independent of the CLI version. |
| `server_configured` | `true` if this build has a catalogue server, even when you use `--offline`. |
| `fallback` | `true` only when the CLI attempted a download and automatically used the baseline. |
| `agents` or `modules` | Entries sorted by `name`, with `version` and `description`. |

## Troubleshooting downloads

Your **CLI provider** distributed your copy of `prompt-jail`. The **catalogue publisher**
serves the signed revisions. If you don’t know who publishes the signed catalogue,
ask your CLI provider. For **network support**, contact whoever manages your
network or proxy.

**Warning with a list (exit 0).** With no reply, the CLI warns on standard error
and uses the baseline, which may be stale.

- `hostname lookup failed` — Check DNS and [proxy settings](#proxy-settings-and-time-limits). Ask your CLI provider to confirm the address.
- `could not connect` — Check your network and [proxy settings](#proxy-settings-and-time-limits) before retrying.
- `could not get a reply` — Retry on a stable connection.

**Error with no list (exit 1).** HTTP errors from the server or proxy,
unexpected replies, incomplete data and failed verification stop the command.
Use `--offline` for the baseline. If that fails too, [check your build](#build-errors).

| Error message excerpt | What to do |
| --- | --- |
| `could not complete the exchange with the catalogue server or proxy` | Ask network support to check the connection and proxy settings. If both work, contact the catalogue publisher. |
| `could not verify the TLS certificate for the catalogue connection` | Sign in to the network if required. If retrying fails, ask network support to check the certificate. |
| `catalogue server returned HTTP 301`, `HTTP 302`, `HTTP 303`, `HTTP 307` or `HTTP 308` | Ask the catalogue publisher to serve the file without redirecting. |
| `catalogue server returned HTTP 401` or `catalogue server returned HTTP 403` | Ask the catalogue publisher to allow downloads without sign-in. |
| `catalogue server returned HTTP 404` | Ask the catalogue publisher to check the URL. |
| `proxy returned HTTP 403` | Ask network support whether the proxy allows HTTPS connections to the catalogue server. |
| `proxy returned HTTP 407` | Check your proxy sign-in details and retry. |
| `HTTP 500`, `HTTP 502`, `HTTP 503` or `HTTP 504` from the server or proxy | Retry later or use `--offline` to see the baseline now. |
| `unsupported catalogue schema` | Use `--offline`. Ask your CLI provider for a compatible version or the catalogue publisher for schema 1 at the configured URL. |
| `could not read the complete catalogue response` | Retry on a stable connection. |

Report other HTTP codes from the server to the catalogue publisher and from
the proxy to network support. For rejected downloads, contact the catalogue publisher.
Include `prompt-jail version` output and the full error, such as
`catalogue signature is missing or uses an unsupported format`,
a `catalogue document` error, a download over 16 MiB after decompression,
an older version or an invalid definition.

## Build errors

If `--offline` also fails, ask your CLI provider for a corrected build.
If you built it yourself,
[check the embedded settings, key and baseline](catalogue-build.md#build-errors).

## Proxy settings and time limits

The CLI uses `HTTPS_PROXY` and `NO_PROXY` or their lowercase forms.
Connecting, negotiating TLS and waiting for headers each have a five-second
limit. The entire request, including the proxy tunnel and response body,
has a one-minute deadline.

## Limits of verification

A signed download must have a higher version than the baseline or match its
document byte for byte at the same version. The CLI keeps no history. A server
can replay a signed revision at or above that floor. Blocking the connection can force fallback.
Either can hide a security fix. Changing the trusted key requires
[a new build with a matching baseline](catalogue-build.md).
