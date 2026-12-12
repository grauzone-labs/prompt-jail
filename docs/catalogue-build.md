# Building a signed catalogue

This guide is for maintainers who sign catalogues or build the CLI. To explore the catalogue, [list agents and modules](catalogue.md) or [try a local download](#try-a-download-with-go).

## Catalogue document

Use UTF-8 JSON with the purpose and schema shown below, a positive integer version and a definitions array. The CLI rejects unknown fields, duplicate keys and repeated kind/name pairs.

Keep serving schema 1 for `agent list --available` and `module list`. One option is a separate URL per schema. The URL is built into the CLI, so changing it requires a new CLI build.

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

One signature covers the document, including each [definition](definitions.md) and its `files`. Include exactly the `lockfile` and `from` paths, matching case. Use standard base64 for contents (`""` for zero bytes). The example encodes `ruff==0.6.9` plus a newline.

## Sign a catalogue and build the CLI

Use Bash on Linux with Go, jq 1.7 (decimal support), OpenSSL 3 and Cosign 3.1.6.

- `catalogue_dir` — Absolute path to a private directory outside the repository. Save the [document](#catalogue-document) there as `document.json`.
- `catalogue_url` — Direct HTTPS URL for `catalogue.json` (HTTP 200, no redirects).

The CLI requires an ECDSA P-256 key. Use a key dedicated to this catalogue. Anyone who can sign arbitrary documents with that key can also sign a catalogue.

For a new key, run `cosign generate-key-pair` in a separate empty private directory outside the repository. Keep `cosign.key` there, password-protected. For existing keys, obtain `cosign.pub` independently of the server. Copy only `cosign.pub` to `catalogue_dir`.

### Sign a new revision

Skip if you already have the signed `catalogue.json`. Set `signing_dir` to the absolute directory path for `cosign.key` and `previous_version` to the highest version published or shipped (0 initially). The new version must be higher.

Cosign writes the signature and digest to `bundle.json` (Sigstore bundle format v0.3) without a transparency log or timestamp authority. See [ADR 0024](adr/0024-verify-the-whole-catalogue-with-one-pinned-key.md).

```sh
(
  set -e
  cd "${catalogue_dir:?}"
  jq -e --argjson previous "${previous_version:?}" '
    (.version | type) == "number" and ($previous | type) == "number"
    and $previous >= 0 and .version > $previous
  ' document.json || exit 1
  cosign signing-config create --out signing-config.json
  cosign sign-blob --key "${signing_dir:?}/cosign.key" --signing-config signing-config.json \
    --bundle bundle.json document.json
  jq -n --rawfile doc document.json --slurpfile bundle bundle.json \
    '{catalogue: ($doc | @base64), bundle: $bundle[0]}' > catalogue.json
)
```

Applying `@base64` to the whole document encodes file contents twice. The 16 MiB limit after decompression leaves less than 9 MiB for raw files.

### Check the signed catalogue offline

From the repository root, check size and signature. Stop on failure. The Go overlay (`overlay.json`) substitutes your baseline and settings without editing repository files. `-require-catalogue-server` rejects `null` in `server.json`.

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

After the offline check passes, continue for a first configured build or a change to the embedded URL, key or baseline. To publish for an existing CLI, skip to [Check the download](#check-the-download).

### Build a new CLI

Choose one command at the repository root. Stop on failure. See [Build](../README.md#build) for the `pjail` alias.

**Local build**

```sh
go build -overlay "$catalogue_dir/overlay.json" -o bin/ ./cmd/...
```

For a **release build**, set `release_version` to the release tag (e.g. `v1.2.3`).

```sh
go build -overlay "$catalogue_dir/overlay.json" \
  -ldflags "-X github.com/grauzone-labs/prompt-jail/internal/version.release=${release_version:?Set the CLI release tag}" \
  -o bin/ ./cmd/...
```

A version stamp alone leaves the server unconfigured. After either build, require this check to pass before distribution.

```sh
(
  set -eo pipefail
  bin/prompt-jail module list --offline --output json |
    jq -e --slurpfile doc "$catalogue_dir/document.json" \
      '.server_configured and .source == "embedded" and .catalogue_version == $doc[0].version'
)
```

### Check the download

Publish only `catalogue.json` at `catalogue_url`. Keep the private key and build directory off the server. Verify the downloaded version after every publication. Use your CLI’s path for `bin/prompt-jail`. The check fails on fallback.

```sh
(
  set -eo pipefail
  bin/prompt-jail module list --output json |
    jq -e --slurpfile doc "$catalogue_dir/document.json" \
      '.source == "remote" and .fallback == false and .catalogue_version == $doc[0].version'
)
```

## Replace the source baseline

Keep `server.json` set to `null`. Copy `catalogue.json` to `internal/catalogue/baseline.json` and set `sourcePublicKey` in `internal/catalogue/client.go` to the independently trusted public key (base64-encoded DER). Reuse it for revisions signed with the same key.

Update the [README](../README.md#build), [JSON example](catalogue.md#reading-json-output) and [source build tests](../test/e2e/catalogue_test.go) (`TestCatalogueExplainsEmptySourceBuild`, `TestCatalogueListsEmbeddedBaseline`). `TestCatalogueGuideMatchesJSONOutput` checks the example.

## Build errors

| Message on standard error | What to check in the build |
| --- | --- |
| `invalid embedded catalogue server settings` | Check `server.json` syntax and fields. |
| `catalogue server URL must use HTTPS without user information or a fragment` | Check the host and remove credentials and fragments. |
| `catalogue public key is not base64-encoded` or `catalogue public key must be a DER-encoded ECDSA P-256 public key` | Encode the DER public key in standard base64. |
| `invalid embedded baseline` | Check the format and signing key. |

## Try a download with Go

With [Go and project dependencies](../README.md#build), run this local HTTPS test from the repository root.

```sh
go test -count=1 -v -run '^TestConfiguredCatalogueListsOnlyVerifiedDefinitions$' ./test/e2e
```

| Test | Result |
| --- | --- |
| `verified_definitions` | Downloaded version 3 lists `test-agent`. |
| `explicit_offline` | Version 2 lists `offline-agent` and `offline-module` without a request. |
| `fallback` | After the server stops, version 2 appears with a warning and `"fallback":true`. |
