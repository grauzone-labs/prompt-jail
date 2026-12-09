---
status: accepted
---

# A sandbox is closed by default, and installing a component opens its declared hosts

The concept stated the default network both as "no outbound network" and as "no network beyond the agent's model provider". We settle that a sandbox with nothing installed has no egress at all, and that installing an agent or tool adds the runtime hosts its definition declares to the allow-list, shows them at install time and in `inspect`, and removes them on uninstall. An agent without its provider endpoint cannot work, so a confirmation per install would be a prompt everyone accepts.

## Considered options

- **Ask before adding declared hosts.** Rejected: friction without a real choice.
- **Model providers always reachable.** Rejected: it opens hosts nobody asked for and breaks the rule that every opening is a named command.

## Consequences

- A definition can open network hosts, so the catalogue's signing and review carry that weight (see 0021).
- Team modules must show their declared hosts before they are added.
