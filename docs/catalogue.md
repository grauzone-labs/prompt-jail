# Catalogue

Run `prompt-jail agent list --available` or `prompt-jail module list` on your
workstation to see the definitions available for each kind of component.
You can do this before creating a sandbox. The commands show the catalogue
version and source, then the name, version and description of each match.

The regular source build uses a signed copy of the catalogue included in
the program, called the **embedded baseline**. The first baseline is empty.
For example, `pjail module list --output json` prints this in a source build.

```json
{"source":"embedded","catalogue_version":1,"modules":[]}
```

| JSON field | Meaning |
| --- | --- |
| `source` | `remote` for a verified download or `embedded` for the baseline. |
| `catalogue_version` | The catalogue revision, independent of the prompt-jail version. |
| `agents` or `modules` | A list sorted by name. Each entry has `name`, `version` and `description`. |

A build configured with a catalogue server verifies the baseline first and
makes a new HTTPS request each time you list components. If the server
or your proxy is unreachable, the command uses the baseline. If the
five-second request deadline passes before the response headers arrive,
the command uses the baseline, but if it passes while reading the body,
the command fails. A certificate error, an HTTP error from the server or
proxy, a redirect, an incomplete response body or a failed verification
also ends the command with exit code 1.

The client refuses revisions older than its baseline. A download with the
same version must contain the same document bytes, even if the signature
has changed. The client keeps no history
of previously fetched revisions. A server could therefore replay an older
signed revision at or above the baseline, including one that predates a
security fix. Each build trusts one key. Changing that key requires a new
build with a baseline signed by the new key.

## Catalogue document

The document is a UTF-8 JSON object. The client rejects duplicate keys,
unknown fields in the document or a definition object, and duplicate
combinations of component kind and name.

| Field | Type and meaning |
| --- | --- |
| `schema` | Integer `1`, the catalogue document format. |
| `version` | Positive integer revision. Increment it for each new catalogue. |
| `definitions` | Array of objects, one for each definition. |

Each definition object holds `yaml`, the original text in the
[definition schema](definitions.md). If a step uses `lockfile` or `from`,
include a `files` object with exactly those relative paths as keys. Match
the spelling and case of each path. Each value is the file's standard
base64 encoding, including an empty string for a zero-byte file.

The signature covers the entire document. The client preserves each
definition's exact YAML and all the files it names. The entry digest
covers both the YAML and the files. A separate digest identifies the
YAML alone.

## Sign a catalogue and build the CLI

[ADR 0021](adr/0021-signed-catalogue-published-separately-with-gated-bumps.md)
explains how the catalogue is published separately from the CLI.
Catalogue publication and release automation are planned. The following
manual example uses Bash on Linux, Go, Cosign 3.1.6, OpenSSL and jq.
Run it from the repository root with `catalogue_dir` set to the absolute
path of a private working directory outside the repository. Put the
catalogue document in `document.json` there and supply an ECDSA P-256
Cosign key pair as `cosign.key` and `cosign.pub`. Reserve this key pair for
signing catalogues only. For a local trial, generate
a disposable pair with `cosign generate-key-pair` in that directory.

Cosign's default signing configuration can contact public services,
including the Rekor transparency log. This example creates a local
configuration with no services. The client checks the keyed Sigstore v0.3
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

Serve only `catalogue.json` at a direct HTTPS URL with HTTP 200. Its
`catalogue` field holds the exact signed bytes in base64 and `bundle`
holds the signature bundle. The response limit is 16 MiB after
decompression. Keep the signing key private.

Set `catalogue_url` to that HTTPS URL. The build below uses a Go overlay
to embed the signed response as the baseline. It obtains the public key
from the local key pair independently of the server and stamps the URL
and base64-encoded DER public key into the CLI. The same key must verify
the baseline and every downloaded catalogue.

```sh
(
  set -eo pipefail
  : "${catalogue_dir:?Set catalogue_dir to the working directory}"
  : "${catalogue_url:?Set catalogue_url to the direct HTTPS URL}"
  catalogue_public_key=$(openssl pkey -pubin -in "$catalogue_dir/cosign.pub" \
    -outform DER | openssl base64 -A)
  jq -n --arg file "$catalogue_dir/catalogue.json" \
    '{Replace: {"internal/catalogue/baseline.json": $file}}' > "$catalogue_dir/overlay.json"
  pkg=github.com/grauzone-labs/prompt-jail/internal/catalogue
  go build -overlay "$catalogue_dir/overlay.json" -o bin/ \
    -ldflags "-X $pkg.releaseURL=$catalogue_url -X $pkg.releasePublicKey=$catalogue_public_key" \
    ./cmd/prompt-jail
)
```

Run `bin/prompt-jail module list --output json` and check that `source` is
`remote` with the server running and `embedded` with it unreachable.

The overlay leaves the regular source build unchanged. The private key
for the initial source baseline was discarded after signing. To replace
that baseline, sign the new document with a fresh key and update both
`internal/catalogue/baseline.json` and `sourcePublicKey` in
`internal/catalogue/catalogue.go` together. Use the same signed response
and base64-encoded DER public key formats as in the example above.
