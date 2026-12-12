# Building a signed catalogue

[List agents and modules](catalogue.md) or [try a download with Go](#try-a-download-with-go)
without setting up a server or keys.

## Catalogue document

Use UTF-8 JSON, the purpose and schema below, a positive integer version
and a definitions array. Unknown fields, duplicate keys and repeated
kind/name pairs fail. Keep schema 1 at the configured URL. `agent list --available` and
`module list` reject other schemas. One option is a separate URL for each schema.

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

The signature covers the [definition](definitions.md) in `yaml` and all of `files`.
Include exactly the paths named by `lockfile` and `from`, matching case. Encode
contents in standard base64 (`""` for zero bytes). Here `requirements.txt` contains
`ruff==0.6.9` plus a newline.

## Sign a catalogue and build the CLI

Use Bash on Linux with Go, jq 1.7 (decimal support), OpenSSL 3 and Cosign 3.1.6.

- Set `catalogue_dir` to the absolute path of a private directory outside the repository.
  Save the [catalogue document](#catalogue-document) there as `document.json`.
- Set `catalogue_url` to the direct HTTPS URL for `catalogue.json` (HTTP 200, no redirects).
- The CLI requires an ECDSA P-256 key. Use a key dedicated to this catalogue.
  Anyone who can sign arbitrary documents with that key can also sign a catalogue.

For new keys, run `cosign generate-key-pair` in a separate empty private directory
outside the repository. Password-protect `cosign.key` and keep it there. For existing
keys, obtain `cosign.pub` independently of the server. Copy only `cosign.pub` to `catalogue_dir`.

### Sign a new revision

Skip this step if you have the signed `catalogue.json`. Set `previous_version` to
the highest version published or shipped (0 for the first revision). Signing requires a higher version.
Set `signing_dir` to the absolute path of the directory containing `cosign.key`.

Cosign saves the signature and digest in `bundle.json` (Sigstore bundle format v0.3).
This setup skips the transparency log and timestamp authority.
See [ADR 0024](adr/0024-verify-the-whole-catalogue-with-one-pinned-key.md).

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

Applying `@base64` to the whole document encodes file contents twice.
The 16 MiB limit after decompression leaves less than 9 MiB for raw files.

### Check the signed catalogue offline

From the repository root, verify size and signature before building or publishing.
The Go overlay (`overlay.json`) substitutes your baseline and settings without editing
repository files. `-require-catalogue-server` rejects `null` in `server.json`. Stop on failure.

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
or to change the embedded URL, key or baseline. To publish a new revision for
an existing CLI, skip to [Check the download](#check-the-download). Use your CLI’s
path for `bin/prompt-jail` and check after every publication.

### Build a new CLI

From the repository root, choose one command. Stop on failure.
See [Build](../README.md#build) for the `pjail` alias.

A **local build** needs no release tag.

```sh
go build -overlay "$catalogue_dir/overlay.json" -o bin/ ./cmd/...
```

For a **release build**, set `release_version` to the release tag (e.g. `v1.2.3`).

```sh
go build -overlay "$catalogue_dir/overlay.json" \
  -ldflags "-X github.com/grauzone-labs/prompt-jail/internal/version.release=${release_version:?Set the CLI release tag}" \
  -o bin/ ./cmd/...
```

Check the server settings and baseline version after either build.
A version stamp alone leaves the server unconfigured. Do not distribute the CLI if this check fails.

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
directory off the web server. Before distribution, verify the downloaded
version. This catches fallback if you mistyped the hostname.

```sh
(
  set -eo pipefail
  bin/prompt-jail module list --output json |
    jq -e --slurpfile doc "$catalogue_dir/document.json" \
      '.source == "remote" and .fallback == false and .catalogue_version == $doc[0].version'
)
```

## Replace the source baseline

Keep `server.json` set to `null`. Copy `catalogue.json` to `internal/catalogue/baseline.json`
and set `sourcePublicKey` in `internal/catalogue/client.go` to the independently trusted
public key (base64-encoded DER). Reuse it for revisions signed with the same key.

Update the [README](../README.md#build), [JSON example](catalogue.md#reading-json-output)
and [source build tests](../test/e2e/catalogue_test.go) (`TestCatalogueExplainsEmptySourceBuild`,
`TestCatalogueListsEmbeddedBaseline`). `TestCatalogueGuideMatchesJSONOutput` checks the example.

## Build errors

| Message on standard error | What to check in the build |
| --- | --- |
| `invalid embedded catalogue server settings` | Check `server.json` for invalid syntax or unexpected fields. |
| `catalogue server URL must use HTTPS without user information or a fragment` | Use a direct HTTPS URL with a host and no credentials or fragment. |
| `catalogue public key is not base64-encoded` or `catalogue public key must be a DER-encoded ECDSA P-256 public key` | Convert the public key to DER and encode it in standard base64. |
| `invalid embedded baseline` | Check the format and confirm you signed the baseline with the matching private key. |

## Try a download with Go

From the repository root, test a temporary CLI against a local HTTPS server
with [Go and the project dependencies](../README.md#build).

```sh
go test -count=1 -v -run '^TestConfiguredCatalogueListsOnlyVerifiedDefinitions$' ./test/e2e
```

| Test | Result |
| --- | --- |
| `verified_definitions` | Downloaded version 3 lists `test-agent`. |
| `explicit_offline` | Version 2 lists `offline-agent` and `offline-module` without a request. |
| `fallback` | After the server stops, version 2 appears with a warning and `"fallback":true`. |
