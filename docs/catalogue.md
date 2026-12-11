# Catalogue

`prompt-jail agent list --available` and `prompt-jail module list` read the
catalogue on the workstation. The commands show the version and source of the
catalogue and the name, version and description of each matching definition.
They can run before you create a sandbox.

| JSON field | Meaning |
| --- | --- |
| `catalogue_version` | The catalogue revision, independent of the prompt-jail version. |
| `source` | `remote` for the verified publisher response or `embedded` for the baseline included in the binary. |
| `agents` or `modules` | A list sorted by name. Each entry has `name`, `version` and `description`. An empty list is `[]`. |

A build with a publisher configured tries an HTTPS request. If the server is
unreachable or times out before a response, the command uses the embedded
baseline. A TLS certificate error, HTTP error, or response that fails
verification is a command failure. Source builds with no publisher configured
read the baseline directly. The initial baseline has no definitions.

## Publisher format

The catalogue document is a UTF-8 JSON object with three fields.

| Field | Type and meaning |
| --- | --- |
| `schema` | Integer `1`, the catalogue document format. |
| `version` | Positive integer revision. Increment it for each new catalogue. A client refuses revisions older than its baseline. |
| `definitions` | Array of objects. Each kind and name may appear once. |

Each definition object has `yaml`, the original YAML text in the
[definition schema](definitions.md), and `files`, an object keyed by each
relative `lockfile` or `from` path used by a step. Each value is the file's
standard base64 encoding, including an empty string for a zero-byte file.
Leave out `files` when no step references a companion file.

Sign the complete document with [Cosign `sign-blob`](https://github.com/sigstore/cosign/blob/main/doc/cosign_sign-blob.md)
using the publisher's ECDSA P-256 key. Publish one JSON object at the configured
HTTPS URL, with `catalogue` set to the standard base64 encoding of the exact
signed bytes and `bundle` set to the resulting keyed Sigstore v0.3 bundle as a
JSON object. Serving both pieces in one response lets the client verify a
consistent revision. Serve the object directly with HTTP 200. The client
refuses redirects and responses larger than 16 MiB after decompression.

A release build stamps the publisher URL and public key with Go linker flags.
`catalogue_public_key` below holds the base64 encoding of the DER
SubjectPublicKeyInfo of the Cosign public key. The release builder sets that
value and `catalogue_url` from the project's publisher configuration.

```sh
catalogue_package=github.com/grauzone-labs/prompt-jail/internal/catalogue
go build -o bin/ -ldflags "-X ${catalogue_package}.releaseURL=${catalogue_url} -X ${catalogue_package}.releasePublicKey=${catalogue_public_key}" ./cmd/...
```

The CLI verifies the SHA-256 blob signature against the public key built into
the binary before it parses any remote definitions. Only keyed blob bundles
are accepted. Key hints, timestamps and log entries do not select the trusted
key. The signature covers the YAML and all companion files together. The
client preserves the original YAML, its SHA-256 digest and the verified
companion files for consumers of the catalogue.
A build can verify a revision as old as its embedded baseline. The client
fetches on each list call and does not keep a record of prior remote revisions.
