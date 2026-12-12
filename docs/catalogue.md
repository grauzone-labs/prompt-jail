# Catalogue

Run `prompt-jail agent list --available` or `prompt-jail module list` on your
workstation to see available agents or modules. Neither command lists tools.
You can do this before creating a sandbox. The commands show the catalogue
version and source, then the name, version and description of each match.

The regular source build uses a signed copy of the catalogue included in
the program, called the **embedded baseline**. The initial baseline is empty.
For example, `prompt-jail module list --output json` prints the following
in a source build.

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

If the connection drops, look at the message on standard error. A
warning that the CLI could not get a reply means it used the embedded
baseline. If you see “could not complete the exchange”, the command
stopped without listing anything. Check your network and proxy settings
or use `--offline` to list the baseline.

| What happens | Result |
| --- | --- |
| The download passes all checks. | The command shows the verified download from the catalogue server. |
| The server or proxy is unreachable, or the request times out before a reply. | The command shows the embedded baseline. |
| The whole TCP connection closes or resets before a reply, for example during the TLS handshake. | The command shows the embedded baseline. |
| The server or proxy sends a protocol error, such as an HTTP/2 reset for one request on a shared connection, or replies in plain HTTP to an HTTPS request. | The command fails with exit code 1. |
| The certificate is invalid, or the catalogue server or proxy returns a redirect or an HTTP error (including 5xx). | The command fails with exit code 1. |
| The server sends a malformed response, the body is incomplete, the one-minute deadline passes while reading it, or verification fails. | The command fails with exit code 1. |

A certificate error means the CLI reached a server or proxy but could
not verify its identity. On a network that requires a sign-in, complete
that step and retry. To use the verified embedded baseline without
connecting, add `--offline`.

If a download attempt falls back to the baseline, the command also warns
on standard error that the list may be out of date. The result on standard
output still has the same format. Explicit `--offline` use and builds
without a catalogue server skip the request and produce no warning.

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

## Catalogue document

The document is a UTF-8 JSON object. The CLI rejects duplicate keys,
unknown keys in the document or a definition object, and duplicate
combinations of component kind and name.

| Field | Type and meaning |
| --- | --- |
| `schema` | Integer `1`, the catalogue document format. |
| `version` | Positive integer that identifies this catalogue revision. Increment it for each new revision. |
| `definitions` | Array of objects, one for each definition. |

Each definition object holds `yaml`, the original text in the
[definition schema](definitions.md). If a step uses `lockfile` or `from`,
include a `files` object with exactly those relative paths as keys. Match
the spelling and case of each path. Each value is the file's standard
base64 encoding, including an empty string for a zero-byte file.

One signature covers the entire document, including the YAML and every
file it names. The 16 MiB limit applies to the complete signed response
after decompression. File bytes are base64-encoded twice, first inside
the document and then as part of the encoded document in the response.
That leaves less than 9 MiB for the original files after accounting for
the YAML, JSON and signature bundle.

## Sign a catalogue and build the CLI

[ADR 0021](adr/0021-signed-catalogue-published-separately-with-gated-bumps.md)
explains how the catalogue is published separately from the CLI.
[ADR 0024](adr/0024-verify-the-whole-catalogue-with-one-pinned-key.md)
explains the signature coverage, trust root and limits of offline use.
[Catalogue publication](https://github.com/grauzone-labs/prompt-jail/issues/45)
and [release automation](https://github.com/grauzone-labs/prompt-jail/issues/57)
are planned. The following manual example uses Bash on Linux, Go,
Cosign 3.1.6, OpenSSL and jq.
Run it from the repository root with `catalogue_dir` set to the absolute
path of a private working directory outside the repository. Put the
catalogue document in `document.json` there and supply an ECDSA P-256
Cosign key pair as `cosign.key` and `cosign.pub`. Reserve this key pair for
signing catalogues only. For a local trial, generate
a disposable pair with `cosign generate-key-pair` in that directory.

Cosign's default signing configuration can contact public services,
including the Rekor transparency log. This example creates a local
configuration with no services. The CLI checks the keyed Sigstore v0.3
blob signature against the pinned public key using SHA-256. It ignores
key hints, timestamps and transparency log entries.

```sh
(
  set -e
  cd "${catalogue_dir:?Set catalogue_dir to the working directory}"
  cosign signing-config create --out signing-config.json
  cosign sign-blob --key cosign.key --signing-config signing-config.json \
    --bundle bundle.json document.json
  jq -n --rawfile doc document.json --slurpfile bundle bundle.json \
    '{catalogue: ($doc | @base64), bundle: $bundle[0]}' > catalogue.json
)
```

The `catalogue` field in `catalogue.json` holds the exact signed bytes
in base64 and `bundle` holds the signature bundle. Keep the signing key
private.

Set `catalogue_url` to the direct HTTPS URL where you will serve
`catalogue.json`. A release needs the URL, the public key and a
signed baseline. The example uses one Go build overlay to
supply all three. It takes the key from the local key pair independently
of the catalogue server. Both the embedded baseline and every download
must verify with that key. A mismatch with the baseline makes both list
commands fail, even with `--offline`.

The overlay replaces two build inputs. The first, `server.json`, contains
the URL and the base64-encoded DER public key. The second, `baseline.json`,
is a copy of the signed response. Before building, run the focused test
with the same overlay on the build machine. It requires a configured
catalogue server and checks the signed baseline offline. It reports the
size of the complete signed response and how many bytes remain before
the size limit. Run this check before publishing each revision, even
when the CLI itself is unchanged. The final command verifies the
configuration and version in the built CLI.

```sh
(
  set -eo pipefail
  : "${catalogue_dir:?Set catalogue_dir to the working directory}"
  : "${catalogue_url:?Set catalogue_url to the direct HTTPS URL}"
  catalogue_public_key=$(openssl pkey -pubin -in "$catalogue_dir/cosign.pub" \
    -outform DER | openssl base64 -A)
  jq -n --arg url "$catalogue_url" --arg key "$catalogue_public_key" \
    '{url: $url, public_key: $key}' > "$catalogue_dir/server.json"
  jq -n --arg dir "$catalogue_dir" \
    '{Replace: {
      "internal/catalogue/server.json": ($dir + "/server.json"),
      "internal/catalogue/baseline.json": ($dir + "/catalogue.json")
    }}' > "$catalogue_dir/overlay.json"
  PROMPT_JAIL_TEST_REQUIRE_CATALOGUE_SERVER=1 go test -v -count=1 \
    -overlay "$catalogue_dir/overlay.json" \
    -run '^TestEmbeddedCatalogueVerifiesOffline$' ./internal/catalogue
  go build -overlay "$catalogue_dir/overlay.json" -o bin/ ./cmd/prompt-jail
  bin/prompt-jail module list --offline --output json |
    jq -e --slurpfile doc "$catalogue_dir/document.json" \
      '.server_configured and .source == "embedded" and .catalogue_version == $doc[0].version'
)
```

Once the offline checks pass, serve only `catalogue.json` at that URL
with HTTP 200. Before distributing the CLI, run this check from the
repository root. It fails if the built CLI cannot download and verify
the published revision, including when a mistyped host causes fallback.

```sh
(
  set -eo pipefail
  bin/prompt-jail module list --output json |
    jq -e --slurpfile doc "$catalogue_dir/document.json" \
      '.source == "remote" and .fallback == false and .catalogue_version == $doc[0].version'
)
```

For a local trial, stop the test server and run
`bin/prompt-jail module list --output json` again. Expect a warning on
standard error and `"source":"embedded"` with `"fallback":true` in JSON.
With `--offline`, the same source appears without a warning and
`fallback` is `false`.

The overlay leaves the regular source build unchanged. Its `server.json`
contains `null`, so it never contacts a catalogue server. To replace the
source baseline, sign the new document with a fresh, disposable key pair.
Discard the private key after signing this source baseline. Update both
`internal/catalogue/baseline.json` and `sourcePublicKey` in
`internal/catalogue/client.go` together. Use the same signed response
and base64-encoded DER public key formats as in the example above.
