# Building a signed catalogue

A configured CLI verifies its embedded baseline and each download with
the same public key. To try it without preparing your own keys or server,
[run the local example](#try-a-download-with-go). For everyday use, see
the [catalogue guide](catalogue.md).

## Catalogue document

Write the catalogue as UTF-8 JSON with schema 1, a positive integer version
and a definitions array. The CLI rejects unknown fields, duplicate keys
and repeated pairs of kind and name.

```json
{
  "schema": 1,
  "version": 2,
  "definitions": [
    {
      "yaml": "schema: 1\nkind: module\nname: offline-module\nversion: '1'\ndescription: Offline module\nsteps:\n  - pip:\n      package: ruff\n      version: '0.6.9'\n      lockfile: requirements.txt\n",
      "files": {"requirements.txt": "cnVmZj09MC42LjkK"}
    },
    {"yaml": "schema: 1\nkind: agent\nname: offline-agent\nversion: '1'\ndescription: Offline agent\n"}
  ]
}
```

Each entry contains the original [definition](definitions.md) as `yaml`.
For steps using `lockfile` or `from`, add a `files` object keyed by exactly
those relative paths, matching case. Encode each file in standard base64
(an empty string for a zero-byte file). Here, `requirements.txt` contains
`ruff==0.6.9` followed by a newline. The signature covers all named files.

## Sign a catalogue and build the CLI

These manual build steps use Bash on Linux, Go, OpenSSL 3 and jq. The signing
example uses Cosign 3.1.6.

Set `catalogue_dir` to the absolute path of a private directory outside the
repository. Save the [catalogue document](#catalogue-document) there as
`document.json`. Set `catalogue_url` to the direct HTTPS URL for `catalogue.json`.
The CLI requires HTTP 200 and refuses redirects.

### Choose the signing key

The CLI requires an ECDSA P-256 key. Use a key dedicated to catalogue revisions.
If the same key signed a valid catalogue document for another project,
the CLI could accept it even though it was signed for another purpose.
For an existing catalogue, copy its independently trusted `cosign.pub` to
`catalogue_dir`. Changing the key requires a new CLI build.

For a new catalogue, run `cosign generate-key-pair` once in an empty
private directory outside the repository and choose a password when prompted.
Keep `cosign.key` there. Copy only `cosign.pub` to `catalogue_dir`.

### Sign a new revision

Skip this step if you already have the matching signed `catalogue.json`
in `catalogue_dir`. For a new revision, increase the version above every
previously published or shipped version. The offline check cannot detect
a missed increment.

Set `signing_dir` to the absolute path of the separate private directory
with the matching `cosign.key`. Enter the key password when prompted.
This configuration signs locally. Cosign sends no signing record to a
transparency log and requests no timestamp from a timestamp authority.
The last command packages the exact document bytes with the keyed
Cosign v0.3 blob bundle described in
[ADR 0024](adr/0024-verify-the-whole-catalogue-with-one-pinned-key.md).

```sh
(
  set -e
  cd "${catalogue_dir:?}"
  cosign signing-config create --out signing-config.json
  cosign sign-blob --key "${signing_dir:?}/cosign.key" --signing-config signing-config.json \
    --bundle bundle.json document.json
  jq -n --rawfile doc document.json --slurpfile bundle bundle.json \
    '{catalogue: ($doc | @base64), bundle: $bundle[0]}' > catalogue.json
)
```

The `@base64` step encodes the whole document, including the already
encoded files. The 16 MiB limit on the response after decompression
therefore leaves less than 9 MiB for file contents.

### Check the signed catalogue offline

From the repository root, run this offline check before publishing each
catalogue revision and before building each CLI release.
The Go overlay substitutes the signed baseline and server settings for
the repository defaults. The test verifies the signature and size.
With `PROMPT_JAIL_TEST_REQUIRE_CATALOGUE_SERVER=1`, the test also fails
if `server.json` is `null`. **Stop on failure.**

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

After the offline check passes, choose the next step.

- **Catalogue update only.** Go directly to [Check the download](#check-the-download)
  with the existing configured CLI in `bin/`.
- **New CLI.** Build it below using the same `overlay.json` the check verified.

### Build a new CLI

For a release, set `release_version` to the CLI release tag (for example, `v1.2.3`).
For a local build, omit the `-ldflags` line to use the [default version](../README.md#build).
After building, follow the alias setup there once for `pjail`.

```sh
(
  set -eo pipefail
  go build -overlay "$catalogue_dir/overlay.json" \
    -ldflags "-X github.com/grauzone-labs/prompt-jail/internal/version.release=${release_version:?Set the CLI release tag}" \
    -o bin/ ./cmd/...
  bin/prompt-jail module list --offline --output json |
    jq -e --slurpfile doc "$catalogue_dir/document.json" \
      '.server_configured and .source == "embedded" and .catalogue_version == $doc[0].version'
)
```

### Check the download

Publish `catalogue.json` at the configured URL with HTTP 200. Keep the
private key and build directory off the web server.
After publication and before distributing the CLI, verify the expected
version came from the server. This check rejects fallback, including
when a mistyped host looks like an outage.

```sh
(
  set -eo pipefail
  bin/prompt-jail module list --output json |
    jq -e --slurpfile doc "$catalogue_dir/document.json" \
      '.source == "remote" and .fallback == false and .catalogue_version == $doc[0].version'
)
```

## Replace the source baseline

Configured builds replace the repository defaults through the overlay.
Publishing a revision does not require changing the source build.

To update the source build, leave `server.json` set to `null`. Copy the
signed `catalogue.json` to `internal/catalogue/baseline.json`. The first
time you switch from the empty baseline to a publisher's catalogue, set
`sourcePublicKey` in `internal/catalogue/client.go` to the publisher's
independently trusted public key (base64-encoded DER). Later revisions
signed with the same key need only a new `baseline.json`.

Update the [README build instructions](../README.md#build) and the
[catalogue guide’s JSON example](catalogue.md#reading-json-output).
In [the end-to-end tests](../test/e2e/catalogue_test.go), update
`TestCatalogueExplainsEmptySourceBuild` and `TestCatalogueListsEmbeddedBaseline`
to match the new contents. `TestCatalogueGuideMatchesJSONOutput` checks
the example against the CLI.

## Build errors

These checks run even with `--offline`. For errors that only occur
online, see [Troubleshooting downloads](catalogue.md#troubleshooting-downloads).

| Message on standard error | What to check in the build |
| --- | --- |
| `invalid embedded catalogue server settings` | Check the JSON in `server.json` for invalid syntax or unexpected fields. |
| `catalogue server URL must use HTTPS without user information or a fragment` | Supply a direct HTTPS URL with a host and no credentials or fragment. |
| `catalogue public key is not base64-encoded` or `catalogue public key must be a DER-encoded ECDSA P-256 public key` | Convert the public key to DER and encode it in standard base64. |
| `invalid embedded baseline` | Check the rest of the message for a format or signature error. Verify that the baseline was signed with the matching private key. |

## Try a download with Go

This local trial needs only Go and the [project dependencies](../README.md#build).
Run the end-to-end test from the repository root.

```sh
go test -count=1 -v -run '^TestConfiguredCatalogueListsOnlyVerifiedDefinitions$' ./test/e2e
```

The test builds a temporary CLI with the [example document](#catalogue-document)
and serves a newer revision over local HTTPS. It generates its own keys.
Look for these results in the test log.

| Test | Result |
| --- | --- |
| `verified_definitions` | Downloaded version 3 lists `test-agent`. |
| `explicit_offline` | Version 2 lists `offline-agent` and `offline-module` without a request. |
| `fallback` | After the server stops, version 2 appears with a warning and `"fallback":true`. |
