# Building a signed catalogue

For list commands, JSON output and troubleshooting, see the [catalogue guide](catalogue.md).

To test a download and offline use with Go alone, run
`go test -count=1 -v -run '^TestConfiguredCatalogueListsOnlyVerifiedDefinitions$' ./test/e2e`
from the repository root. The test builds a configured CLI and runs a
local HTTPS server with temporary keys. It checks both list commands,
tampering and fallback without contacting a production server.

## Sign a catalogue and build the CLI

Run the example from the repository root with Bash on Linux, Go,
Cosign 3.1.6, OpenSSL 3 and jq. It uses the format in proposed
[ADR 0024](adr/0024-verify-the-whole-catalogue-with-one-pinned-key.md).
[Catalogue updates](https://github.com/grauzone-labs/prompt-jail/issues/45)
and [release builds](https://github.com/grauzone-labs/prompt-jail/issues/57)
are separate automation tasks.

To sign a catalogue yourself, choose one path.

- **Local trial** — Start at [Prepare a trial catalogue](#prepare-a-trial-catalogue)
  and run the seven shell blocks in order. Stop after the loopback test.
- **Existing catalogue** — Start at [Publication and release](#publication-and-release).
  Use your own inputs and the shared signing and build steps.

### Prepare a trial catalogue

Keep the first terminal open. When Cosign prompts you to sign each
document, use the password you chose for the disposable key.

```sh
catalogue_dir=$(mktemp -d)
signing_dir=$(mktemp -d)
catalogue_url=https://127.0.0.1:8443/catalogue.json
(
  set -e
  cd "${catalogue_dir:?}"
  cosign generate-key-pair --output-key-prefix "${signing_dir:?}/cosign"
  cp "$signing_dir/cosign.pub" .
  cat > document.json <<'EOF'
{"schema":1,"version":1,"definitions":[
  {"yaml":"schema: 1\nkind: module\nname: example\nversion: '1'\ndescription: Local example module\n"}
]}
EOF
)
printf 'catalogue_dir=%q\n' "$catalogue_dir"
```

### Sign the document

Use a dedicated key only to sign catalogue revisions. The signature
covers the document bytes and carries no label identifying their purpose.
Keep the private key separate from keys used to sign other artifacts.

This example disables Cosign's default public services, including Rekor.
The CLI checks the SHA-256 digest and ECDSA signature in the keyed Cosign v0.3 blob bundle
using the pinned public key. It ignores key hints, timestamps and log entries.

```sh
sign_catalogue_revision() (
  set -e
  cd "${1:?Supply the revision directory}"
  cosign signing-config create --out signing-config.json
  cosign sign-blob --key "${signing_dir:?}/cosign.key" --signing-config signing-config.json \
    --bundle bundle.json document.json
  jq -n --rawfile doc document.json --slurpfile bundle bundle.json \
    '{catalogue: ($doc | @base64), bundle: $bundle[0]}' > catalogue.json
)
sign_catalogue_revision "$catalogue_dir"
```

The `catalogue` field in `catalogue.json` holds the exact signed bytes
in base64 and `bundle` holds the signature bundle.

### Check the revision and build the CLI

#### Required offline check before publication or release

Run this check before publishing each revision and before each configured
build. One run covers both if the inputs stay unchanged. **Stop if it
fails.** The command uses `go test` to verify the signature and report
the remaining size allowance. A normal test run permits a source build.
Setting `PROMPT_JAIL_TEST_REQUIRE_CATALOGUE_SERVER=1` makes the check
fail if the server configuration is missing.

The Go overlay substitutes the signed response for `baseline.json` and
the URL and base64-encoded DER public key for `server.json`. Obtain
the key independently of the server. A mismatched key prevents even
offline use.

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
)
```

#### Build and check the CLI

This example builds the programs with the overlay and checks the CLI's
server settings and embedded version. It skips the one-time
[`pjail` alias setup](../README.md#build). For a release, keep the overlay
and add the [version stamp](../internal/version/version.go) to `go build`.

```sh
(
  set -eo pipefail
  go build -overlay "$catalogue_dir/overlay.json" -o bin/ ./cmd/...
  bin/prompt-jail module list --offline --output json |
    jq -e --slurpfile doc "$catalogue_dir/document.json" \
      '.server_configured and .source == "embedded" and .catalogue_version == $doc[0].version'
)
```

### Try a download on loopback

The CLI you built with the loopback URL contains version 1 and the
`example` module. In the same terminal, create and sign version 2
with an extra module. Leave the CLI and its embedded baseline unchanged.

```sh
(
  set -e
  cd "${catalogue_dir:?}"
  mkdir next
  jq '.version = 2 | .definitions += [
    {"yaml":"schema: 1\nkind: module\nname: extra\nversion: \"1\"\ndescription: New in version 2\n"}
  ]' document.json > next/document.json
  sign_catalogue_revision "$catalogue_dir/next"
)
```

In a second terminal on the same machine, paste the `catalogue_dir=...`
assignment printed during setup. Serve just the signed response for
one request on port 8443. Keep both private keys outside the served directory.

```sh
(
  set -e
  umask 077
  cd "${catalogue_dir:?Set catalogue_dir to the working directory}"
  openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 \
    -noenc -days 1 -subj /CN=localhost -addext "subjectAltName=IP:127.0.0.1" \
    -keyout trial.key -out trial.crt
  site=$(mktemp -d "$catalogue_dir/site.XXXXXXXX")
  trap 'rm -f -- "$site/catalogue.json"; rmdir -- "$site"' EXIT
  cp next/catalogue.json "$site/"
  cd "$site"
  openssl s_server -accept 127.0.0.1:8443 -naccept 1 -WWW \
    -cert "$catalogue_dir/trial.crt" -key "$catalogue_dir/trial.key"
)
```

Wait for `ACCEPT`. Back in the first terminal, trust the trial
certificate for one invocation.

```sh
SSL_CERT_FILE="$catalogue_dir/trial.crt" bin/prompt-jail module list --output json
```

The download shows version 2 with both `example` and `extra`,
`"source":"remote"` and `"fallback":false`. After the server exits,
repeat the command. You should see a warning on standard error and
version 1 with only `example`, `"source":"embedded"` and `"fallback":true`.
Add `--offline` to choose version 1 without a warning. In that case
`fallback` is `false`.

When you finish the local trial, remove both temporary directories
(`catalogue_dir` and `signing_dir`) and their disposable keys. Rebuild
without the overlay to restore the regular source build in `bin/`.

The local trial ends here. Its certificate and version 2 document are
specific to the loopback server.

## Publication and release

For an existing catalogue, set the following variables. See the
[catalogue document format](#catalogue-document) for the contents of
`document.json`.

- `catalogue_dir` is the absolute path to a private directory outside the
  repository with `document.json` and the trusted ECDSA P-256 public key
  in `cosign.pub`.
- `signing_dir` is the absolute path to a separate private directory holding
  the matching `cosign.key`. Only the signer needs access to it.
- `catalogue_url` is the direct HTTPS URL of `catalogue.json`.

Before publishing a changed document, ensure its `version` exceeds
every previously published or shipped version. The offline check
treats the candidate as its own baseline and cannot detect a missed
increment. [Version rules](catalogue.md#limits-of-verification) apply
to downloads.

1. [Sign the document](#sign-the-document) if you are publishing a new
   revision. To build from an existing revision, put its signed
   `catalogue.json` in `catalogue_dir`. You can omit `signing_dir`.
2. Run the [required offline check](#required-offline-check-before-publication-or-release).
3. For a CLI release, [build and check the CLI](#build-and-check-the-cli).
   For a catalogue-only update, keep the existing CLI.
4. [Verify the live download](#verify-the-live-download) below. Skip the
   loopback test, which uses a temporary certificate.

### Verify the live download

Serve only `catalogue.json` at the configured URL with HTTP 200.
Run this check after each publication and before distributing a new
CLI. For a catalogue-only update, use an existing configured CLI in
`bin/` and point `catalogue_dir` at the new revision. The check fails
if a mistyped host causes fallback, even if the offline check passed.

```sh
(
  set -eo pipefail
  bin/prompt-jail module list --output json |
    jq -e --slurpfile doc "$catalogue_dir/document.json" \
      '.source == "remote" and .fallback == false and .catalogue_version == $doc[0].version'
)
```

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

## Replace the source baseline

The source build has `null` in `server.json`. To change its baseline,
sign with a fresh disposable key, then discard the private key. Replace
`internal/catalogue/baseline.json` and `sourcePublicKey` in
`internal/catalogue/client.go` together using the formats above.

## Build errors

These checks run even with `--offline`. For errors that only occur
online, see [Troubleshooting downloads](catalogue.md#troubleshooting-downloads).

| Message on standard error | What to check in the build |
| --- | --- |
| `invalid embedded catalogue server settings` | Check the JSON in `server.json` for invalid syntax or unexpected fields. |
| `catalogue server URL must use HTTPS without user information or a fragment` | Supply a direct HTTPS URL with a host and no credentials or fragment. |
| `catalogue public key is not base64-encoded` or `catalogue public key must be a DER-encoded ECDSA P-256 public key` | Convert the public key to DER and encode it in standard base64. |
| `invalid embedded baseline` | Check the rest of the message for a format or signature error. Verify that the baseline was signed with the matching private key. |
