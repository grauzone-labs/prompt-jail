---
status: accepted
---

# Each sandbox gets its own WSL Containers session

On WSL Containers the engine is not rootless; the isolation argument is the virtual machine. A session is one virtual machine running one engine, and the `wslc` command uses a shared default session. If every sandbox lived there, a container break-out would land as root beside every other sandbox and every gateway, including the tokens they hold in memory. prompt-jail therefore runs each sandbox's agent container and gateway in their own session.

## Considered options

- **One shared session.** Rejected: "one sandbox cannot reach another" would rest on a non-rootless engine.
- **Two sessions per sandbox.** Rejected: it needs networking between virtual machines and doubles the memory cost.

## Consequences

- Inside one sandbox, the agent container and its gateway still share a virtual machine: a break-out reaches that sandbox's own gateway and token, nothing beyond it.
- Each running sandbox, and each build container, carries the memory and start-up time of a virtual machine.
- Whether the `wslc` command can create and select a session is unverified. If it cannot, the choice is between a shared session with a reworded isolation claim and bringing the phase 3 API work forward.
