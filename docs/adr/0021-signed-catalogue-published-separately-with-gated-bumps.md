---
status: accepted
---

# Definitions ship in a separately published signed catalogue with gated automatic updates

Agents release several times a week; the toolkit should not. Definitions therefore live in their own versioned, cosign-signed catalogue that the CLI fetches and verifies; the binary embeds only the trust root and a baseline snapshot for offline use. A pipeline detects an upstream release, waits a cooling-off period of a few days, regenerates the lockfile and runs an install test. A version-only change is then signed and published automatically; any change to a definition's steps, declared hosts or services needs a maintainer's approval.

## Considered options

- **Embed the catalogue in the binary.** Rejected: stale agents, or a toolkit release for every agent version.
- **Resolve versions from upstream at install time.** Rejected: nobody has looked at the installed version and there is no lockfile to verify against.
- **A maintainer approves every update.** Rejected: a small team falls behind or approves without reading.
- **Fully automatic.** Rejected: a compromised release reaches users as fast as upstream ships it.

## Consequences

- This is the largest standing maintenance duty in the design.
- The cooling-off period is the defence against compromised package releases; an urgent security fix may skip it with a maintainer's approval.
- "Verified" means reviewed definitions and locked dependency trees. Nobody audits the code of the agents and tools.
- A catalogue run by a team with its own signing key is out of phase 1; team modules come from a local folder.
