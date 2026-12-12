# Catalogue

Run `prompt-jail agent list --available` or `prompt-jail module list` on your
workstation to see available agents or modules. Neither command lists tools.
You can do this before creating a sandbox. The commands show the catalogue
version and source, then the name, version and description of each match.

## Choosing the catalogue source

The **embedded baseline** is the signed catalogue in the CLI binary.
Use `--offline` to read it without contacting the server.
If the server or proxy is unreachable, or the connection drops or times
out before a reply, the CLI warns and uses this copy. It may be out of date.
Error replies, protocol errors, incomplete or invalid data and failed
security checks stop the command with exit code 1.

To choose the baseline yourself, run `prompt-jail module list --offline` or
`prompt-jail agent list --available --offline`.

A **source build** uses the repository defaults. It has no catalogue
server and always reads the embedded baseline, which is initially empty.
A **configured build** includes a catalogue server URL, a trusted public
key and an embedded baseline signed with the matching private key.
With Wi-Fi off and no other connection, it shows that baseline.

## Reading JSON output

To check your build without contacting a server, run
`prompt-jail module list --offline --output json`. Look for
`server_configured`. A source build prints the following result.

```json
{
  "source": "embedded",
  "catalogue_version": 1,
  "server_configured": false,
  "fallback": false,
  "modules": []
}
```

| JSON field | Meaning |
| --- | --- |
| `source` | `remote` for a verified download or `embedded` for the baseline. |
| `catalogue_version` | The number that identifies the signed catalogue revision, independent of the prompt-jail version. |
| `server_configured` | `true` if this build has a catalogue server, even when you use `--offline`. |
| `fallback` | `true` only when the CLI attempted a download and automatically used the baseline. |
| `agents` or `modules` | A list sorted by name. Each entry has `name`, `version` and `description`. |

## Troubleshooting downloads

### Warning with a list (exit 0)

If you see `could not get a reply from the catalogue server or proxy`,
the command succeeded using the embedded baseline. Check your connection
and retry for a current list. The warning goes to standard error and the
list goes to standard output.

### Error with no list (exit 1)

For a verified list while you investigate, add `--offline`. If that also
fails, [check your build](#build-errors). If a proxy answers with an
error, the CLI reports it even when the proxy cannot reach the server.

| Error message | What to do |
| --- | --- |
| `could not complete the exchange with the catalogue server or proxy` | Check your network and proxy settings. If it keeps happening, report the error to the server or proxy administrator. Use `--offline` for the baseline. |
| `could not verify the TLS certificate for the catalogue connection` | If your network requires a sign-in, complete it and retry. If the error persists, ask your network administrator to check the certificate. |
| `catalogue server returned HTTP 503` or `proxy returned HTTP 503` | The service is temporarily unavailable. Retry later or add `--offline` to see the baseline now. |
| `proxy returned HTTP 407` | Check your proxy sign-in details and retry. |
| `proxy returned HTTP 403` or `catalogue server returned HTTP 403` | Access was denied. Check that you have permission to use the service. |
| `could not read the complete catalogue response` | Retry on a stable connection. |

For other HTTP errors, report the code to the server or proxy administrator.
If the CLI rejects the downloaded catalogue, send the error to the
catalogue maintainer.

<details>
<summary>Which details should I include?</summary>

| Message excerpt | What to include |
| --- | --- |
| `catalogue signature rejected because it does not match the catalogue and public key` or `catalogue signature must be a keyed Cosign v0.3 blob bundle` | The signature error and your CLI version. |
| `is older than embedded version` or `differs from the embedded baseline at version` | Any catalogue versions shown. |
| `signed catalogue is missing or malformed` or `signed catalogue exceeds the 16 MiB limit` | The full message about the missing, damaged or oversized download. |
| `catalogue document has an unknown field at byte offset` or `catalogue document has a duplicate field at byte offset` | The field error and its position in the document. |
| `catalogue document has invalid JSON at byte offset` or `catalogue document has an invalid value at byte offset` | The error and its position in the document. |
| `catalogue document is not valid JSON` or `catalogue must use schema 1 and contain a positive version and a definitions array` | The full document error. |
| `catalogue defines module "example" more than once` | The component kind and name. |
| `the file "requirements.txt" is missing`, `no step references the file` or `the catalogue contains a file that no step references` | The definition number and any file name shown. |
| `catalogue definition 1 is invalid` | The definition number and the listed problems. |

</details>

## Build errors

If `--offline` also fails, the CLI may have been built with invalid
server settings, a bad public key or an invalid embedded baseline.
Ask the provider of your CLI for a corrected build. If you built it
yourself, [look up the build error](catalogue-build.md#build-errors).

## Proxy settings and time limits

By default, a configured build requests the entire signed catalogue
over HTTPS each time you list components. The CLI uses
`HTTPS_PROXY` and `NO_PROXY` (or their lowercase forms) for proxy settings.
Connecting, negotiating TLS and waiting for response headers each have
a separate five-second limit. The whole request, including opening a
proxy tunnel and downloading the body, has a one-minute deadline. Once
the headers arrive, the CLI has the rest of that minute to read the body.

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
