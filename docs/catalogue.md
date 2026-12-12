# Catalogue

Run `prompt-jail agent list --available` to see available agents or
`prompt-jail module list` to see modules. Both commands show the catalogue
version and source. You need no sandbox.
Neither command lists tools. If you have a tool’s local YAML file,
[preview its definition](definitions.md#preview-a-definition).

## Where the catalogue comes from

The **embedded baseline** is the signed catalogue in the CLI binary.
To read it without a download, run `prompt-jail module list --offline`
or `prompt-jail agent list --available --offline`.

- A **source build** has no catalogue server and always reads the baseline.
  The list heading says `no catalogue server configured`.
  The repository ships an empty baseline. You can
  [try a nonempty catalogue with Go](catalogue-build.md#try-a-download-with-go).
- A **configured build** includes a server URL, a trusted public key and a
  baseline signed with the matching private key. It downloads the whole
  catalogue on each list command unless you use `--offline`.

## Reading JSON output

Check `server_configured` in `prompt-jail module list --offline --output json`.
`true` means a configured build. The example below shows a source build (`false`).

```json
{"source":"embedded","catalogue_version":1,"server_configured":false,"fallback":false,"modules":[]}
```

| JSON field | Meaning |
| --- | --- |
| `source` | `remote` for a verified download or `embedded` for the baseline. |
| `catalogue_version` | The number that identifies the signed catalogue revision, independent of the prompt-jail version. |
| `server_configured` | `true` if this build has a catalogue server, even when you use `--offline`. |
| `fallback` | `true` only when the CLI attempted a download and automatically used the baseline. |
| `agents` or `modules` | A list sorted by name. Each entry has `name`, `version` and `description`. |

## Troubleshooting downloads

Your **CLI provider** distributed your copy of `prompt-jail`. The **catalogue publisher**
serves the signed revisions. If you don’t know who publishes the signed catalogue,
ask your CLI provider. For **network support**, contact whoever manages your
network or proxy.

**Warning with a list (exit 0).** The CLI used the embedded baseline, which may
be stale. Check the warning on standard error.

- `hostname lookup failed` can mean a misspelled hostname or DNS outage.
  Check proxy settings and ask your CLI provider to confirm the server address.
- `could not connect` means the connection never opened.
  Check your network and proxy settings before retrying.
- `could not get a reply` means the connection dropped or timed out
  before a reply. Retry on a stable connection.

**Error with no list (exit 1).** HTTP errors from the server or proxy,
unexpected replies, incomplete data and failed verification stop the command.
Use `--offline` for the baseline. If that fails too, [check your build](#build-errors).

| Error message excerpt | What to do |
| --- | --- |
| `could not complete the exchange with the catalogue server or proxy` | Ask network support to check the connection and proxy settings. If both are working, ask the catalogue publisher to check the server. |
| `could not verify the TLS certificate for the catalogue connection` | If your network requires a sign-in, complete it and retry. If the error persists, ask network support to check the certificate. |
| `catalogue server returned HTTP 301`, `HTTP 302`, `HTTP 303`, `HTTP 307` or `HTTP 308` | The CLI refuses redirects. Ask the catalogue publisher to serve the file at the configured URL. |
| `catalogue server returned HTTP 401` or `catalogue server returned HTTP 403` | Ask the catalogue publisher to check whether the configured URL allows downloads without signing in. |
| `catalogue server returned HTTP 404` | Ask the catalogue publisher to check that the file is available at the configured URL. |
| `proxy returned HTTP 403` | Ask network support whether the proxy allows HTTPS connections to the catalogue server. |
| `proxy returned HTTP 407` | Check your proxy sign-in details and retry. |
| `HTTP 500`, `HTTP 502`, `HTTP 503` or `HTTP 504` from the server or proxy | Retry later or use `--offline` to see the baseline now. |
| `unsupported catalogue schema` | Use `--offline` for now. Ask your CLI provider for a compatible version. If none is available, ask the catalogue publisher to restore schema 1 at the configured URL. |
| `could not read the complete catalogue response` | Retry on a stable connection. |

Report other HTTP codes from the catalogue server to the catalogue publisher
and codes from the proxy to network support. If only the downloaded catalogue
fails verification, contact the catalogue publisher.
Include the output of `prompt-jail version` and the full error.

<details>
<summary>Examples of catalogue rejection messages</summary>

- `catalogue signature rejected because it does not match the catalogue and public key` or `catalogue signature is missing or uses an unsupported format`
- `catalogue purpose must be prompt-jail/catalogue`
- `is older than embedded version` or `differs from the embedded baseline at version`
- `signed catalogue is missing or malformed` or `signed catalogue exceeds the 16 MiB limit`
- `catalogue document has an unknown field at byte offset` or `catalogue document has a duplicate field at byte offset`
- `catalogue document has invalid JSON at byte offset` or `catalogue document has an invalid value at byte offset`
- `catalogue document is not valid JSON` or `catalogue must use schema 1` or `catalogue must contain a positive version and a definitions array`
- `catalogue defines module "example" more than once`
- `the file "requirements.txt" is missing`, `no step references the file` or `the catalogue contains a file that no step references`
- `catalogue definition 1 is invalid`

</details>

## Build errors

If `--offline` also fails, ask your CLI provider for a corrected build.
If you built it yourself,
[check the embedded settings, key and baseline](catalogue-build.md#build-errors).

## Proxy settings and time limits

HTTPS requests respect `HTTPS_PROXY` and `NO_PROXY` or their lowercase forms.
Connecting, negotiating TLS and waiting for headers each have a five-second
limit. The entire request, including the proxy tunnel and response body,
has a one-minute deadline.

## Limits of verification

Downloads must be newer than the baseline or match its document byte for
byte at the same version. A signature verifies the bytes against the trusted key.
The CLI keeps no download history, so a server can replay a signed revision
at or above the baseline. Blocking the connection can force the baseline.
Either can hide a security fix.

Each build trusts one key. Changing it requires a new build with a matching
signed baseline. See [Building a signed catalogue](catalogue-build.md) for
the format, signing steps and a local trial.
