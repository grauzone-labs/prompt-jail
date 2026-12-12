---
status: proposed
---

# Verify the whole catalogue with one pinned key

[ADR 0021](0021-signed-catalogue-published-separately-with-gated-bumps.md) calls for a signed catalogue that also works offline. Changing a lockfile or a file named by a definition can change an install even when the YAML stays the same. Sign one catalogue document containing the YAML and every named file, and verify both downloads and the embedded baseline against the same ECDSA P-256 public key included in the CLI.

Require `"purpose": "prompt-jail/catalogue"` inside the signed document. This prevents a document signed for another use from passing just because it has the same schema, version and definitions fields. Use a dedicated signing key because the purpose field cannot restrict who can sign new documents.

ADR 0021 says the binary embeds only the trust root and the baseline. This proposal also embeds the catalogue server URL in configured builds. The URL tells the CLI where to fetch the catalogue. It grants no authority to sign it.

ADR 0021 calls the embedded baseline a “baseline snapshot”. The [glossary](../../CONTEXT.md) reserves “snapshot” for saved sandbox state, so this proposal uses “embedded baseline” for the same signed catalogue copy.

[ADR 0019](0019-definitions-are-declarative-yaml-with-typed-steps.md) makes the definition the unit of trust. The catalogue signature covers each definition together with its files. The CLI verifies the whole document before it offers any definition. A YAML file copied out of the catalogue carries no separate signature.

## Considered options

- **Sign each definition's YAML alone.** Rejected. A changed file beside it would still pass.
- **Sign a list of file digests and fetch the files separately.** Rejected. This reduces download size for listing, but requires additional requests and a way to keep all the verified files together for offline use.
- **Trust a public key supplied by the catalogue server.** Rejected. Anyone who could replace a download could also supply a matching key. The build pins the key independently so that control of the server alone cannot authorise changes.
- **Require a transparency log.** Rejected. A log could provide independent evidence of publication. A pinned key lets the CLI verify a Cosign signature in Sigstore bundle format v0.3 offline without a second trust root. The CLI ignores log entries, timestamps and key hints in the bundle.

## Consequences

- A configured build needs the catalogue server URL, a public key obtained independently of the server and a baseline signed with the matching private key. Changing the trusted key requires a new build. The [build procedure](../catalogue-build.md#sign-a-catalogue-and-build-the-cli) supplies all three inputs in one Go build overlay so they can be checked together without changing the source build.
- Each download includes all files. The complete response must fit in 16 MiB after decompression. The digest of a single entry covers its exact YAML and all its named files, so an install can bind to the bytes that were previewed.
- The list commands warn and use the verified embedded baseline when a connection fails or times out before a reply. An HTTP error confirms that the catalogue server or proxy replied. Treating even a 5xx reply as a failure keeps that error visible and lets the user decide whether to retry with `--offline`. Certificate errors and failed signature checks also stop the command. Automatic fallback is off by default for other callers.
- The embedded baseline sets a version floor. A download at that version must match its document exactly. The CLI keeps no history and revisions have no expiry. A server can replay an older signed revision at or above the floor, and anyone who blocks the connection can force the list commands back to the baseline. A verified revision can therefore predate an urgent security fix.
