# Catalogue

The catalogue is a signed collection of [definitions](definitions.md) that describe software for a sandbox. You can browse it without creating a sandbox or installing anything.

- `prompt-jail agent list --available` lists AI coding agents.
- `prompt-jail module list` lists modules, ready-made sets of software for a task.

Both commands show the catalogue version and source. Neither command lists tools. If you have a tool's local YAML file, [preview its definition](definitions.md#preview-a-definition).

## Where the catalogue comes from

The **embedded baseline** is the signed catalogue included in the CLI.

- A **source build** always reads the baseline. Its heading says `no catalogue server configured`. The repository ships an empty baseline, so both lists are empty.
- A **configured build** includes a server URL, a trusted public key and a signed baseline. By default, each list command downloads the full catalogue.

The optional `--offline` flag skips the download and reads the baseline. Use `prompt-jail module list --offline` or `prompt-jail agent list --available --offline`.

## Reading JSON output

Run `prompt-jail module list --offline --output json`. A source build prints the following result.

```json
{"source":"embedded","catalogue_version":1,"server_configured":false,"fallback":false,"modules":[]}
```

| JSON field | Meaning |
| --- | --- |
| `source` | `remote` for a verified download or `embedded` for the baseline. |
| `catalogue_version` | Revision number, independent of the CLI version. |
| `server_configured` | Whether this build has a catalogue server configured, even with `--offline`. |
| `fallback` | `true` only after automatic fallback to the baseline. |
| `agents` or `modules` | Entries sorted by `name`, with `version` and `description`. |

## Troubleshooting downloads

**Warning with a list (exit 0).** If no reply arrives, the CLI shows the possibly outdated baseline. For these warnings on standard error, check DNS, your connection and [proxy settings](#proxy-settings-and-time-limits) before retrying.

- `hostname lookup failed for the catalogue server or proxy`
- `could not connect to the catalogue server or proxy`
- `could not get a reply from the catalogue server or proxy`

**Error with no list (exit 1).** Retry with `--offline` to see the baseline. If that fails too, see [build errors](#build-errors).

Find the message after `catalogue download failed:` in the table. Retry later for HTTP 429 (too many requests) or 5xx from the server or proxy.

| Message | What to do |
| --- | --- |
| `could not verify the TLS certificate for the catalogue connection` | Sign in to your network if required. If the error persists, ask network support (whoever manages your network) to check the certificate. |
| `proxy returned HTTP` | For 407, check [proxy sign-in](#proxy-settings-and-time-limits). For 403, ask network support whether the proxy allows HTTPS to the server. |
| `catalogue server returned HTTP` | For redirects, 401, 403 or 404, ask the [publisher](#rejected-catalogues) to check the URL and allow direct, anonymous downloads. |
| `could not finish the request to the catalogue server or proxy` | Check with network support, then the [publisher](#rejected-catalogues). |
| `could not read the complete catalogue response` | Retry on a stable connection. |

### Rejected catalogues

For `invalid embedded baseline`, see [build errors](#build-errors).

The publisher supplies signed catalogues and can correct rejected downloads. If you don't know the publisher, use the support channel for the CLI you installed.

For a rejected download, use `--offline` and send the full error and `prompt-jail version` output to the publisher.

In `catalogue download failed: catalogue definition 2: the file "requirements.txt" is missing`, the second definition names a file the publisher left out. Numbers and names in these examples vary.

| Problem | Message excerpts |
| --- | --- |
| Extra file | `no step references the file "extra"` or `the catalogue contains a file that no step references` |
| Invalid or repeated definition | `catalogue definition 1 is invalid (2 problems reported)` or `catalogue defines module "example" more than once` |
| Signature | `catalogue signature rejected` or `catalogue signature is missing or uses an unsupported format` |
| Response | `signed catalogue is missing or malformed` or `signed catalogue exceeds the 16 MiB limit` |
| [Version check](#limits-of-verification) | `downloaded catalogue version 1 is older than embedded version 2` or `downloaded catalogue differs from the embedded baseline at version 2` |
| Signed JSON | `catalogue document is not valid JSON` or a `catalogue document` error with a `byte offset` |
| Required fields | `catalogue purpose must be prompt-jail/catalogue` or `catalogue must contain a positive version and a definitions array` |

For `catalogue must use schema 1`, ask the publisher to correct the schema. For `unsupported catalogue schema`, request a compatible CLI or ask the publisher to keep serving schema 1.

### Build errors

If you see `invalid embedded baseline` or an error about the catalogue server settings, URL or public key, request a corrected build through the support channel for the CLI you installed. Offline mode still checks the built-in settings and baseline.

### Proxy settings and time limits

The CLI reads the proxy URL from `HTTPS_PROXY`. For an HTTP proxy without sign-in, a typical value is `http://proxy.example:8080`. Use `NO_PROXY` for exceptions. Lowercase forms also work. Windows system proxy settings are ignored.

**HTTP 407** means the proxy requires sign-in. For HTTP and HTTPS proxies, the CLI supports only Basic authentication. Use a secure connection to the proxy for credentials, for example `https://user:password@proxy.example:8443`.

When building the URL, percent-encode special characters in the username and password. For example, use `%23` for `#`, `%2F` for `/`, `%40` for `@` and `%25` for `%`. An unescaped `#` or `/` can cause a hostname lookup warning even when DNS works.

Ask network support how to set `HTTPS_PROXY` securely or connect through a proxy that requires another sign-in method. If you use a secret manager, have it set the variable for the CLI process. To keep the password out of shell history, never type the URL with credentials on the command line. Leave it out of support requests too.

Connection, TLS and headers each have a five-second limit. The full request, including the proxy tunnel and response body, has one minute.

## Limits of verification

The CLI rejects downloads older than the embedded baseline. At the same version, the signed document must match the baseline document byte for byte. The CLI keeps no history. With baseline version 1, a server can send signed version 2 even after you saw version 3. Blocking the connection can force fallback to version 1. Either can hide a security fix.

Changing the trusted key requires a new CLI with a matching baseline.

---

## For maintainers

- To try a nonempty catalogue in a repository checkout, [run the local Go test](#try-a-download-with-go).
- To diagnose a configured build, [verify the baseline offline](#check-the-signed-catalogue-offline), then [check the download](#check-the-download).
- To publish a revision or configure a new CLI, [start with the signing instructions](#sign-a-catalogue-and-build-the-cli).
- To update the repository copy, [replace the source baseline](../README.md#replace-the-source-baseline).

### Try a download with Go

With [Go and project dependencies](../README.md#build), run this local HTTPS test from the repository root.

```bash
go test -count=1 -v -run '^TestConfiguredCatalogueListsOnlyVerifiedDefinitions$' ./test/e2e
```

| Test | Result |
| --- | --- |
| `verified_definitions` | Downloaded version 3 lists `test-agent`. |
| `explicit_offline` | Version 2 lists `offline-agent` and `offline-module` without a request. |
| `fallback` | After the server stops, version 2 appears with a warning and `"fallback":true`. |

### Sign a catalogue and build the CLI

Maintainers need Bash on Linux with Go, jq 1.7, OpenSSL 3 and Cosign 3.1.6. Run commands from the repository root and stop on failure.

Check that jq can compare large version numbers without rounding them. Run `jq -en '9007199254740993 > 9007199254740992'`. If it fails or prints `false`, use a build of jq that prints `true` before signing or checking versions.

#### Catalogue document

Use UTF-8 JSON with the purpose and schema shown below, a positive integer version and a definitions array. The CLI rejects unknown fields, duplicate keys and repeated kind/name pairs.

Give each schema its own URL, for example `/schema-1/catalogue.json`. This CLI rejects newer schemas. When a new CLI uses `/schema-2/catalogue.json`, keep serving schema 1 at its original URL for supported older CLIs. Changing the built-in URL requires a new build.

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

Set `catalogue_dir` to the absolute path of a private directory outside the repository. Save the catalogue document there as `document.json`.

Use a dedicated ECDSA P-256 key. The `purpose` field identifies the document as a catalogue, but anyone with access to the signing key can set that field. For a new key, run `cosign generate-key-pair` in a separate empty private directory outside the repository. Keep `cosign.key` there, password-protected. For existing keys, obtain `cosign.pub` independently of the server. Copy only `cosign.pub` to `catalogue_dir`.

#### Sign a new revision

Skip if you already have the signed `catalogue.json`. Set `signing_dir` to the absolute directory path for `cosign.key` and `previous_version` to the highest version published or shipped (0 initially). The new version must be higher.

Cosign writes the signature and digest to `bundle.json` (Sigstore bundle format v0.3) without a transparency log or timestamp authority. See [ADR 0024](adr/0024-verify-the-whole-catalogue-with-one-pinned-key.md).

```bash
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

Applying `@base64` to the whole document encodes file contents twice. The 16 MiB limit on the decompressed HTTP response leaves less than 9 MiB for raw files.

If you're updating the repository copy, [replace and verify the source baseline](../README.md#replace-the-source-baseline) now. That procedure needs no server URL or overlay.

#### Check the signed catalogue offline

For publication or a configured build, set `catalogue_url` to the direct HTTPS URL for `catalogue.json` (HTTP 200, no redirects).

Run this check on every revision before publishing. It verifies the signature and reports the signed size and bytes remaining under the 16 MiB limit. The Go overlay (`overlay.json`) substitutes your baseline and settings without editing repository files. `-require-catalogue-server` rejects `null` in `server.json`.

```bash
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

If the check fails, inspect `server.json` for a direct HTTPS URL without credentials or a fragment and a base64-encoded DER public key. For `invalid embedded baseline`, check the document and its signing key.

Build the CLI once and whenever the embedded URL, key or baseline changes. For routine publication, skip to [Check the download](#check-the-download).

#### Build a new CLI

Choose one build command. See [Build](../README.md#build) for the `pjail` alias.

**Local build**

```bash
go build -overlay "$catalogue_dir/overlay.json" -o bin/ ./cmd/...
```

For a **release build**, set `release_version` to the release tag (e.g. `v1.2.3`).

```bash
go build -overlay "$catalogue_dir/overlay.json" \
  -ldflags "-X github.com/grauzone-labs/prompt-jail/internal/version.release=${release_version:?Set the CLI release tag}" \
  -o bin/ ./cmd/...
```

A version stamp alone leaves the server unconfigured. After either build, require this check to pass before distribution.

```bash
(
  set -eo pipefail
  bin/prompt-jail module list --offline --output json |
    jq -e --slurpfile doc "$catalogue_dir/document.json" \
      '.server_configured and .source == "embedded" and .catalogue_version == $doc[0].version'
)
```

#### Check the download

Publish only `catalogue.json` at `catalogue_url`. Keep the private key and build directory off the server. Verify the downloaded version after every publication. Use your CLI's path for `bin/prompt-jail`. The check fails on fallback.

```bash
(
  set -eo pipefail
  bin/prompt-jail module list --output json |
    jq -e --slurpfile doc "$catalogue_dir/document.json" \
      '.source == "remote" and .fallback == false and .catalogue_version == $doc[0].version'
)
```
