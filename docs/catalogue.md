# Catalogue

The catalogue is a signed list of [definitions](definitions.md) for sandbox software. Browse it without creating a sandbox or installing anything.

- `prompt-jail agent list --available` lists AI coding agents.
- `prompt-jail module list` lists modules, ready-made sets of software for a task.

Neither command lists tools. For a tool, [preview its local definition](definitions.md#preview-a-definition).

## Where the catalogue comes from

- A **source build** says `no catalogue server configured`. It reads the **embedded baseline**, the signed catalogue in the CLI. The repository ships an empty baseline, so both lists are empty.
- A **configured build** downloads the full catalogue by default and verifies it with a built-in public key.

The optional `--offline` flag skips the download and reads the baseline. Try `prompt-jail module list --offline` or `prompt-jail agent list --available --offline`.

## Reading JSON output

A source build prints this for `prompt-jail module list --offline --output json`.

```json
{"source":"embedded","catalogue_version":1,"catalogue_sha256":"b4dc420befa421f914e0ed85b39fd8d65678df018bdb5e2561633e52a7dcb1b2","server_configured":false,"fallback":false,"modules":[]}
```

| JSON field | Meaning |
| --- | --- |
| `source` | `remote` for a verified download or `embedded` for the baseline. |
| `catalogue_version` | Each revision gets a higher number, independent of the CLI version. Compare it with the value from `--offline` to see if a download is newer than the baseline. |
| `catalogue_sha256` | SHA-256 digest of the exact signed catalogue document in lowercase hexadecimal, as printed by `sha256sum`. It covers all definitions and their files, even when listing just one kind. It excludes the signature bundle. |
| `server_configured` | Whether this build has a catalogue server configured, even with `--offline`. |
| `fallback` | `true` only after automatic fallback to the baseline. |
| `agents` or `modules` | Entries sorted by `name`, with `version` and `description`. |

## Troubleshooting downloads

**Warning with a list (exit 0).** In JSON mode, `fallback` is `true` and standard error stays empty. In text mode, look for one of these messages after `prompt-jail: warning:` on standard error.

- `hostname lookup failed for the catalogue server or proxy`
- `could not connect to the catalogue server or proxy`
- `could not get a reply from the catalogue server or proxy`

The CLI shows the possibly outdated embedded baseline if a hostname lookup or connection attempt fails, or if the connection closes or times out before a reply. Check your connection and [proxy settings](#proxy-settings-and-time-limits), then retry.

**Error with no list (exit 1).** In JSON mode, read `error.message` and `error.details` on standard output. An invalid definition has code `definition_invalid`. Other catalogue failures have code `internal`. Retry with `--offline` to see the baseline. If that fails too, see [build errors](#build-errors).

Find the message after `catalogue download failed:` in the table. Retry later for HTTP 429 (too many requests) or 5xx from the server or proxy.

| Message | What to do |
| --- | --- |
| `could not verify the TLS certificate for the catalogue connection` | Sign in to your network if required. If the error persists, ask network support (whoever manages your network) to check the certificate. |
| `proxy credentials require an HTTPS proxy` | Use an [HTTPS proxy](#proxy-settings-and-time-limits) or remove the credentials if the proxy allows anonymous access. |
| `proxy returned HTTP` | For 407, check [proxy sign-in](#proxy-settings-and-time-limits). For 403, ask network support whether the proxy allows HTTPS to the server. |
| `catalogue server returned HTTP` | For redirects, 401, 403 or 404, ask the [publisher](#rejected-catalogues) to check the URL and allow direct, anonymous downloads. |
| `could not finish the request to the catalogue server or proxy` | Check your network and proxy settings. If the error persists, ask network support, then the [publisher](#rejected-catalogues). |
| `could not read the complete catalogue response` | The download stopped partway through or exceeded a [time limit](#proxy-settings-and-time-limits). Retry on a stable connection or use `--offline`. |

### Rejected catalogues

The publisher supplies signed catalogues. If a download is rejected, use `--offline` and send the full error and `prompt-jail version` output to the publisher. If you don't know the publisher, use the support channel for the CLI you installed.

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

If you see any of these messages, request a corrected build through the support channel for the CLI you installed. Offline mode still checks the built-in settings and baseline.

- `invalid embedded baseline`
- `invalid embedded catalogue server settings`
- `catalogue server URL is invalid`
- `catalogue server URL must use HTTPS without user information or a fragment`
- `catalogue public key is not base64-encoded`
- `catalogue public key must be a DER-encoded ECDSA P-256 public key`

### Proxy settings and time limits

The CLI uses the first nonempty value of `HTTPS_PROXY` and `https_proxy`. For an HTTP proxy without sign-in, a typical value is `http://proxy.example:8080`. The CLI connects directly if the catalogue server matches `NO_PROXY` (or `no_proxy` when `NO_PROXY` is empty). Windows system proxy settings are ignored.

Proxy credentials require `https://`. The CLI refuses credentials on `http://`, `socks5://` and `socks5h://` proxies before connecting. Omitting the scheme defaults to HTTP. If you need to sign in, ask network support for an HTTPS proxy address.

Even an empty username counts as credentials. For anonymous access, remove the entire sign-in part, including the `@`. For example, change `http://@proxy.example:8080` to `http://proxy.example:8080`.

**HTTP 407** means the proxy requires sign-in. The CLI supports Basic authentication over HTTPS, for example `https://user:password@proxy.example:8443`.

When building the URL, percent-encode special characters in the username and password. For example, use `%23` for `#`, `%2F` for `/`, `%40` for `@` and `%25` for `%`. An unescaped `#` or `/` can cause a hostname lookup warning even if the proxy is reachable.

Ask network support how to set `HTTPS_PROXY` securely or connect through a proxy that requires another sign-in method. If you use a secret manager, have it set the variable for the CLI process. To keep the password out of shell history, never type the URL with credentials on the command line. Leave it out of support requests too.

The CLI allows five seconds each to connect, negotiate TLS and wait for response headers. It waits up to one minute for a proxy tunnel or for more data during a download. The entire request has a three-minute limit, even if data keeps arriving.

## Limits of verification

The CLI rejects downloads older than the embedded baseline. At the same version, the signed document must match the baseline document byte for byte. The CLI keeps no history. With baseline version 1, a server can send signed version 2 even after you saw version 3. Blocking the connection can force fallback to version 1. Either can hide a security fix.

Changing the trusted key requires a new CLI with a matching baseline.

For signing and build instructions, see the [maintainer guide](catalogue-build.md).
