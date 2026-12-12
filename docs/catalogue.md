# Catalogue

Run `prompt-jail agent list --available` or `prompt-jail module list` on your
workstation to see available agents or modules. Neither command lists tools.
You can do this before creating a sandbox. The commands show the catalogue
version and source, then the name, version and description of each match.

A **source build** uses the repository defaults. It has no catalogue
server and reads the signed copy in the program, called the **embedded
baseline**. The initial baseline is empty. A **configured build** includes
a server URL and the public key for verifying catalogue downloads.

To check your build without contacting a server, run
`prompt-jail module list --offline --output json`. Look for
`server_configured`. A source build prints the following result.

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

## Choosing the catalogue source

Use `--offline` to skip the download and list the signed copy in the
program (the embedded baseline). If the connection fails or times out
before a reply, the command warns you and uses this copy. It may be
out of date. An error reply, an incomplete or invalid reply, or a
failed security check stops the command with exit code 1. You can
still use `--offline` to see the verified copy.

For example, if you turn off Wi-Fi and have no other connection, the
CLI shows the embedded baseline. If the catalogue server answers that
it is temporarily unavailable, the CLI shows that error instead. To
choose the baseline yourself, run `prompt-jail module list --offline`
or `prompt-jail agent list --available --offline`. The CLI verifies the
baseline before using it.

### Proxy settings and time limits

By default, a build configured with a catalogue server requests the entire
signed catalogue over HTTPS each time you list components. The CLI uses
`HTTPS_PROXY` and `NO_PROXY` (or their lowercase forms) for proxy settings.
Connecting, negotiating TLS and waiting for response headers each have
a separate five-second limit. The whole request, including opening a
proxy tunnel and downloading the body, has a one-minute deadline. Once
the headers arrive, the CLI has the rest of that minute to read the body.

### Troubleshooting downloads

Look at the message on standard error. Explicit `--offline` use and
builds without a server produce no warning.

| What you see | What to do |
| --- | --- |
| A warning that the list may be out of date | The CLI used the embedded baseline. Check your connection and retry for a current list. |
| “could not complete the exchange” | Check your network and proxy settings. The server may have cancelled the request or replied in plain HTTP instead of HTTPS. |
| A certificate error | If your network requires a sign-in, complete it and retry. If the error persists, ask your network administrator to check the certificate. |
| An HTTP error such as 503 (service unavailable) | Check whether the catalogue server or proxy is down and retry later. |
| An incomplete reply | Retry on a stable connection. |
| A rejected signature or catalogue revision | The CLI refused the download. Report the error to the catalogue maintainer. |

Only the warning leaves a list on standard output. The errors above
stop the command with exit code 1. You can still add `--offline` to
choose the verified baseline.

A connection that closes before a reply, including during the TLS
handshake that sets up the secure connection, triggers fallback. A
server that replies with an error or redirects the request has
answered, so the CLI stops. See the [build guide](catalogue-build.md#download-failures)
for the precise rules.

## Limits of verification

A valid signature confirms that the revision was signed with the expected
key. It cannot tell you whether a newer revision exists. Blocking the
connection can force the list commands to show an outdated baseline.

The CLI refuses revisions older than its baseline. A download with the
same version must contain the same document bytes, even if the signature
has changed. The CLI keeps no history of previous downloads. A server
could therefore replay an older signed revision at or above the baseline,
including one that predates a security fix. Each build trusts one key.
Changing that key requires a new build with a baseline signed by the
new key.

For the document format, signing instructions and a local trial with
two revisions, see [Building a signed catalogue](catalogue-build.md).
