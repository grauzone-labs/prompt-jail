# Building a signed catalogue

[Try a download with Go](#try-a-download-with-go) without setting up a server or keys.
For list commands, see the [catalogue guide](catalogue.md).

## Catalogue document

Use UTF-8 JSON with `purpose` set to `prompt-jail/catalogue`, schema 1, a positive
integer version and a definitions array. The CLI rejects unknown fields,
duplicate keys and repeated pairs of kind and name. Keep serving schema 1 at
the configured URL while supporting this CLI. A different schema stops both
list commands during a download, even with a valid signature. One option
is to serve newer schemas at a separate URL.

```json
{
  "purpose": "prompt-jail/catalogue",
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

Use the exact [definition](definitions.md) as `yaml`. For each `lockfile` or `from`,
include the matching case-sensitive path in `files` with its standard base64 contents
(`""` for zero bytes). Here `requirements.txt` contains `ruff==0.6.9` plus a newline.
The signature covers all files. Extra or missing paths fail verification.

## Sign a catalogue and build the CLI

Use Bash on Linux with Go, jq, OpenSSL 3 and Cosign 3.1.6.

- Set `catalogue_dir` to the absolute path of a private directory outside the repository.
  Save the [catalogue document](#catalogue-document) there as `document.json`.
- Set `catalogue_url` to the direct HTTPS URL for `catalogue.json` (HTTP 200, no redirects).
- The CLI requires an ECDSA P-256 key. Use a key dedicated to this catalogue.
  Anyone who can sign arbitrary documents with that key can also sign a catalogue.

For a new catalogue, run `cosign generate-key-pair` in a separate empty private
directory outside the repository. Choose a password and keep `cosign.key` there.
For an existing catalogue, obtain the trusted public key independently of the server.
In either case, copy only `cosign.pub` to `catalogue_dir`.

### Sign a new revision

Skip signing if you already have the matching `catalogue.json`. Otherwise increase
the version above all published and shipped versions. Set `signing_dir` to the
absolute path of the directory containing `cosign.key`. Enter its password when asked.

This creates a keyed Cosign v0.3 blob bundle locally without contacting a
transparency log or timestamp authority. See [ADR 0024](adr/0024-verify-the-whole-catalogue-with-one-pinned-key.md).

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

`@base64` encodes the files a second time. The 16 MiB response limit after
decompression leaves less than 9 MiB for file contents.

### Check the signed catalogue offline

Before publishing or building, run this from the repository root. The Go overlay
replaces the embedded baseline and server settings for the signature and size checks.
The test flag `-require-catalogue-server` also rejects `null` in `server.json`.
**Stop on failure.** This check cannot detect a missed version increment.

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
  go test -v -count=1 \
    -overlay "$catalogue_dir/overlay.json" \
    -run '^TestEmbeddedCatalogueVerifiesOffline$' ./internal/catalogue -args -require-catalogue-server
)
```

After the offline check passes, continue below for your first configured build
or to change the URL, trusted key or embedded baseline. For a catalogue-only
update, use the existing configured CLI in `bin/` and skip the build step.
[Check the download](#check-the-download) after every publication.

### Build a new CLI

Choose one build command from the repository root. Stop if it fails.
See [Build](../README.md#build) for the `pjail` alias.

For a **local build**, use the verified overlay without a release tag.

```sh
go build -overlay "$catalogue_dir/overlay.json" -o bin/ ./cmd/...
```

For a **release build**, set `release_version` to the release tag (e.g. `v1.2.3`).

```sh
go build -overlay "$catalogue_dir/overlay.json" \
  -ldflags "-X github.com/grauzone-labs/prompt-jail/internal/version.release=${release_version:?Set the CLI release tag}" \
  -o bin/ ./cmd/...
```

After either build, verify the embedded version offline.

```sh
(
  set -eo pipefail
  bin/prompt-jail module list --offline --output json |
    jq -e --slurpfile doc "$catalogue_dir/document.json" \
      '.server_configured and .source == "embedded" and .catalogue_version == $doc[0].version'
)
```

### Check the download

Publish `catalogue.json` at the configured URL. Keep the private key and build
directory off the web server. Before distributing the CLI, verify the downloaded
version. This check also catches fallback caused by a mistyped hostname.

```sh
(
  set -eo pipefail
  bin/prompt-jail module list --output json |
    jq -e --slurpfile doc "$catalogue_dir/document.json" \
      '.source == "remote" and .fallback == false and .catalogue_version == $doc[0].version'
)
```

## Replace the source baseline

Configured builds use the overlay. To update the source build separately,
keep `server.json` set to `null` and copy `catalogue.json` to `internal/catalogue/baseline.json`.
Set `sourcePublicKey` in `internal/catalogue/client.go` to the independently trusted
public key (base64-encoded DER). Revisions signed with the same key reuse this setting.

Update the [README](../README.md#build) and [JSON example](catalogue.md#reading-json-output).
Adjust `TestCatalogueExplainsEmptySourceBuild` and `TestCatalogueListsEmbeddedBaseline`
in [the end-to-end tests](../test/e2e/catalogue_test.go). `TestCatalogueGuideMatchesJSONOutput`
checks the example against the CLI.

## Build errors

| Message on standard error | What to check in the build |
| --- | --- |
| `invalid embedded catalogue server settings` | Check the JSON in `server.json` for invalid syntax or unexpected fields. |
| `catalogue server URL must use HTTPS without user information or a fragment` | Supply a direct HTTPS URL with a host and no credentials or fragment. |
| `catalogue public key is not base64-encoded` or `catalogue public key must be a DER-encoded ECDSA P-256 public key` | Convert the public key to DER and encode it in standard base64. |
| `invalid embedded baseline` | Check the rest of the message for a format or signature error. Verify that the baseline was signed with the matching private key. |

## Try a download with Go

From the repository root, use Go and the [project dependencies](../README.md#build)
to test a temporary CLI with generated keys and a local HTTPS server.

```sh
go test -count=1 -v -run '^TestConfiguredCatalogueListsOnlyVerifiedDefinitions$' ./test/e2e
```

The log shows when the CLI uses the [example document](#catalogue-document).

| Test | Result |
| --- | --- |
| `verified_definitions` | Downloaded version 3 lists `test-agent`. |
| `explicit_offline` | Version 2 lists `offline-agent` and `offline-module` without a request. |
| `fallback` | After the server stops, version 2 appears with a warning and `"fallback":true`. |
