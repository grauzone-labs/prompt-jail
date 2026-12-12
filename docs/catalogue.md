# Catalogue

Run `prompt-jail agent list --available` or `prompt-jail module list` on your
workstation to see available agents or modules. Neither command lists tools.
You can do this before creating a sandbox. The commands show the catalogue
version and source, then the name, version and description of each match.

A **source build** uses the repository defaults. It has no catalogue
server and reads the signed copy in the program, called the **embedded
baseline**. The initial baseline is empty. A **configured build** includes
a catalogue server URL, a trusted public key and an embedded baseline
signed with the matching private key.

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

By default, a configured build requests the entire signed catalogue
over HTTPS each time you list components. The CLI uses
`HTTPS_PROXY` and `NO_PROXY` (or their lowercase forms) for proxy settings.
Connecting, negotiating TLS and waiting for response headers each have
a separate five-second limit. The whole request, including opening a
proxy tunnel and downloading the body, has a one-minute deadline. Once
the headers arrive, the CLI has the rest of that minute to read the body.

## Troubleshooting downloads

The table shows common messages. Names and numbers are examples.
If a proxy cannot reach the server and returns an error, the CLI reports
the proxy error. Add `--offline` to skip the proxy and read the baseline.

| Message on standard error | What to do |
| --- | --- |
| `could not get a reply from the catalogue server or proxy` | Check your connection and retry for a current list. The warning means you are seeing the embedded baseline. |
| `could not complete the exchange with the catalogue server or proxy` | Check your network and proxy settings. The server may have cancelled the request or replied in plain HTTP instead of HTTPS. |
| `could not verify the TLS certificate for the catalogue connection` | If your network requires a sign-in, complete it and retry. If the error persists, ask your network administrator to check the certificate. |
| `catalogue server returned HTTP 503` or `proxy returned HTTP 503` | The service is temporarily unavailable. Retry later or add `--offline` to see the baseline now. For other codes, report the code to the catalogue or proxy administrator. |
| `could not read the complete catalogue response` | Retry on a stable connection. |
| `catalogue signature rejected because it does not match the catalogue and public key` | Report the failed signature check to the catalogue maintainer. |
| `is older than embedded version` or `differs from the embedded baseline at version` | Report the version numbers to the catalogue maintainer. |
| `signed catalogue is missing or malformed` or `signed catalogue exceeds the 16 MiB limit` | Ask the catalogue maintainer to check the published response and its size. |
| `catalogue signature must be a keyed Cosign v0.3 blob bundle` | Ask the catalogue maintainer to check the signature format. |
| `catalogue document has an unknown field at byte offset` or another document error | Send the maintainer the error, including the byte offset if present. |
| `catalogue must use schema 1 and contain a positive version and a definitions array` | Ask the maintainer to check the [catalogue document](catalogue-build.md#catalogue-document) against the supported schema. |
| `catalogue defines module "example" more than once` | Report the duplicate component name and kind to the maintainer. |
| `the file "requirements.txt" is missing` or `no step references the file` | Ask the maintainer to match the supplied files to the paths in the definition. |
| `catalogue definition 1 is invalid` | Report the definition number and the listed problems to the maintainer. |

If the connection drops before a reply starts, even while the CLI is
setting up the secure connection, the CLI uses the baseline. A server
can also cancel just the catalogue request and keep the connection open
(an HTTP/2 stream reset). In that case the CLI reports that it could
not complete the exchange. Redirects and HTTP errors count as replies.

## Build errors

The CLI checks its embedded settings and baseline even with `--offline`.
If you see one of these messages, ask the provider of your CLI for a
corrected build. If you built it yourself, [check the build inputs](catalogue-build.md#check-the-revision-and-build-the-cli).

| Message on standard error | What to check in the build |
| --- | --- |
| `invalid embedded catalogue server settings` | Check the JSON in `server.json` for invalid syntax or unexpected fields. |
| `catalogue server URL must use HTTPS without user information or a fragment` | Supply a direct HTTPS URL with a host and no credentials or fragment. |
| `catalogue public key is not base64-encoded` or `catalogue public key must be a DER-encoded ECDSA P-256 public key` | Convert the public key to DER and encode it in standard base64. |
| `invalid embedded baseline` | Check the rest of the message for a format or signature error. Verify that the baseline was signed with the matching private key. |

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
