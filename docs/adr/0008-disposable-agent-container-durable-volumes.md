---
status: accepted
---

# The agent container is disposable; everything durable lives on volumes

Most runtimes fix mounts, ports and limits when a container is created, and commit and snapshot features differ per backend. We treat the agent container's own file system as rebuildable from the state store at any time. Everything that must survive lives on named volumes: the home directory, agent configuration and logins, tool state and SSH host keys. Runtime installs go into the running container and are replayed on rebuild; a `configure` change the runtime cannot apply live recreates the container after confirmation.

## Considered options

- **A long-lived container** whose writable file system is the truth, preserved by committing it to a new image. Rejected: it depends on features that differ per backend and may not exist rootless, and drift between record and container accumulates unnoticed.

## Consequences

- Anything installed by hand inside the container, or by an agent itself, is lost on rebuild unless it is on a volume; prompt-jail warns before a recreate.
- If a rebuild always reproduces the sandbox, the state store record is provably complete.
- A snapshot is the state store record plus the sandbox's own volumes, including a `--repo` workspace, and works on every backend. Shared folders are not part of it, so a snapshot does not undo an agent's changes in a shared project folder; Git is the safety net there.
