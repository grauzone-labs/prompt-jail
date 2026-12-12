# prompt-jail

prompt-jail creates and manages isolated sandboxes in which AI coding agents run, on Linux, Windows and Proxmox, with files, network and secrets closed by default. This glossary fixes the words the project uses for the parts of that system.

A term belongs here when it names a concept used across packages or in user-facing text (help, README, docs, ADRs) with a meaning more specific than everyday English. A term used inside one package only is defined in that package's documentation.

## Language

### Sandbox anatomy

**Sandbox**:
The unit prompt-jail creates and manages: one agent container, its gateway, the internal network between them and the sandbox's volumes.
_Avoid_: Jail, container (for the whole), environment

**Agent container**:
The container inside a sandbox in which agents, tools and modules run. Its only network peer is the gateway.
_Avoid_: Sandbox container, workload container, main container

**Peer**:
A participant on one of a sandbox's networks. In a sandbox's status, the adapter lists which peers share a network with the agent container and which sandbox containers are on an outbound network. A peer can be the agent container, the gateway or a foreign participant such as another container or the workstation. The gateway must be the agent container's only peer.
_Avoid_: Neighbour

**Internal network**:
The network shared only by a sandbox's agent container and gateway. It has no route to other networks.
_Avoid_: Private network, local network

**Outbound network**:
A network with a route out, such as a route to the internet. The gateway connects to it and the agent container does not.
_Avoid_: External network

**Gateway**:
The prompt-jail-owned container that is the agent container's only network peer. It enforces the allow-list, runs the credential broker, owns all inbound access and writes the runtime audit events.
_Avoid_: Proxy, sidecar, companion, firewall

**Helper**:
The prompt-jail program that runs as the first process in the agent container. It supervises declared services and serves the management endpoint.
_Avoid_: Init, supervisor, agent, daemon

**Build container**:
A throwaway container in which a definition's steps run, behind its own gateway that allows only the hosts the definition declares.
_Avoid_: Builder, fetch container

**Workstation**:
The machine on which the user runs the CLI and keeps the vault and the state store. On the local backends it also runs the sandboxes; with Proxmox it does not.
_Avoid_: Host (ambiguous on Proxmox), client, local machine

### What runs in a sandbox

**Agent**:
An AI coding agent program installed in a sandbox, such as Claude Code or Codex CLI.
_Avoid_: Using "agent" for any part of prompt-jail itself

**Tool**:
A program installed in a sandbox that manages or analyses agent work, such as T3 Code or Token Tracker.
_Avoid_: Plugin, add-on

**Module**:
A ready-made set of software for one kind of work, such as `python` or `postgresql`, built into the sandbox's image.
_Avoid_: Workload image, feature, layer

**Component**:
Anything that can be installed into a sandbox: a module, an agent or a tool.
_Avoid_: Package, plugin, extension

**Service**:
A program that a definition declares to run inside the agent container for as long as the sandbox runs, such as a tool's web interface or a database server. The helper starts it, stops it and reports its state. A workstation service is something else: it runs outside the sandbox.
_Avoid_: Daemon, background job, unit

**Definition**:
The signed, declarative description of one component: typed install steps, services to supervise, and the hosts it needs while building and while running.
_Avoid_: Recipe, manifest, spec, definition file

**Typed step**:
An install step whose fields describe what it installs, such as a download with a checksum. The preview can show those fields.
_Avoid_: Instruction

**Free-form `run` step**:
An install step that runs commands as written. The preview highlights it because prompt-jail cannot determine what those commands change.
_Avoid_: Script step, shell step

**Catalogue**:
The versioned, signed set of definitions that the project publishes separately from the prompt-jail binary.
_Avoid_: Registry, index, repository, store

**Catalogue revision**:
One signed catalogue document. The catalogue version increases whenever the document changes, independently of the prompt-jail version.
_Avoid_: Catalogue release, build number

**Embedded baseline**:
The signed catalogue revision included in the prompt-jail binary for offline use. It sets the oldest revision that the CLI accepts from the catalogue server.
_Avoid_: Snapshot, cache

**Catalogue server**:
The HTTPS server that supplies the signed catalogue to the CLI. The CLI verifies the signature with a public key included in the binary.
_Avoid_: Registry server, catalogue host

**Source build**:
A CLI built with the repository's default catalogue settings. It has no catalogue server and uses only the embedded baseline.
_Avoid_: Offline build

**Configured build**:
A CLI built with a catalogue server URL, a trusted public key and an embedded baseline signed with the matching private key.
_Avoid_: Online build

**Declared hosts**:
The host names a definition says its component needs. The build container may reach only build-time hosts. These include the hosts reached by download steps and those listed explicitly for the build. Runtime hosts are added to the sandbox's allow-list when the component is installed.
_Avoid_: Default allow-list, required endpoints

### Configuration and state

**Definition file**:
`sandbox.yaml`: the file that describes a sandbox. `create` reads it and `export` writes it; it is not the record of an existing sandbox.
_Avoid_: Definition, config file, manifest

**State store**:
The per-sandbox record on the workstation of a sandbox's effective configuration. It is the source of truth for an existing sandbox.
_Avoid_: Sandbox configuration, config, database

**Backend**:
A technology that runs sandboxes: Podman, WSL Containers or Proxmox LXC.
_Avoid_: Runtime, platform, provider, engine

**Adapter**:
The part of prompt-jail that drives one backend behind the common backend interface.
_Avoid_: Driver, plugin

**Contract suite**:
The common tests in `backendtest` that check each adapter against the rules of the backend interface.
_Avoid_: Adapter tests

**Declaration**:
A backend's name, description and capabilities, available without contacting the backend.
_Avoid_: Definition, manifest

**Identifier**:
The value prompt-jail and a backend use to refer to a sandbox. It can differ from the name the user gives the sandbox.
_Avoid_: Sandbox name

**Prerequisite check**:
A named, read-only inspection of a requirement shared by all backends or specific to one backend. It reports OK, MISSING or OUTDATED, or ERROR if it cannot determine the status.
_Avoid_: Probe

**Repair**:
A change that `setup` can apply with approval to meet a missing or outdated prerequisite. The backend interface and the `repair_failed` error code use "repair". The CLI calls it an "automatic fix" to distinguish it from a manual fix the user carries out.
_Avoid_: Auto-fix

**Capability**:
Something a backend declares it can do, such as sharing a folder from the workstation. The core refuses an operation whose capability is missing.
_Avoid_: Feature flag, support level

**Readiness**:
Whether this workstation meets a backend's prerequisites. It is `unknown` if the backend has no checks of its own or any check reports ERROR. Otherwise it is `needs setup` if a shared or backend prerequisite is missing or outdated, and `ready` if all checks pass.
_Avoid_: Availability, usable, installed, support

**Supported environment**:
A setup in which an existing adapter is run and tested without an adapter of its own, such as the Linux build inside a WSL 2 distribution.
_Avoid_: Backend, platform

### Openings

**Opening**:
Any explicit grant that widens what a sandbox may reach: a shared folder, an allow-list entry, a TCP forward, a workstation service, a granted credential, a published port or an access path. Every opening is visible in `inspect` and can be closed.
_Avoid_: Permission, exception, hole

**Allow-list**:
The host names a sandbox may reach, enforced by its gateway. It consists of the declared hosts of installed components and entries the user added.
_Avoid_: Whitelist, firewall rules, egress policy

**Network mode**:
One of `allowlist`, `none` and `full`. All three are enforced by the gateway.
_Avoid_: Network policy, profile

**TCP forward**:
An explicit `host:port` entry that opens one dedicated gateway port. The gateway passes the byte stream to that host and port.
_Avoid_: Port forward (unqualified)

**Workstation service**:
A service on the workstation that a sandbox may reach because the user allowed it by name and one port; the gateway forwards that port only.
_Avoid_: Host service, host access, localhost access

**Shared folder**:
A folder on the workstation that the agent container may see; read-only unless marked writable. Available on the local backends only.
_Avoid_: Bind mount (in user-facing text), mount

**Project folder**:
The one shared folder opened with `--project`, with write access, at `/workspace`.
_Avoid_: Workspace (when it is a shared folder)

**Workspace**:
The copy of a repository that `--repo` clones onto a volume at `/workspace`. It belongs to the sandbox and works on every backend.
_Avoid_: Project folder (when it is a clone), checkout

**Volume**:
Storage that belongs to a sandbox and survives rebuilds of the agent container.
_Avoid_: Mount, disk, shared folder

**Snapshot**:
A saved copy of a sandbox's state store record and its own volumes. Shared folders are not part of it.
_Avoid_: Backup, checkpoint, image

### Credentials and access

**Vault**:
The encrypted store on the workstation in which prompt-jail keeps secrets.
_Avoid_: Keychain (that holds the vault's key), secret store

**Brokered secret**:
A secret the gateway uses on the agent's behalf and holds in memory only. It never enters the agent container.
_Avoid_: Injected secret, proxy secret

**Placed secret**:
A secret that a program inside the agent container must hold itself, mounted there in memory. An agent can read it.
_Avoid_: Injected secret, mounted secret

**Credential broker**:
The gateway function through which Git in the agent container reaches a connected provider: it checks host and organisation and adds the token.
_Avoid_: Git broker, Git proxy, token proxy

**Management channel**:
The path the CLI uses to run commands in a sandbox, copy files in and hand over secrets: the runtime's native exec on the local backends, and SSH through the gateway on Proxmox.
_Avoid_: Control channel, admin SSH, exec channel

**Management endpoint**:
The SSH server inside the helper at which the management channel ends on Proxmox. It accepts only the sandbox's management key.
_Avoid_: Management SSH, admin port, control endpoint

**Management key**:
The per-sandbox SSH key pair with which the CLI proves itself to the management endpoint. The private half stays in the vault; the helper holds the public half.
_Avoid_: Admin key, SSH key (unqualified)

**Workstation listener**:
The gateway's inbound HTTP port for requests from the workstation. The backend publishes it only on workstation loopback.
_Avoid_: Local listener, public listener, access listener

**Tailnet**:
A private Tailscale network. When enabled for a sandbox, the gateway joins it as a temporary device. The agent container never joins.
_Avoid_: Sandbox network, agent network

**Tailnet listener**:
The gateway's private TCP listener on the tailnet. It serves the same routes and user-facing SSH relay as the workstation listener.
_Avoid_: Public listener, exit node

**Tailscale access**:
The optional path from a device on the tailnet to the gateway's existing tool routes and user-facing SSH relay.
_Avoid_: Tailscale SSH, public access

**Tailscale auth key**:
The credential that enrolls the gateway in a tailnet as a temporary device (an ephemeral node in Tailscale terminology).
_Avoid_: Access token, management key

**Access token**:
The per-sandbox credential a user presents to the gateway for tool web interfaces and user-facing SSH. The Tailscale auth key has a different purpose. It enrolls the gateway in the tailnet.
_Avoid_: Auth key, management key

**User-facing SSH**:
The SSH access a user switches on with `ssh enable` to connect an editor or a terminal, relayed by the gateway. Off by default and separate from the management channel.
_Avoid_: SSH (unqualified), management SSH

**Network pool**:
The set of isolated networks an administrator creates once on a Proxmox server for prompt-jail to use, one per sandbox or build container.
_Avoid_: VNet pool, bridge pool

**Audit log**:
The record on the workstation of what happened to and in a sandbox: the CLI's own actions plus the runtime events the gateway wrote and the CLI collected.
_Avoid_: Log, history, trace
