# Catalogue errors and warnings

When you [list agents or modules](catalogue.md), check whether a list appeared.

- **Warning with a list (exit 0).** You already have the embedded baseline.
  It may be out of date. See [connection warnings](#connection-warnings).
- **Error with no list (exit 1).** Retry with `--offline` to see the baseline.
  If that fails too, see [build errors](#build-errors). Sign in to your network
  if required before retrying online.

Your **CLI provider** distributed your copy of `prompt-jail`. The **catalogue publisher**
serves the signed revisions. If you don’t know who publishes the signed catalogue,
ask your CLI provider. For **network support**, contact whoever manages your
network or proxy.

## Connection warnings

- `hostname lookup failed` — Check DNS and [proxy settings](#proxy-settings-and-time-limits). Ask your CLI provider to confirm the address.
- `could not connect` — Check your network and [proxy settings](#proxy-settings-and-time-limits) before retrying.
- `could not get a reply` — Retry on a stable connection.

## Download errors

| Error message excerpt | What to do |
| --- | --- |
| `could not complete the exchange with the catalogue server or proxy` | Ask network support to check the connection and proxy settings. If both work, contact the catalogue publisher. |
| `could not verify the TLS certificate for the catalogue connection` | Ask network support to check the certificate if retrying fails. |
| `catalogue server returned HTTP 301`, `HTTP 302`, `HTTP 303`, `HTTP 307` or `HTTP 308` | Ask the catalogue publisher to serve the file without redirecting. |
| `catalogue server returned HTTP 401` or `catalogue server returned HTTP 403` | Ask the catalogue publisher to allow downloads without sign-in. |
| `catalogue server returned HTTP 404` | Ask the catalogue publisher to check the URL. |
| `proxy returned HTTP 403` | Ask network support whether the proxy allows HTTPS connections to the catalogue server. |
| `proxy returned HTTP 407` | Check your proxy sign-in details and retry. |
| `HTTP 500`, `HTTP 502`, `HTTP 503` or `HTTP 504` from the server or proxy | Retry later or use `--offline` to see the baseline now. |
| `unsupported catalogue schema` | Use `--offline`. Ask your CLI provider for a compatible version or the catalogue publisher for schema 1 at the configured URL. |
| `could not read the complete catalogue response` | Retry on a stable connection. |

Report other HTTP codes from the server to the catalogue publisher and from
the proxy to network support.

## Rejected catalogues

For rejected downloads, contact the catalogue publisher.
Include `prompt-jail version` output and the full error. Names and numbers in the excerpts are examples.

- **Files** — `the file "requirements.txt" is missing`,
  `no step references the file "extra"` or
  `the catalogue contains a file that no step references`.
- **Definitions** — `catalogue definition 1 is invalid` or
  `catalogue defines module "example" more than once`.
- **Signature** — `catalogue signature rejected` or
  `catalogue signature is missing or uses an unsupported format`.
- **Download** — `signed catalogue is missing or malformed` or
  `signed catalogue exceeds the 16 MiB limit` (after decompression).
- **Version** — `downloaded catalogue version 1 is older than embedded version 2` or
  `downloaded catalogue differs from the embedded baseline at version 2`.
- **Required fields** — `catalogue purpose must be prompt-jail/catalogue`,
  `catalogue must use schema 1` or
  `catalogue must contain a positive version and a definitions array`.
- **JSON** — `catalogue document` followed by `is not valid JSON`,
  `has invalid JSON at byte offset`, `has an invalid value at byte offset`,
  `has an unknown field at byte offset` or `has a duplicate field at byte offset`.

## Build errors

If `--offline` also fails, ask your CLI provider for a corrected build.
If you built it yourself,
[check the embedded settings, key and baseline](catalogue-build.md#build-errors).

## Proxy settings and time limits

The CLI uses `HTTPS_PROXY` and `NO_PROXY` or their lowercase forms.
Connecting, negotiating TLS and waiting for headers each have a five-second
limit. The entire request, including the proxy tunnel and response body,
has a one-minute deadline.
