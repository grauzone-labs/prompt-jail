# Catalogue errors and warnings

A [list command](catalogue.md) with a [warning](#connection-warnings) already shows the baseline. For [download errors](#download-errors) or [rejected catalogues](#rejected-catalogues) from the server, retry with `--offline`. If that fails, see [build errors](#build-errors).

Your **CLI provider** distributed your copy of `prompt-jail`. The **catalogue publisher** serves signed revisions. If you're unsure who publishes the signed catalogue, ask your CLI provider. For **network support**, contact whoever manages your network or proxy.

## Connection warnings

- `hostname lookup failed` — Check DNS and [proxy settings](#proxy-settings-and-time-limits). Ask your CLI provider to confirm the address.
- `could not connect` — Check your network and [proxy settings](#proxy-settings-and-time-limits) before retrying.
- `could not get a reply` — Retry on a stable connection.

## Download errors

| Error message excerpt | What to do |
| --- | --- |
| `could not complete the exchange with the catalogue server or proxy` | Ask network support to check the connection and proxy settings. If both work, contact the catalogue publisher. |
| `could not verify the TLS certificate for the catalogue connection` | Sign in if required. If the error persists, ask network support to check the certificate. |
| `catalogue server returned HTTP 301`, `HTTP 302`, `HTTP 303`, `HTTP 307` or `HTTP 308` | Ask the catalogue publisher for a direct download. |
| `catalogue server returned HTTP 401` or `catalogue server returned HTTP 403` | Ask the catalogue publisher to allow anonymous downloads. |
| `catalogue server returned HTTP 404` | Ask the catalogue publisher to check the URL. |
| `proxy returned HTTP 403` | Ask network support whether the proxy permits HTTPS to the catalogue server. |
| `proxy returned HTTP 407` | Check proxy credentials and retry. |
| `HTTP 500`, `HTTP 502`, `HTTP 503` or `HTTP 504` from the server or proxy | Retry later or use `--offline`. |
| `catalogue must use schema 1` | Ask the catalogue publisher to set `schema` to 1. |
| `unsupported catalogue schema` | Use `--offline`. Request a compatible CLI from your CLI provider or schema 1 from the catalogue publisher. |
| `could not read the complete catalogue response` | Retry on a stable connection. |

Report other HTTP codes from the server to the catalogue publisher and from the proxy to network support.

## Rejected catalogues

If the error includes `invalid embedded baseline`, see [build errors](#build-errors). Offline mode needs the same baseline.

For a rejected download, use `--offline` to list the verified baseline. Send the catalogue publisher the full error and `prompt-jail version` output. Names and numbers are examples.

- **Files** — `the file "requirements.txt" is missing`, `no step references the file "extra"` or `the catalogue contains a file that no step references`.
- **Definitions** — `catalogue definition 1 is invalid` or `catalogue defines module "example" more than once`.
- **Signature** — `catalogue signature rejected` or `catalogue signature is missing or uses an unsupported format`.
- **Download** — `signed catalogue is missing or malformed` or `signed catalogue exceeds the 16 MiB limit` (after decompression).
- **Version** — `downloaded catalogue version 1 is older than embedded version 2` or `downloaded catalogue differs from the embedded baseline at version 2`.
- **Required fields** — `catalogue purpose must be prompt-jail/catalogue` or `catalogue must contain a positive version and a definitions array`.
- **JSON** — `catalogue document` followed by `is not valid JSON`, `has invalid JSON at byte offset`, `has an invalid value at byte offset`, `has an unknown field at byte offset` or `has a duplicate field at byte offset`.

## Build errors

Request a corrected build from your CLI provider. If you built the CLI, check the following before [rebuilding](catalogue-build.md#check-the-signed-catalogue-offline).

| Message on standard error | What to check in the build |
| --- | --- |
| `invalid embedded catalogue server settings` | Check `server.json` syntax and fields. |
| `catalogue server URL must use HTTPS without user information or a fragment` | Check the host and remove credentials and fragments. |
| `catalogue public key is not base64-encoded` or `catalogue public key must be a DER-encoded ECDSA P-256 public key` | Encode the DER public key in standard base64. |
| `invalid embedded baseline` | Check the format and signing key. |

## Proxy settings and time limits

The CLI reads `HTTPS_PROXY` and `NO_PROXY` or their lowercase forms. On Windows it ignores system proxy settings. If your network requires a proxy, set `HTTPS_PROXY` in the shell that runs the CLI.

Connection, TLS and headers each have a five-second limit. The full request, including the proxy tunnel and response body, has one minute.
