# Goal Statement: prompt-jail

prompt-jail lets developers run AI coding agents without handing them the keys to their machine. One command creates an isolated, reproducible sandbox on Linux, Windows or Proxmox – with files, network and secrets locked down by default.

## The problem

AI coding agents work with the full rights of the developer who starts them. They run commands, install packages and change files on their own – and while doing so they read untrusted content such as web pages, issues and third-party code.

| Risk | What can happen |
| --- | --- |
| A faulty agent | Deletes or overwrites files far outside the project it was asked to work on. |
| A manipulated agent | Follows instructions hidden in content it reads (prompt injection), finds SSH keys, tokens and passwords on the machine and sends them out. |
| An unvetted package | An agent installs a compromised dependency, which then runs with the developer's rights. |

Containers limit these risks, but setting them up safely takes container know-how and differs on every platform: Podman on Linux, Podman inside WSL 2 on Windows, WSL Containers (`wslc`, generally available since September 2026) and LXC on Proxmox. Many developers therefore run agents directly on their machine.

## The solution

prompt-jail puts every agent into a sandbox: an isolated agent container that sees only the project folder, the network addresses and the credentials it was explicitly given. All its network traffic passes through a small gateway that prompt-jail runs beside it. The developer needs no container knowledge – prompt-jail drives Podman, WSL Containers or Proxmox behind one set of commands.

![An agent sees only what its sandbox was given: on your machine, the prompt-jail CLI creates and controls the sandbox, shared folders reach only the agent container, and the vault hands Git tokens to the gateway and other secrets to the agent container, in memory only. Inside the sandbox, the agent container holds agents, tools and workload modules and sends all traffic to the gateway, which reaches the optional LLM proxy and the allow-listed internet addresses.](prompt-jail-architecture.svg)

The CLI and the vault stay on your machine, the workstation. Agents, tools and workload modules run in the agent container. The gateway beside it is the agent container's only network peer: it carries the allow-list, the credential broker, all inbound access and the audit log, outside the agent's reach. The optional LLM proxy can run on the same machine or on another host. The same picture applies on all three backends: Podman on Linux, WSL Containers on Windows and Proxmox LXC, where the sandbox runs on a separate server. Podman inside WSL 2 is a supported environment: the Linux build of prompt-jail runs inside the WSL distribution and uses the Linux Podman backend.

## Why prompt-jail

| Benefit | What it means |
| --- | --- |
| Secure by default | A new sandbox has no access to host files, no outbound network and no credentials until something is explicitly allowed. |
| No container know-how needed | A wizard or a single command creates a ready-to-use sandbox; `doctor` and `setup` take care of the prerequisites. |
| The same on every platform | Identical commands on Linux, Windows and Proxmox; a definition file that takes its project from a repository works on every backend; one Go codebase, one binary per platform. |
| Batteries included | Nine agents, modular workload images (Azure, .NET, Python, databases, web) and tools such as T3 Code, Paperclip and Token Tracker install with one command each. |
| Reproducible and shareable | One definition file describes a sandbox completely; a team shares it and everyone gets the same environment. |
| Credentials stay protected | Tokens live in an encrypted vault on the host; an optional LLM proxy keeps provider logins out of the sandboxes entirely. |

## Who it is for

The primary users are developers and technically skilled power users who run LLM agents locally. Secondary users are teams that want to enforce a shared sandbox standard.

| Use case | Description |
| --- | --- |
| Run a coding agent safely | An agent works on a project folder inside the sandbox, without access to the rest of the host. |
| Throwaway experiments | Create a sandbox, let the agent try something, discard it completely afterwards. |
| Team standard | A shared definition file gives every team member the same agent environment on Linux or Windows. |
| Controlled network access | The agent may reach only allowed endpoints (e.g. LLM API, package registry). |
| Snapshot and reset | Save a known-good state of the sandbox's own storage and roll back after a failed agent run. |

## Quick start

A first sandbox takes three steps and no Podman knowledge.

```bash
# 1. Check the machine and install what is missing (asks before it changes anything)
prompt-jail doctor
prompt-jail setup

# 2. Create a sandbox step by step – the wizard asks one question at a time
prompt-jail wizard

# 3. Start an agent inside the sandbox
prompt-jail agent run myproject claude-code
```

The same sandbox as a single command, for those who prefer it:

```bash
prompt-jail create myproject --project ~/src/myproject --modules python --agents claude-code
```

It reads: create a sandbox named `myproject`, share the project folder with it, add the Python tools and install Claude Code. Everything not mentioned stays closed: no other folders, no credentials, and no network beyond the model provider addresses that installing Claude Code opens. A sandbox with nothing installed has no outbound network at all.

## Terms in plain words

| Term | Meaning |
| --- | --- |
| Sandbox | An isolated environment in which agents and tools run: an agent container plus its gateway. What happens inside cannot touch the rest of the machine. |
| Agent container | The container inside a sandbox where agents, tools and modules run. It has no way out to the network except through the gateway. |
| Gateway | A small container that prompt-jail runs beside the agent container. All traffic into and out of the sandbox passes through it, so the allow-list, the credential broker and the audit log sit outside the agent's reach. |
| Workstation | The machine on which you run prompt-jail and keep the vault. On Linux and Windows it also runs the sandboxes; with Proxmox the sandboxes run on a separate server. |
| Backend | The technology that runs the sandbox: Podman, WSL Containers or Proxmox LXC. prompt-jail picks one automatically. |
| Module | A ready-made set of tools for one kind of work, e.g. `python` or `postgresql`. |
| Component | Anything that can be installed into a sandbox: a module, an agent or a tool. Each is described by a signed definition from the catalogue. |
| Project folder (bind mount) | A folder on your machine that the sandbox may see. Changes are visible on both sides. Available on the two local backends; a sandbox on Proxmox takes its project from a repository. |
| Volume | Storage that belongs to the sandbox and survives rebuilds, e.g. for a database. It is not a folder on your machine. |
| Allow-list | The list of internet addresses a sandbox may reach. Everything else is blocked. |
| Vault | The encrypted store on your machine in which prompt-jail keeps tokens and keys. |
| Unprivileged (rootless) | The sandbox runs without administrator rights on your machine. |
| Localhost (loopback) | An address that only your own machine can reach, not the network. |
| Definition file | `sandbox.yaml`: a text file that describes a sandbox, so it can be created again or shared. It is read when a sandbox is created and written by `export`. |
| State store | The record prompt-jail keeps on the workstation of everything a sandbox was given. It is the source of truth for an existing sandbox. |

## Command overview

All commands follow one pattern: `prompt-jail <area> <action> <sandbox> [what]`. The short alias `pjail` works everywhere.

| Task | Commands | In plain words |
| --- | --- | --- |
| Prepare the machine | `doctor`, `setup` | Check what is missing; install it after showing a plan. |
| Create a sandbox | `wizard`, `create`, `validate` | Guided step by step, or in one command, or from a definition file. |
| Work in it | `shell`, `exec`, `agent run` | Open a terminal inside, run one command inside, start an agent. |
| Control it | `start`, `stop`, `list`, `delete`, `configure` | Switch it on and off, see all sandboxes, remove one, change its settings. |
| See what it may do | `inspect` | Lists every folder, address, credential and port the sandbox can access. |
| Save and restore | `snapshot`, `restore`, `export` | Keep a known-good state, go back to it, write the definition file. |
| Agents | `agent list / install / remove / update` | Add, remove and update agents, also while the sandbox runs. |
| Tools | `tool install / remove / update / configure / show / urls / forward` | Add tools, set them up, and open their web interfaces. |
| Workloads | `module list / add / update`, `image list / build` | Choose and maintain the tool sets a sandbox is built from. |
| Credentials | `secret add / list / grant / withdraw / rotate / revoke` | Store tokens encrypted and decide which sandbox may use which. |
| Git | `git identity / connect / disconnect / status` | Set the commit identity and connect Azure DevOps or GitHub. |
| Storage | `volume create / list / delete` | Manage storage that outlives a sandbox. |
| Access | `ssh enable / disable / status / config / code / forward` | Switch SSH on and off, connect an editor, forward a port. |
| Model proxy (optional) | `proxy add / configure / status` | Enter provider logins once for all sandboxes. |
| Backends | `backend list / add` | See what this machine can run; register a Proxmox server. |
| Updates | `update` | Check and update agents and tools across sandboxes. |

Rules that keep the commands easy to use:

- **Readable options:** options name what they do (`--project`, `--agents`, `--allow`); lists are comma-separated; no option requires Podman syntax or Podman knowledge.
- **Safe to try:** every command accepts `--dry-run` and shows what it would do; commands that delete something ask for confirmation.
- **Help with examples:** `prompt-jail <area> --help` shows examples, not only option lists; error messages say what went wrong and which command fixes it.
- **Every opening has an off switch:** what `enable`, `install`, `grant` or `forward` opens, `disable`, `remove`, `withdraw` or `--stop` closes again.

## Security by design

Security is the starting state of every sandbox, not an option: everything is closed until the user opens it, and every opening is explicit, visible and reversible.

![Five layers stand between an agent and your machine: file system, network, credentials, privileges and software supply.](prompt-jail-security-layers.svg)

All five layers are active in every new sandbox without any configuration; an agent has to get past each of them to reach the host.

| Principle | How prompt-jail applies it |
| --- | --- |
| Closed by default | A new sandbox has no host files, no outbound network, no credentials, no user-facing SSH and no remote access. Web interfaces are reachable on localhost only. |
| Least privilege | Unprivileged (rootless) containers, a non-root user inside, no extra kernel capabilities, no privilege escalation, and never access to the host's container engine. Docker Engine and Docker Desktop are excluded for this reason. WSL Containers, which use a Docker engine internally, isolate through the virtual machine instead: prompt-jail gives every sandbox its own session, and so its own virtual machine. |
| Secrets stay out of sandboxes | Credentials are stored encrypted on the workstation, with the key in the operating system's keychain. They never appear in images, definition files, snapshots, exports or logs. A Git token is handed to the gateway in memory when the sandbox starts and never enters the agent container. |
| Controlled network | Each sandbox has its own allow-list, enforced by its gateway: the agent container can reach nothing else. Agents and tools bring only the addresses they declare; Tailscale and SSH access run through the gateway and cannot be used to route around it. |
| Verified software | The base image and every module, agent and tool definition are signature-checked; packages are pinned, with checksums for their whole dependency tree. Nothing updates itself unnoticed. |
| Explicit and reversible | Every opening is a named command or a line in the definition file, has an off switch, and shows up in `prompt-jail inspect`. |
| Transparent | `--dry-run` shows what a command would do. An audit log records sandbox creation, every opening, credential use, SSH connections and refused addresses; the gateway writes the runtime events where the agent cannot reach them. |
| Limited damage | Resource limits, snapshots and throwaway sandboxes keep mistakes cheap; one sandbox cannot reach another. |

**What a sandbox protects against – and what remains**

A sandbox limits the damage an agent can do. It does not make an agent trustworthy.

| Threat | Protection | What remains |
| --- | --- | --- |
| Agent deletes or changes files | Only shared folders are visible, and they are read-only unless shared as the project folder; snapshots allow a reset of the sandbox's own storage. | The project folder is shared with write access and can still be damaged. A snapshot does not cover folders on your machine; Git is the safety net there. |
| Agent reads keys and tokens on the machine | The home directory, SSH keys and browser profiles of the host are not visible. | A credential granted to a sandbox can be used by the agent in it. Grant narrowly scoped, short-lived tokens. |
| Agent sends data out | Outbound traffic is blocked except for the allow-list. Names that are not allowed are never looked up, so DNS cannot carry data out. | Allowed addresses (model provider, Git host, package registry) remain possible channels. The gateway filters by host name and does not open encrypted traffic, so it cannot see what is sent to an allowed host. |
| Compromised package or tool | It runs unprivileged inside the sandbox; versions are pinned and verified. | It can affect the shared project folder and use granted credentials. |
| Break-out of the container | Unprivileged containers with hardened defaults; on Windows every sandbox runs in its own virtual machine, on Proxmox on a separate server. | Vulnerabilities in the kernel or the container engine; `doctor` warns about outdated versions. On Windows the agent container and its gateway share one virtual machine, so a break-out reaches that sandbox's own gateway, but no other sandbox. |
| Access to tools from the network | Web interfaces and SSH are published on localhost only and require a per-sandbox token, which the gateway checks outside the agent's reach; remote access only through the user's private Tailscale network. | A compromised device inside that Tailscale network. |
| Editor connection used against the host | User-facing SSH is off by default; forwarding from the sandbox back to the host is blocked. | VS Code Remote-SSH trusts the remote side: Microsoft's security note says a compromised remote could run code on the local machine (see SSH access). |

## The gateway

Every sandbox consists of two containers: the agent container and its gateway. The agent container sits on an internal network without a route to the outside, and the gateway is its only peer. Everything that must stay out of an agent's reach therefore lives in the gateway.

| Function | How the gateway does it |
| --- | --- |
| Outbound traffic | The gateway is the agent container's only DNS resolver. For an allowed name it answers with its own address and forwards the connection to the real host, which it reads from the TLS handshake (SNI) or the HTTP `Host` header. For every other name it answers "no such name" and looks nothing up. |
| Credential broker | Git inside the agent container is pointed at an endpoint on the gateway. The gateway checks the host and organisation, adds the token and opens the encrypted connection to the provider. |
| Inbound access | The gateway owns the sandbox's one published port and runs the token-gated reverse proxy for web interfaces, the relay for user-facing SSH, and Tailscale. The agent container publishes nothing. |
| Services on the workstation | A service such as an LLM proxy or Ollama is allowed by name and one port. The gateway presents it to the agent container under a fixed internal name and forwards that port only. |
| Audit log | The gateway writes runtime events (each brokered Git request, each SSH connection, each refused name) to a small volume that only the gateway mounts. The CLI collects them into the log on the workstation whenever it talks to the sandbox. |

Limits that follow from this design:

- **Host names, not content:** the gateway does not open encrypted traffic and installs no certificate in the sandbox. Allow-lists are per host name, not per path, and the audit log records host names for general traffic and full addresses only for brokered Git.
- **HTTPS and HTTP only:** only TLS connections that name their host and plain HTTP pass. Git works over HTTPS through the broker; Git over SSH does not. Any other protocol, such as an external database, needs an explicit `host:port` entry that the gateway maps to a dedicated port.
- **No background service on the workstation:** prompt-jail runs no daemon in phase 1. The gateway is the long-lived part of each sandbox, and the CLI talks to it only while a command runs.
- **Nothing kept in the gateway:** the gateway is one program from the prompt-jail repository, released together with the CLI. It keeps no state except the audit volume, so an update replaces it at the next `start`, which briefly drops the agent's connections.

Inside the agent container, a small prompt-jail helper runs as the first process on every backend. It starts and stops the services that modules and tools declare, reports their state to the CLI, and runs as root while agents do not, so an agent cannot change which services run.

## Scope of phase 1

Phase 1 supports three backends. Each is implemented as its own backend adapter behind a common interface. Proxmox is built last, but the interface is designed for it from the start, because it is the only backend whose sandboxes do not run on the workstation.

| Backend | Host OS | Runtime | Control path | Notes |
| --- | --- | --- | --- | --- |
| Linux + Podman | Linux (x86\_64, arm64) | Podman (rootless) | `podman` command and its native exec | Reference backend; built first. |
| Windows + WSL Containers | Windows 11 | WSL Containers (`wslc`), generally available since WSL 3.0.1 (Sep 2026) | `wslc` command and its native exec; native WSL container API later | Newest runtime; a session is one virtual machine with its own disk and a Docker engine inside, separate from the WSL 2 distributions. prompt-jail uses one session per sandbox, so the virtual machine is the isolation boundary between sandboxes; no Compose support yet. |
| Proxmox VE + LXC | Proxmox VE 9.1 or later (x86\_64) | Unprivileged LXC containers | Proxmox VE REST API with an API token for lifecycle; a management SSH channel through the gateway for commands, because the API cannot run a command in a container | Built last. Sandboxes run on a remote server; the project comes from a repository, not a shared folder; prompt-jail builds LXC templates on the server from the same definitions, because the OCI import of Proxmox VE is still a technology preview; an administrator prepares a pool of isolated networks once; an LLM proxy, if used, is reached over the network. |

**Supported environment: Podman inside WSL 2.** There is no separate backend for Podman on Windows. A user who prefers Podman runs the Linux build of prompt-jail inside their WSL distribution, where it uses the Linux + Podman backend unchanged. The Windows build supports WSL Containers only. Inside WSL the vault key is protected by a passphrase file, and the Windows `doctor`, `setup` and wizard do not manage this environment. This support still depends on a hands-on check of Podman's networks inside WSL 2 (see Open questions).

**Backends declare what they can do.** Sharing a folder from the workstation is a capability of the two local backends. Where a capability is missing, prompt-jail refuses with a message that names the alternative: on Proxmox, `--project` points to `--repo`.

Architectures: x86\_64 is mandatory for all backends; arm64 is mandatory on Linux and a goal on Windows.

Minimum versions on Windows: Windows 11 with WSL 3.0.1 or later, the first release with generally available WSL Containers. Windows 10 is not supported.

**Command examples** (the CLI is called `prompt-jail`; `pjail` is a built-in short alias and works for every command)

```bash
# Show which backends this machine can use
prompt-jail backend list
pjail backend list            # same command via the short alias

# Create a sandbox – prompt-jail picks the backend automatically
prompt-jail create demo

# Or choose the backend yourself
prompt-jail create demo --backend podman
prompt-jail create demo --backend wslc

# Proxmox: store the API token once, register the server, then create a sandbox on it
# (the project comes from a repository, because a folder on your machine cannot be shared with a remote server)
prompt-jail secret add pve-token --type proxmox-api-token
prompt-jail backend add proxmox --url https://pve01.example.local:8006 --secret pve-token
prompt-jail create demo --backend proxmox --node pve01 --repo https://github.com/example/demo.git
```

## Functional objectives

**Environment detection and setup**

- Detect the host OS, installed runtimes (Podman, WSL version, `wslc`, Proxmox VE access) and their versions.
- `prompt-jail doctor` checks all prerequisites and reports each one as OK, missing or outdated, with the reason and the fix.
- `prompt-jail setup` installs or updates missing prerequisites for the selected backend.
- Select a backend automatically, with manual override. On Windows the backend is WSL Containers; users who prefer Podman run the Linux build of prompt-jail inside their WSL distribution.

Rules for `setup`:

- It always shows a plan first (what will be installed, from where, and whether admin rights or a reboot are needed) and asks for confirmation; `--dry-run` shows only the plan, `--yes` skips the confirmation for scripted use.
- It uses the platform's standard package sources (e.g. apt/dnf on Linux, `wsl --install` / `wsl --update` and winget on Windows) instead of downloading binaries itself.
- It requests admin rights only for the steps that need them and never changes anything on a Proxmox VE server; for Proxmox it only checks access and reports what an administrator must do, including the one-time creation of the pool of isolated networks.
- After running, it calls `doctor` again and shows the result.

| Backend | `doctor` checks | `setup` installs or fixes |
| --- | --- | --- |
| Linux + Podman | Podman version, rootless setup (subuid/subgid ranges), user namespaces, cgroups v2 | Podman and its rootless helpers via the distribution's package manager; subuid/subgid entries |
| Linux build inside WSL 2 | As Linux + Podman, inside the distribution | As Linux + Podman, inside the distribution; nothing on the Windows side |
| Windows + WSL Containers | WSL version that includes WSL Containers, `wslc` available, not blocked by policy | `wsl --update`; reports if an Intune policy blocks WSL Containers |
| Proxmox VE + LXC | API reachable, token valid and permitted, Proxmox VE version, storage for templates, network pool present and usable | Nothing on the server; stores the API token in the vault, lists required permissions and prints the steps for the administrator |
| All backends | Credential vault and OS keychain available, LLM proxy reachable (if registered) | Initialises the credential vault |

**Sandbox lifecycle**

- Create, start, stop, attach to, list and delete sandboxes.
- Execute commands inside a sandbox and open an interactive shell.
- Snapshot and restore a sandbox on every backend. A snapshot contains the sandbox's record from the state store and the sandbox's own volumes, including the workspace of a sandbox created with `--repo`. Folders shared from your machine are not included.
- Add and remove agents and tools in a running sandbox, without recreating or restarting it (see Supported agents and Supporting tools).
- The agent container is disposable: prompt-jail can rebuild it from the state store at any time. Everything that must survive lives on volumes: the home directory, agent configuration and logins, tool state and SSH host keys. Anything installed by hand inside the container is lost on a rebuild, so prompt-jail warns before it recreates a container.
- `configure` applies a change to the running sandbox where the runtime allows it; otherwise it recreates the container after confirmation.
- Update agents and tools in a running sandbox, check for available updates and roll back a failed update (see Updates below).
- `create` builds and starts a sandbox in one step (`--no-start` only builds it). `delete` asks for confirmation and keeps volumes unless told otherwise.

**Updates for agents and tools**

- **Check:** `prompt-jail update --check` lists installed and available versions of all agents and tools, per sandbox or across all sandboxes.
- **Update:** agents and tools are updated individually or all at once, in a running sandbox; the toolkit installs and verifies the packages in a build container, as for an installation.
- **Pinning:** a version can be pinned in the definition file or on the command line (e.g. `qwen-code@1.4`); pinned agents and tools are skipped by bulk updates until the pin is changed.
- **Safety net:** before an update, the toolkit takes a snapshot, which includes the tool's state volume (e.g. the Paperclip database); `--rollback` restores the previous version.
- **No hidden self-updates:** where an agent or tool updates itself automatically, the toolkit turns this off by default, so versions only change through `prompt-jail` and sandboxes stay reproducible.
- **Recorded:** the installed version is stored in the state store, so `export` and rebuilds use the same version.
- **Configuration and integrations survive:** after an update, the toolkit re-applies the tool configuration, proxy settings, hooks (e.g. Token Tracker) and port forwardings.
- **Automatic update on start (optional):** with `--auto-update on-start`, the toolkit checks for and installs updates every time the sandbox starts, before agents and tools are launched. The scope can be limited to agents or tools, pinned versions are respected, and the usual snapshot and backup are taken first. If an update fails or the package source is unreachable, the sandbox starts with the previous versions and shows a warning. The option is off by default, since it lengthens the start and makes sandboxes less reproducible.

  ```bash
  # Turn on automatic updates at every start (agents and tools)
  prompt-jail create myproject -f sandbox.yaml --auto-update on-start
  prompt-jail configure myproject --auto-update on-start
  
  # Limit it to agents only, or turn it off again
  prompt-jail configure myproject --auto-update on-start --auto-update-scope agents
  prompt-jail configure myproject --auto-update off
  
  # Start once without the automatic update (e.g. when offline)
  prompt-jail start myproject --no-update
  ```

**Declarative definition**

- One definition file in YAML per sandbox: base image, workload modules, packages, mounts, network rules, resource limits, environment variables.
- Templates for common agent setups (e.g. Node.js/Python agent, generic CLI agent).
- Validation of the definition file with clear error messages.
- A definition file is optional: every setting can also be given as a command-line option, so a sandbox can be created with a single command.
- When both are used, command-line options override the values in the definition file.
- `--export <file>` writes the effective configuration of a command-line call as a definition file; with `--dry-run` only the file is written and no sandbox is created. `prompt-jail export <sandbox>` does the same for an existing sandbox.
- The source of truth for an existing sandbox is its record in the state store on the workstation. The definition file is read by `create` and written by `export`; editing the file afterwards does not change a sandbox. A sandbox is managed from the workstation that created it.

**Setup wizard**

`prompt-jail wizard` guides the user through creating a sandbox step by step in the terminal, asking one question at a time with sensible defaults. It needs no prior knowledge of options or the definition file format.

1. **Name and backend:** suggests the detected backend; runs `doctor` and offers `setup` if prerequisites are missing.
2. **Workloads:** pick modules from a list (e.g. Web development, PostgreSQL, Azure DevOps).
3. **Agents:** pick agents; choose proxy mode (if a proxy is registered) or direct mode.
4. **Tools:** pick tools and their remote access (none or Tailscale).
5. **Files and data:** share project folders (local backends) or name the repository to clone, and add volumes for persistent data.
6. **Network:** shows the allow-list suggested by the chosen modules and agents; entries can be added or removed.
7. **Credentials:** set the Git identity, connect Azure DevOps or GitHub, and select existing secrets from the vault or add new ones without leaving the wizard.
8. **Access and maintenance:** SSH on or off, automatic updates on start, resource limits.
9. **Summary:** shows the resulting definition file and the equivalent one-line CLI command, then offers to create the sandbox, save the definition file, or both.

The wizard uses the same core as all other commands, so everything it creates can be changed later with the regular commands. It can start from an existing definition file (`--from`) to adjust a copy, and every step can be skipped to accept the defaults. The terminal and web UIs planned for phase 2 offer the same steps graphically.

```bash
# Start the wizard
prompt-jail wizard

# Start from an existing definition file and adjust a copy
prompt-jail wizard --from sandbox.yaml

# Only produce a definition file, without creating a sandbox
prompt-jail wizard --save-only sandbox.yaml

# Accept all defaults, only ask for the name
prompt-jail wizard --defaults
```

**Isolation controls**

- Explicit mounts: a shared folder is read-only unless marked writable; `--project` is the named opening that shares the project folder with write access; named volumes hold persistent sandbox data.
- Network modes, all enforced by the gateway: `allowlist` (the default: declared and user-added addresses), `none` (no outbound network at all, even for installed agents) and `full` (every host name, still logged, still HTTPS and HTTP only, and still without access to the workstation or to other sandboxes).
- CPU, memory and disk limits.
- Secret injection (e.g. API keys) from the encrypted credential vault, without writing them into images or definition files.
- Hardened container defaults on every backend: non-root user, no privilege escalation, no extra kernel capabilities, no host devices, and no access to the container engine's socket.
- Sandboxes cannot reach each other or services on the workstation, except a service explicitly allowed by name and port (e.g. an LLM proxy or Ollama running there); the gateway forwards that one port and nothing else.
- `prompt-jail inspect <sandbox>` lists everything a sandbox may access: folders, volumes, network addresses, credentials, published ports, SSH and remote access.
- Proxmox: connections verify the server's certificate, the API token is limited to a dedicated role and resource pool, and prompt-jail uses only the isolated networks an administrator created for it.

**Interfaces**

- Command-line interface prompt-jail (short alias pjail) as the primary interface.
- Machine-readable output (JSON) for scripting and integration with agent frameworks.

**Command examples**

```bash
# Check the machine, for all backends or for one
prompt-jail doctor
prompt-jail doctor --backend wslc

# Install what is missing: show the plan first, then run it
prompt-jail setup --backend podman --dry-run
prompt-jail setup --backend podman

# Create a sandbox from a definition file (create also starts it)
prompt-jail validate sandbox.yaml
prompt-jail create myproject -f sandbox.yaml

# Create the same sandbox with options only, without a definition file
prompt-jail create myproject \
  --project ~/src/myproject \
  --modules web-dev,postgresql,azure-devops \
  --agents claude-code,qwen-code \
  --tools token-tracker \
  --volume myproject-pgdata:/var/lib/postgresql/data \
  --allow dev.azure.com,registry.npmjs.org \
  --cpus 4 --memory 8G --disk 20G \
  --credentials ado-pat \
  --proxy

# Share an extra folder read-only: <folder on your machine>:<path in the sandbox>:ro
prompt-jail create docs-demo --project ~/src/app --mount ~/docs/specs:/reference:ro

# Save the configuration as a definition file while creating
prompt-jail create myproject --modules python --agents codex --export sandbox.yaml

# Only write the definition file, create nothing
prompt-jail create myproject --modules python --agents codex --export sandbox.yaml --dry-run

# Write the definition file of an existing sandbox
prompt-jail export myproject > sandbox.yaml

# Use a definition file and override single values
prompt-jail create myproject-big -f sandbox.yaml --memory 16G

# See everything a sandbox is allowed to access
prompt-jail inspect myproject

# Work inside the sandbox
prompt-jail shell myproject                 # open a terminal in the sandbox
prompt-jail exec myproject -- npm test      # run one command; everything after -- runs inside

# Save a state and return to it
prompt-jail snapshot myproject --name before-refactor
prompt-jail restore myproject before-refactor

# Stop, start, list and delete
prompt-jail stop myproject
prompt-jail start myproject
prompt-jail list
prompt-jail list --output json              # machine-readable, for scripts
prompt-jail delete myproject                # asks for confirmation; volumes are kept
```

**Example definition file** (`sandbox.yaml`)

```yaml
name: myproject
backend: auto           # let prompt-jail choose; or podman | wslc | proxmox
base: base:1.0
modules: [web-dev, postgresql, azure-devops, github]
agents: [claude-code, qwen-code@1.4]   # @version pins an agent; without it, updates install the latest version
tools:
  - name: token-tracker
  - name: tailscale
    secret: tailscale-key
    ephemeral: true
    hostname: myproject-sandbox
  - name: t3-code
    remote: tailscale
    state-volume: myproject-t3state
mounts:
  # Shared folder (bind mount): a folder on your machine that the sandbox may see
  - type: bind
    host: ~/src/myproject
    target: /workspace
    mode: rw            # rw = read and write; ro = read-only (the default)
  # Volume: storage that belongs to the sandbox and survives rebuilds; not a folder on your machine
  - type: volume
    name: myproject-pgdata
    target: /var/lib/postgresql/data
    mode: rw
    create: true        # create the volume if it does not exist yet
    size: 10G           # where the backend supports size limits
network:
  mode: allowlist       # none | allowlist | full
  allow: [registry.npmjs.org]   # provider addresses are added by the git section below
git:
  identity:
    name: Jane Doe
    email: jane.doe@example.com
  providers:
    - type: azure-devops
      organization: contoso
      secret: ado-pat           # name of the secret in the vault, never the token itself
    - type: github
      secret: github-token
ssh:
  enabled: true
  keys: [~/.ssh/id_ed25519.pub]
  via: local            # local | tailscale
  agent-forwarding: false
resources:
  cpus: 4
  memory: 8G
  disk: 20G
auto-update:
  mode: on-start        # off | on-start
  scope: all            # all | agents | tools
credentials: []         # further secrets from the vault, by name
proxy: true
```

A shared folder (bind mount) lets the sandbox see a folder on your machine. It is read-only unless marked writable. `--project <folder>` is the short form for sharing the project folder at `/workspace` with write access, because changing the project is the agent's job. `--repo <url>` clones a repository through the credential broker onto a volume at `/workspace` instead, and the work flows back by push; it works on every backend and is the way to bring a project into a Proxmox sandbox. A volume keeps data such as a database or a package cache across sandbox rebuilds without exposing any folder of your machine. Each backend maps volumes to its own mechanism: Podman volumes, named volumes in WSL Containers (optionally backed by a virtual disk with a size limit) and Proxmox VE mount points.

```bash
# Create and list volumes (storage that survives sandbox rebuilds)
prompt-jail volume create myproject-pgdata --size 10G
prompt-jail volume list

# Attach an existing volume when creating a sandbox: <volume name>:<path in the sandbox>
prompt-jail create myproject -f sandbox.yaml --volume myproject-pgdata:/var/lib/postgresql/data

# Delete a volume (refused while a sandbox still uses it)
prompt-jail volume delete myproject-pgdata
```

## Modular container images

Sandbox images are built from one shared base image plus optional workload modules, so new workloads can be added without touching the base or the other modules.

| Image | Purpose | Main contents |
| --- | --- | --- |
| Base | Foundation for every sandbox | Ubuntu LTS, non-root user, the prompt-jail helper as first process, shell tools, Git, curl, CA certificates, runtime for CLI agents |
| Azure DevOps | Working with Azure Repos, Pipelines and Boards | Git (through the credential broker), Azure CLI with the `azure-devops` extension (`az devops`, `az repos`, `az pipelines`, `az boards`) |
| GitHub | Working with GitHub repositories, pull requests and issues | Git (through the credential broker), GitHub CLI (`gh`) |
| Azure | Working with Microsoft Azure | Azure CLI, Azure Developer CLI (azd), Bicep, Azure PowerShell, Azure Functions Core Tools |
| .NET | .NET development | .NET SDK (current LTS), common `dotnet` global tools |
| Python | Python development | Python, `uv`/`pip`, virtual environment support |
| PostgreSQL | Creating and administering PostgreSQL databases | `psql`, `pg_dump`/`pg_restore`, optional local PostgreSQL server |
| Microsoft SQL | Creating and administering SQL Server databases | `sqlcmd`, `bcp`, optional local SQL Server |
| MySQL | Creating and administering MySQL databases | `mysql` client, `mysqldump`, optional local MySQL server |
| Web development | Frontend and full-stack web work | Node.js (LTS), npm/pnpm, Playwright with browsers for end-to-end testing |

Design rules for the modules:

- Every workload image derives from the base image; modules never depend on each other.
- Modules can be combined in one sandbox (e.g. Web development + PostgreSQL); the toolkit builds the resulting image on the user's backend by running the selected modules' steps on top of the base.
- Database modules separate client tools from the database server. In phase 1 the server runs inside the agent container as a supervised service under its own user, with its data on a volume; a server in its own container follows with the multi-container work of phase 3.
- Each module has its own version and changelog, so it can be updated independently of the base.
- Microsoft SQL Server on Linux is available for x86\_64 only, so this module's server part is not offered on arm64 hosts.
- Teams can add their own modules following the same structure.
- The base image and every module definition are signed with Sigstore (cosign), and so is the base LXC template for Proxmox. The toolkit verifies the signatures, pins the base by its digest and records the digest of the locally built image in the state store. The signature covers the reviewed base and the reviewed install steps, not the final image, which is built locally.
- Team modules are built locally from the given folder; the toolkit shows what a module installs before it is added.
- For Proxmox, the toolkit builds LXC templates on the server from the same module definitions: it creates a temporary container from the uploaded base template, runs the module steps in it and converts the result into a template. Modules therefore describe their installation steps independently of the image format.

**Definitions, catalogue and builds**

Modules, agents and tools are all described the same way, and that description is what prompt-jail trusts.

- **Definition:** a declarative YAML file with typed steps: distribution packages with pinned versions, a download with a checksum, an npm or pip install with a lockfile, files to place, services to supervise, the hosts needed while building and the hosts needed while running. A free-form `run` step exists for unusual installers and is shown prominently before a module is added.
- **Build container:** steps that need the network never run in the sandbox. They run in a throwaway build container on the backend, started from the sandbox's own image behind its own gateway, which allows only the hosts the definition declares. Modules are built into the image there; agents and tools are installed into a self-contained directory, verified and then copied into the running sandbox.
- **Catalogue:** the definitions are published as their own versioned, signed catalogue, separate from the prompt-jail binary, because agents release far more often than the toolkit. The binary carries the trust root and a baseline copy for offline use.
- **New versions:** a pipeline detects an upstream release, waits a cooling-off period of a few days, regenerates the lockfile and runs an install test. A change of version only is then signed and published automatically. Any change to what a definition may do (its steps, declared hosts or services) needs a maintainer's approval. An urgent security fix can skip the cooling-off period with a maintainer's approval.
- **What "verified" means:** users get exactly the tested dependency tree, and a definition's reach cannot change unnoticed. Nobody audits the code of the agents and tools themselves.

**Command examples**

```bash
# Show available modules and the images already built on this machine
prompt-jail module list
prompt-jail image list

# Modules are normally chosen when creating a sandbox – the image is built automatically
prompt-jail create myproject --modules web-dev,postgresql,azure-devops

# Build an image ahead of time (optional, e.g. to save time later)
prompt-jail image build --modules web-dev,postgresql,azure-devops

# Add a team's own module from a local folder, and update a module
prompt-jail module add ./modules/our-internal-tools
prompt-jail module update dotnet
```

## Credential handling

Credentials such as Azure DevOps personal access tokens (PATs) are stored only in an encrypted credential vault managed by the toolkit on the workstation – never in images, definition files, environment files or on disk in a sandbox.

- **Encrypted at rest:** the vault is a container file on the host, encrypted with age; its key is held in the operating system's keychain (see table below) or protected by a passphrase.
- **Git through a broker:** Git traffic to Azure DevOps and GitHub passes through a credential broker in the sandbox's gateway. Git inside the agent container is pointed at the broker and sends its requests without a token; the broker checks that they go to the connected organisation or host, adds the token and opens the encrypted connection to the provider. The token never enters the agent container, so an agent can use the repository access but cannot read or copy the token. Git works over HTTPS only.
- **Handed over at start, kept in memory:** `prompt-jail start` unlocks the vault and hands the token to the gateway, which holds it in memory only. `secret rotate` and `secret withdraw` update or remove it in a running gateway the same way. If a gateway restarts without the CLI – after a crash, or when a Proxmox server reboots – the sandbox has no Git access until the next `prompt-jail start`, and the sandbox's status says so.
- **Other credentials, decrypted only at runtime:** credentials that a program inside the sandbox must hold itself (e.g. an agent's API key in direct mode, or a token for `az devops` or `gh`) are unlocked when the sandbox starts and mounted into an in-memory file system (tmpfs); nothing is written to disk inside the sandbox.
- **No keyring inside the sandbox:** sandboxes are headless, so a desktop keyring cannot be unlocked there; the broker and the in-memory mount replace it.
- **Per-sandbox scoping:** each sandbox definition names the credentials it needs; a sandbox without such an entry gets none.
- **Lifecycle:** the toolkit can add, rotate, list (names only, never values) and revoke credentials, and warns before a PAT expires.
- **Know the limit:** a credential that is placed inside a sandbox can be read by an agent in it. Such credentials should have the smallest possible scope and a short lifetime; wherever possible, the broker is used instead.
- **Granted per sandbox:** access is given and taken away per sandbox (`secret grant`, `secret withdraw`), and every use is written to the audit log: the CLI records grants and withdrawals, the gateway records each brokered request.

**Keychain per host platform**

| Host | Keychain used for the vault key | Notes |
| --- | --- | --- |
| Windows | Windows Credential Manager | Also the default store of Git Credential Manager on Windows. |
| Linux with desktop | Secret Service keyring (GNOME Keyring, KWallet) via libsecret | Needs a graphical session to unlock the keyring. |
| Linux headless / Proxmox client / Linux build inside WSL 2 | Passphrase-protected age key file | Works without a graphical session. |

**Command examples**

```bash
# Store an Azure DevOps PAT in the encrypted vault
# (prompt-jail asks for the value; it is never typed as part of the command)
prompt-jail secret add ado-pat --type azure-devops-pat --expires 2027-03-01

# Show stored credentials (names and expiry dates only, never the values)
prompt-jail secret list

# Give a sandbox access to a credential, and take it away again
prompt-jail create myproject -f sandbox.yaml --credentials ado-pat
prompt-jail secret grant myproject ado-pat
prompt-jail secret withdraw myproject ado-pat

# Replace a credential with a new value, or remove it everywhere
prompt-jail secret rotate ado-pat
prompt-jail secret revoke ado-pat
```

**Git identity and provider access**

`prompt-jail git` sets who a sandbox commits as and which Git providers it may reach. Phase 1 supports Azure DevOps and GitHub (including GitHub Enterprise Server); both work the same way.

- **Identity:** name and e-mail for commits are set per sandbox, or once as the default for new sandboxes. `--from-host` copies only these two values from the Git configuration of the host; the host's Git configuration file and credential store are never shared.
- **Connect a provider:** `git connect` links a secret from the vault to a provider. Git traffic for exactly that host (and, for Azure DevOps, that organisation) is then routed through the credential broker; the token stays outside the agent container.
- **Provider command-line tools:** `az devops` and `gh` call the provider's API directly and need the token inside the sandbox. They are therefore off by default; `--with-cli` enables them for a sandbox and places the token in its memory (see "Know the limit" above).
- **Disconnect:** `git disconnect` ends the broker route for the sandbox and withdraws any token placed in it.
- **Tokens:** Azure DevOps uses a PAT; GitHub uses a fine-grained personal access token limited to the repositories the sandbox works on. Both should have the smallest possible scope and a short lifetime.
- **Check:** `git status` shows the identity, the connected providers and the token expiry, and tests the connection – without printing a token.
- **Commit signing:** signing keys stay on the host and are never shared with a sandbox. Commits made inside a sandbox are unsigned in phase 1; the user reviews them and signs when merging on the host. A separate signing key per sandbox is a possible later addition.

```bash
# Set who the sandbox commits as (name and e-mail)
prompt-jail git identity myproject --name "Jane Doe" --email jane.doe@example.com

# Or take name and e-mail from the Git configuration of your machine
prompt-jail git identity myproject --from-host

# Set a default identity for all new sandboxes
prompt-jail git identity --default --name "Jane Doe" --email jane.doe@example.com

# Azure DevOps: store a PAT once, then connect the sandbox to your organisation
# (Git works through the broker; the token never enters the agent container)
prompt-jail secret add ado-pat --type azure-devops-pat --expires 2027-03-01
prompt-jail git connect myproject azure-devops --organization contoso --secret ado-pat

# GitHub: store a fine-grained token once, then connect the sandbox
prompt-jail secret add github-token --type github-token --expires 2027-03-01
prompt-jail git connect myproject github --secret github-token

# GitHub Enterprise Server: name your own host
prompt-jail git connect myproject github --host github.example.com --secret github-token

# Also allow the provider's command-line tool (az devops or gh) in the sandbox;
# this places the token in the sandbox's memory
prompt-jail git connect myproject github --secret github-token --with-cli

# Show identity, connected providers and token expiry; test the connection
prompt-jail git status myproject

# Remove a provider from the sandbox again
prompt-jail git disconnect myproject github
```

## SSH access

Each sandbox can run an SSH server that is switched on and off by command. It serves as the access path for editors such as Visual Studio Code (Remote-SSH) and as a tunnel for logins that need a browser on the host, such as the Azure CLI.

- **Off by default:** `prompt-jail ssh enable` starts the SSH server in the agent container and publishes it through the gateway; `prompt-jail ssh disable` stops it, removes the published port and revokes the authorised keys. The setting survives restarts and rebuilds.
- **Not the management channel:** on Proxmox, prompt-jail itself always reaches a sandbox over a separate management channel through the gateway, with its own per-sandbox key, because the Proxmox API cannot run a command in a container. That channel is not the user-facing SSH described here and cannot be used to log in.
- **Key-based only:** no passwords, no root login; the user's public key is added on `enable`. Each sandbox keeps stable host keys, so a rebuild does not cause host-key warnings.
- **Reachable locally or via tailnet:** by default on a loopback port of the host, relayed by the gateway; optionally via the sandbox's Tailscale hostname. For Proxmox sandboxes, SSH is reached on the gateway's address or via Tailscale.
- **SSH config entry:** `prompt-jail ssh config` writes a host entry (e.g. `prompt-jail-myproject`) into a toolkit-managed file included from `~/.ssh/config`. VS Code Remote-SSH, Orca and plain `ssh` can then connect by name.
- **Visual Studio Code:** `prompt-jail ssh code` opens VS Code connected to the sandbox. VS Code needs a server component inside the sandbox; the toolkit pre-installs it through a module, so the sandbox's network is not opened for it.
- **Tunnel for browser logins:** many CLI logins (e.g. `az login`) open a browser and redirect to a local port. `prompt-jail ssh forward` forwards that port from the host into the sandbox, so the browser on the host completes the login; device-code login remains available as a fallback.
- **Agent forwarding off:** forwarding the host's SSH agent would let the sandbox use the user's private keys, so it is disabled unless explicitly enabled per session.
- **Audit:** connections and forwarded ports are logged and shown with `prompt-jail ssh status`.
- **Forwarding is restricted:** only forwardings started by prompt-jail from the host into the sandbox are allowed. The sandbox cannot open tunnels back to the host or into the network (no remote forwarding, no tunnel devices).
- **Security note for VS Code:** Remote-SSH trusts the machine it connects to. Microsoft's security note for the extension states that a compromised remote could use the connection to execute code on the local machine. With Remote-SSH, the editor connection is therefore a possible path out of the sandbox. `prompt-jail ssh code` shows this warning on first use; for untrusted work, a browser-based editor served from inside the sandbox is the safer choice and is available as a tool (see Supporting tools).

**Command examples**

```bash
# Switch SSH on (login with your key only) and off again
prompt-jail ssh enable myproject --key ~/.ssh/id_ed25519.pub
prompt-jail ssh disable myproject

# Show whether SSH is on, the port, the allowed keys and recent connections
prompt-jail ssh status myproject

# Add the sandbox to your SSH configuration, then connect by name
prompt-jail ssh config myproject
ssh prompt-jail-myproject

# Reach SSH over your Tailscale network instead of a local port
prompt-jail ssh enable myproject --via tailscale

# Open Visual Studio Code connected to the sandbox (Remote-SSH; shows a security note first)
prompt-jail ssh code myproject

# Azure login with the browser on your machine:
# forward the login's callback port into the sandbox, then log in there
prompt-jail ssh forward myproject --port 8400
prompt-jail exec myproject -- az login

# Alternative without a browser callback
prompt-jail exec myproject -- az login --use-device-code

# Stop the forwarding
prompt-jail ssh forward myproject --port 8400 --stop
```

## Supported agents

Phase 1 supports nine agents: the three leading coding agents of the large commercial providers, and six agents built for or around open-weight models. Like workloads, each agent is an installable agent module on top of the base image.

**Commercial provider agents**

| Agent | Provider | Models | Licence |
| --- | --- | --- | --- |
| Claude Code | Anthropic | Claude | Proprietary |
| Codex CLI | OpenAI | GPT / Codex models | Apache-2.0 |
| GitHub Copilot CLI | GitHub / Microsoft | Several providers via Copilot | Proprietary |

**Open-weight model agents**

| Agent | Maker | Primary models | Licence |
| --- | --- | --- | --- |
| Qwen Code | Alibaba (Qwen) | Qwen coder models; also other APIs and local models | Apache-2.0 |
| Kimi Code CLI | Moonshot AI | Kimi K2 / K3 family | MIT |
| Mistral Vibe CLI | Mistral AI | Devstral, Mistral Medium / Large | Apache-2.0 |
| DeepSeek Harness (`dsh`) | DeepSeek | DeepSeek V4 family | Open source (licence to be confirmed) |
| OpenCode | Open-source project | Provider-agnostic: GLM, MiniMax, DeepSeek, Qwen, local models via Ollama or OpenAI-compatible endpoints | MIT |
| Hermes Agent | Nous Research | Model-agnostic: Nous Portal, OpenRouter, Kimi, GLM, MiniMax, OpenAI, Anthropic or any custom endpoint | MIT |

Hermes Agent is a general-purpose agent with persistent memory, self-written skills and optional messaging integrations (e.g. Telegram, Slack), not only a coding agent. In a sandbox, its memory and skills live on a volume, and messaging integrations are off by default because they open additional network paths. The toolkit installs it from its Python package rather than through the vendor's install script, so the installed version can be pinned and verified.

Requirements for agent modules:

- Each agent module declares its install method (npm package, binary, pip), its config paths and the API keys it needs; keys are injected as secrets at runtime.
- Each agent module declares the provider API endpoints it needs. Installing the agent adds them to the sandbox's allow-list and shows them; removing the agent takes them away again.
- Agents that support local models can reach an inference server on the workstation (e.g. Ollama, LM Studio) once it is allowed by name and port; the gateway forwards that one port.
- Several agents can be installed in one sandbox; the user picks the active one at start.
- The agent list is reviewed at least once per quarter, because the open-weight agent landscape changes quickly.
- Agents can be added to and removed from a running sandbox. Removal also deletes the agent's configuration and its proxy token.
- Runtime changes are recorded in the state store, so `prompt-jail export` reflects them and a rebuilt sandbox gets the same agents again.
- Installing an agent does not widen the sandbox's network beyond the endpoints the agent declares: the toolkit installs the package in a throwaway build container that may reach only the hosts the definition names, checks it against the pinned version and the checksums of its dependency tree, and only then copies it into the running sandbox.

**Command examples**

```bash
# Show all agents prompt-jail can install
prompt-jail agent list --available

# Install agents into a sandbox (also works while it is running)
prompt-jail agent install myproject claude-code
prompt-jail agent install myproject qwen-code@1.4,kimi-code     # @1.4 pins a version

# Install an agent set up for the optional LLM proxy
prompt-jail agent install myproject mistral-vibe --proxy

# Show the agents in a sandbox with their versions, and start one
prompt-jail agent list myproject
prompt-jail agent run myproject claude-code

# Remove an agent (also deletes its configuration and proxy token)
prompt-jail agent remove myproject kimi-code

# Check for updates, then update one agent or all agents without a pinned version
prompt-jail agent update myproject --check
prompt-jail agent update myproject claude-code
prompt-jail agent update myproject --all

# Move a pinned agent to another version, or undo the last update
prompt-jail agent update myproject qwen-code --to 1.5
prompt-jail agent update myproject claude-code --rollback
```

## LLM proxy (optional)

The LLM proxy is an optional component, and it can run on the user's machine or on another host. Without it, each agent reaches its model provider directly through its own login or API key, exactly as it would outside a sandbox; the toolkit injects that agent's credentials from the vault and allows the provider's API endpoints. The proxy adds convenience: provider credentials are entered once instead of in every agent and every sandbox.

- **Where it runs:** on the same machine as prompt-jail, or on a completely different host, e.g. a shared server for a team or a home lab. prompt-jail connects to an existing proxy and needs only its address and access key; it does not install or operate a proxy.
- **One place for provider logins:** the proxy holds all provider logins (API keys, and subscription logins only where the provider's terms allow it). The proxy keeps these logins itself, wherever it runs; the vault stores only the access key prompt-jail needs to reach it.
- **Sandboxes never see real credentials:** each sandbox gets only the proxy URL and its own proxy token, which can be revoked per sandbox.
- **Pluggable proxy:** the toolkit supports proxies that expose OpenAI-, Anthropic- and Gemini-compatible endpoints; [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) (Go, MIT) is the reference candidate.
- **Network:** in proxy mode, a sandbox's allow-list contains the proxy's address instead of the provider APIs. For a proxy on the same machine, the gateway forwards exactly the proxy's port as a named service of the workstation; for a proxy on another host, the sandbox may reach exactly that host and port.
- **Protected connection:** a proxy on the same machine listens on localhost or an internal interface only. A proxy on another host is reached over an encrypted connection only (HTTPS with certificate check, or the user's Tailscale network); prompt-jail refuses an unencrypted connection to another host.
- **Direct mode stays fully supported:** sandboxes without a proxy, and agents that cannot use one, connect to their providers directly; their credentials come from the vault, and their allow-list contains the provider endpoints.

**Proxy configuration by command**

Every agent module ships a proxy configuration template (environment variables or config file entries, e.g. a custom provider in Codex's `config.toml`). The toolkit applies it by command:

| Command (working names) | Effect |
| --- | --- |
| `prompt-jail proxy add` | Registers a proxy by its address, on this machine or on another host, and stores its access key in the vault |
| `prompt-jail agent install <sandbox> <agent> --proxy` | Installs the agent and writes its proxy configuration in the same step |
| `prompt-jail proxy configure <sandbox>` | Applies or refreshes the proxy configuration for all agents in an existing sandbox |
| `prompt-jail proxy status <sandbox>` | Shows which agents use the proxy and whether it is reachable |

Without a registered proxy, all sandboxes use direct mode. Once a proxy is registered, proxy mode becomes the default for new sandboxes; `--no-proxy` opts out.

```bash
# Register a proxy that runs on this machine
prompt-jail proxy add --url http://127.0.0.1:8080 --type cliproxyapi

# Register a proxy that runs on another host (HTTPS required; prompt-jail asks for the access key)
prompt-jail proxy add --url https://llm-proxy.example.internal --type cliproxyapi

# Check that the proxy can be reached, and which agents in a sandbox use it
prompt-jail proxy status myproject
```

**Provider terms for subscription logins**

Proxy mode is designed for API keys. Whether a subscription login may be used through a proxy differs by provider, and most providers restrict it. The table summarises public sources as of December 2026; it is not legal advice, and terms change.

| Provider | What the terms say | Consequence in prompt-jail |
| --- | --- | --- |
| Anthropic (Claude) | Logins from Free, Pro and Max plans are meant only for Claude Code and Claude.ai; using their OAuth tokens in any other tool violates the Consumer Terms (clarified in February 2026). | Through the proxy: API key only. Claude Code itself can log in with a subscription in direct mode. |
| OpenAI (Codex) | Sign in with ChatGPT lets Plus and Pro subscribers use their plan in listed partner apps and open-source integrations and in personal, local projects; commercial or hosted services need approval. No explicit rule on proxies was found; the terms forbid sharing credentials and circumventing limits. | Through the proxy: API key. Codex can log in with a ChatGPT plan in direct mode. |
| Google (Gemini CLI, Antigravity) | OAuth tokens and other credentials may not be used in third-party software outside the official runtime, and the tool may not serve as a raw model proxy; violations lead to suspension of access. | Through the proxy: API key only. |
| GitHub (Copilot) | No clear statement was found; proxies for the Copilot API are reverse-engineered and not supported by GitHub. | Not offered through the proxy. Copilot CLI logs in itself in direct mode. |

Rules that follow for the toolkit:

- Subscription logins stay with the provider's own agent: in direct mode, each agent logs in itself inside its sandbox.
- `proxy add` and `agent install --proxy` show a short notice about provider terms; complying with them is the user's responsibility.
- The table is reviewed together with the agent list, at least once per quarter.

## Supporting tools

Besides agents, the toolkit supports tools that manage or analyse agent work, many of them through a web interface. Like agents and workloads, each is an installable tool module.

| Tool | Category | What it does | Runs where | Integration with the sandbox |
| --- | --- | --- | --- | --- |
| T3 Code | Agent orchestrator | Open-source web and desktop GUI for coding agents (Codex, Claude Code, OpenCode and others) with sessions, Git integration and supervised / full-access modes | Server inside the sandbox | Web UI published to the host on a loopback port; drives the agents installed in the same sandbox |
| Orca | Agent orchestrator | Desktop workspace that runs several CLI agents side by side, each in its own Git worktree; supports remote worktrees over SSH | Desktop app on the host | Connects to the sandbox via SSH; agents and worktrees stay inside the sandbox |
| Paperclip | Agent orchestrator | Open-source control plane that organises agents as a team with roles, tasks, budgets and audit logs; bundles a Node.js server, PostgreSQL and a web UI | Server, database and all agents inside one sandbox (phase 1) | Local adapters start the agent CLIs as child processes in the same sandbox; web UI published to the host on a loopback port |
| Token Tracker | Analysis | Local-first dashboard for token usage, costs and rate limits across many coding agents | Inside the sandbox | Reads the agents' local session files; dashboard published to the host on a loopback port |
| Tokscale | Analysis | CLI and visualisation dashboard for token usage and costs across multiple coding agents | Inside the sandbox | Reads the agents' local session files; CLI output in the terminal, dashboard published on a loopback port |
| Tailscale | Remote access | Joins the sandbox to the user's private Tailscale network (tailnet), so its web UIs and SSH can be reached from other devices, e.g. a phone or a second computer | In the sandbox's gateway, as a built-in part of it | Needs no TUN device or extra privileges; auth key comes from the credential vault; sandbox registers as an ephemeral node; the agent container gets no access to the tailnet |
| Browser editor | Editor | Code editor that runs inside the sandbox and is used in the browser (built on code-server); the safer alternative to VS Code Remote-SSH | Inside the sandbox | Web UI behind the gateway's reverse proxy on localhost; the editor has no connection into the host |

Requirements for tool modules:

- Web interfaces are published only to the host's loopback address (127.0.0.1), never to the network, unless the user explicitly allows it.
- Each tool module declares its ports; the toolkit shows the resulting URLs after the sandbox starts.
- Sandboxes can optionally run an SSH server with key-based login only, so host-side orchestrators such as Orca can connect.
- Analysis tools run in the same sandbox as the agents they observe, so session data never has to leave the sandbox.
- The tool list is reviewed together with the agent list, as these projects are young and change quickly.
- Tools can be added to and removed from a running sandbox; runtime changes are recorded in the state store like agent changes.
- Many container runtimes fix published ports when a container is created. So that tools with web interfaces can be added later, each sandbox gets one published port at creation time. It belongs to the gateway, whose reverse proxy routes it to the tools in the agent container (see Port forwarding for tools); the agent container publishes nothing.
- Tailscale is off by default and enabled per sandbox. It runs inside the gateway, so it needs no TUN device and its own traffic never appears on the sandbox's allow-list.
- The Tailscale auth key is stored in the credential vault and handed to the gateway in memory like a Git token; throwaway sandboxes use ephemeral keys so they disappear from the tailnet when they stop.
- Tailscale only opens inbound access to the sandbox's own services (web UIs, SSH). It cannot become a way around the network allow-list: it runs in the gateway, and the agent container cannot use the tailnet, exit nodes or routes into it.
- The gateway's reverse proxy accepts only its own host names and requires a per-sandbox access token, so other programs and web pages on the host cannot reach the tools unnoticed, and an agent can neither read the token nor change the check. `prompt-jail tool urls` opens the interfaces with that token.
- Tool packages are installed in a build container and verified like agent packages; installing a tool does not widen the sandbox's network beyond the hosts the tool declares.

**Tool configuration**

Each tool module exposes its relevant settings through one command, `prompt-jail tool configure <sandbox> <tool>`. The toolkit translates them into the tool's own flags, environment variables or config files, stores secrets in the vault and records the settings in the state store, so `export` and rebuilds keep them. Every tool starts with safe defaults: loopback only, no cloud features, no remote access.

A shared option `--remote tailscale` makes a tool reachable over the tailnet. Because all web interfaces sit behind the gateway's reverse proxy, the toolkit publishes that proxy once via Tailscale Serve (HTTPS, tailnet only) and adjusts each tool's own security settings where needed. Public exposure via Tailscale Funnel is not offered.

| Tool | Configuration scenarios | Toolkit default |
| --- | --- | --- |
| T3 Code | Host and port behind the reverse proxy; auth token (stored in the vault); remote access via Tailscale (T3 Code supports Tailscale Serve and pairing a mobile device by QR code); state directory on a volume so threads survive rebuilds | Loopback only, auth token always set, no pairing |
| Orca | Generate an SSH host entry for the sandbox so Orca on the host can open remote worktrees; optionally via the sandbox's Tailscale hostname | SSH via loopback port, key-based login only |
| Paperclip | Deployment mode (`local_trusted` for loopback, `authenticated` + `private` for tailnet access); allowed hostnames (e.g. the sandbox's tailnet name); one adapter per installed agent; database on a volume | `local_trusted`, loopback only, adapters for all installed agents |
| Token Tracker | Dashboard port behind the reverse proxy; which agents' hooks are installed; optional leaderboard and cloud sync | Hooks for all installed agents (re-applied when agents are added at runtime); leaderboard and cloud sync off |
| Tokscale | Which agents' session data is read; dashboard behind the reverse proxy | All installed agents; local only |
| Tailscale | Hostname, ephemeral node, tags for tailnet access rules, which sandbox services are served | Off; when on: ephemeral, Serve only, no exit node, no Funnel |
| Browser editor | Which folder it opens; which extensions are pre-installed; remote access via Tailscale | Opens the project folder, localhost only, extensions only from the module |

**Port forwarding for tools**

Every tool with a web interface is reachable from the host automatically after installation; `prompt-jail tool urls` lists the addresses.

- **Default – one port, routed by name:** the sandbox's single published port leads to the gateway's reverse proxy, which routes by host name, e.g. `http://token-tracker.myproject.localhost:7000`. Names under `.localhost` resolve to the local machine in common browsers, and routing by host name avoids problems with web apps that expect to run at the root path.
- **Dedicated port per tool:** for tools or clients that need their own port (e.g. a desktop app or a tool that does not work behind a proxy), `prompt-jail tool forward` maps a tool directly to a chosen host port, e.g. Token Tracker to `localhost:7680`.
- **Via SSH tunnel:** when the backend cannot publish ports on the user's machine – e.g. a Proxmox sandbox on a remote server – the toolkit forwards the same ports through its management channel to the gateway (`--via ssh`); user-facing SSH does not have to be enabled for this.
- **Via tailnet:** with `--remote tailscale`, the tool is reachable on the sandbox's tailnet address instead (see Tool configuration).
- **Loopback only:** forwarded ports bind to `127.0.0.1` on the host unless the user explicitly chooses another address.
- **Lifecycle:** forwardings are recorded in the state store, re-created on start and removed together with the tool.

**Command examples**

```bash
# Install tools into a sandbox (also works while it is running)
prompt-jail tool install myproject t3-code
prompt-jail tool install myproject paperclip,token-tracker

# Remove a tool
prompt-jail tool remove myproject paperclip

# Check for updates, update one tool or all, undo an update
prompt-jail tool update myproject --check
prompt-jail tool update myproject paperclip
prompt-jail tool update myproject --all
prompt-jail tool update myproject paperclip --rollback

# Check and update agents and tools in all sandboxes at once
prompt-jail update --check --all-sandboxes
prompt-jail update --all-sandboxes

# Show the addresses of all web interfaces
prompt-jail tool urls myproject
#   token-tracker  http://token-tracker.myproject.localhost:7000
#   t3-code        http://t3-code.myproject.localhost:7000

# Give Token Tracker its own port on your machine
prompt-jail tool forward myproject token-tracker --port 7680
#   -> http://localhost:7680

# Same for a Proxmox sandbox on a remote server, through the management channel
prompt-jail tool forward myproject token-tracker --port 7680 --via ssh

# List and stop forwardings
prompt-jail tool forward myproject --list
prompt-jail tool forward myproject token-tracker --stop

# Show the current settings of a tool
prompt-jail tool show myproject t3-code

# Tailscale: store the auth key once, then connect the sandbox to your Tailscale network
prompt-jail secret add tailscale-key --type tailscale-authkey
prompt-jail tool install myproject tailscale --secret tailscale-key --ephemeral --hostname myproject-sandbox
prompt-jail tool configure myproject tailscale --tag tag:agent-sandbox

# T3 Code: reach it over Tailscale, pair a phone by QR code, keep its data on a volume
prompt-jail tool configure myproject t3-code --remote tailscale
prompt-jail tool configure myproject t3-code --pair-device
prompt-jail tool configure myproject t3-code --state-volume myproject-t3state

# Orca: add the sandbox to your SSH configuration (optionally via its Tailscale name)
prompt-jail tool configure myproject orca --ssh-config --via tailscale

# Paperclip: switch from local-only to Tailscale access with login
# (sets deployment mode authenticated + private and allows the sandbox's Tailscale host name)
prompt-jail tool configure myproject paperclip --remote tailscale
prompt-jail tool configure myproject paperclip --db-volume myproject-paperclip-db

# Token Tracker: set up its hooks for all agents; keep leaderboard and cloud sync off
prompt-jail tool configure myproject token-tracker --hooks all --leaderboard off --cloud-sync off

# Tokscale: read only the data of selected agents
prompt-jail tool configure myproject tokscale --agents claude-code,codex

# Switch remote access for a tool off again
prompt-jail tool configure myproject t3-code --remote none
```

```bash
# Browser editor: install it, then open it in your browser
prompt-jail tool install myproject browser-editor
prompt-jail tool urls myproject
#   browser-editor  http://browser-editor.myproject.localhost:7000
```

## Non-functional objectives

| Area | Objective |
| --- | --- |
| Platform independence | One codebase; platform-specific code is limited to clearly separated backend adapters. |
| Distribution | A single self-contained executable per OS/architecture; no separate language runtime required. |
| Security | Least privilege by default; rootless containers wherever possible; no secrets in logs or images. |
| Usability | A new user gets a working sandbox in under 10 minutes; consistent commands across all backends. |
| Maintainability | Backend adapters share one interface and one test suite; backends declare their capabilities, and the core refuses clearly when one is missing; adding a backend requires no changes to the core. |
| Testability | All tests are written in Go. Linux tests run in CI for every pull request; Windows and Proxmox tests run on project-owned machines for trusted branches only. |
| Transparency | Every action the toolkit performs on the runtime can be shown (dry-run / verbose mode). |
| Licence | Apache License 2.0. |

## Programming language

Recommendation: **Go**. It produces a single static binary for Linux and Windows from one codebase, and it is the native language of the container ecosystem the toolkit builds on.

| Criterion | Go | Rust | Python | C# / .NET |
| --- | --- | --- | --- | --- |
| Single binary, no runtime needed | Yes, by default | Yes, by default | Only via bundlers (PyInstaller etc.) | Yes, with Native AOT / single-file publish |
| Cross-compiling Linux ↔ Windows | Trivial (`GOOS`/`GOARCH`) | Good, needs target toolchains | Not applicable; build per OS | Good |
| Container ecosystem fit | Excellent: Podman and most container tooling are written in Go | Good, fewer ready-made libraries | Good (podman-py), but thin | Limited |
| Windows native APIs (WSL, named pipes) | Good (`x/sys/windows`) | Very good (`windows-rs`) | Moderate (ctypes, pywin32) | Very good |
| Development speed | High | Moderate (steeper learning curve) | Very high | High |
| Memory safety | Garbage-collected | Compile-time guaranteed | Garbage-collected | Garbage-collected |

Why Go over the alternatives:

- **Rust** is the strongest alternative. It would win if deep integration with the native WSL container API becomes central, but it slows down development of what is mostly orchestration code.
- **Python** is fastest to prototype, but shipping it as a dependable, runtime-free tool on Windows is cumbersome.
- **C# / .NET** fits Windows well but has little traction in the Linux container ecosystem.

Architecture consequence: the core (CLI, definition parsing, validation, templates) is platform-neutral Go. Each backend is an adapter behind a shared Go interface; Windows-specific code is isolated via build tags. The gateway and the helper are Go programs from the same repository, built and released together with the CLI, so their versions cannot drift apart.

Development requirement: all tests are written in Go as well. Unit tests, integration tests against the real backends, end-to-end tests of the CLI and the security tests all use Go's `testing` package and run with `go test`. The project uses no test scripts in other languages (shell, PowerShell, Python), so one toolchain builds and verifies prompt-jail on every platform.

## Non-goals for phase 1

- No terminal UI or web UI; the CLI is the only interface in phase 1 (both UIs are planned for phase 2).
- No macOS support.
- No Docker backend of its own: Docker Engine and Docker Desktop are not supported, because the toolkit relies on unprivileged, rootless containers. The one exception is WSL Containers, which run a Docker engine inside their own virtual machine; there the virtual machine provides the isolation.
- No orchestration of multiple sandboxes as one application (Compose-style) and no separate service containers: a sandbox is exactly one agent container and its gateway. WSL Containers do not yet support Compose either.
- No own LLM agent: the toolkit hosts agents, it does not provide one.
- No hosted or cloud execution: sandboxes run on the workstation or on a Proxmox server the user controls.
- No background service (daemon) on the workstation: the long-lived functions live in each sandbox's gateway.
- No inspection of encrypted traffic: the gateway filters by host name and never installs a certificate in a sandbox.
- No adapter that drives Podman inside WSL 2 from Windows: that setup uses the Linux build of prompt-jail.
- No catalogue run by a team with its own signing key: team modules come from a local folder.
- No installation or operation of an LLM proxy: prompt-jail only connects to an existing one.

## Outlook: later phases

![Phase 1 delivers the secure core; phase 2 adds the terminal and web UI, phase 3 deeper integration, and later macOS support, a tray app and team policy profiles.](prompt-jail-roadmap.svg)

Phase 1 is the scope of this document; every later phase builds on the same core and the same commands.

- **Phase 2 – user interfaces:** a terminal UI (TUI) and a web UI that make creating sandboxes easier, e.g. a graphical version of the setup wizard (same steps as prompt-jail wizard), plus an overview of running sandboxes. Both are built on the same core as the CLI:
  - The TUI ships in the same Go binary (`prompt-jail tui`).
  - The web UI is embedded in the binary and served only on the loopback address (`prompt-jail web`).
  - Both require an internal API of the core, so the API/daemon mode moves from phase 3 to phase 2.
  - Every action in the UIs can be shown as the equivalent CLI command and exported as a definition file.
- **Phase 2 – more targets:** a sandbox packaged as its own WSL distribution.
- **Phase 3 – integration:** native WSL container API instead of the `wslc` CLI, Compose-style multi-container sandboxes.
- **Phase 3 – central orchestrator with worker sandboxes:** one sandbox runs the orchestrator (e.g. the Paperclip server); each agent runs in its own worker sandbox with its own credentials and resource limits. This requires an internal network between sandboxes, allow-lists that let workers reach only the orchestrator, and a webhook receiver module that starts the agent inside each worker sandbox.
- **Later:** macOS support, a tray app, policy profiles for teams.

## Success criteria for phase 1

- A definition file that takes its project from a repository produces a working sandbox on all three backends without modification; one that shares a folder works on the two local backends.
- All lifecycle commands (create, start, exec, stop, delete) work identically on all three backends.
- A sandbox without explicit mounts or network rules has no access to host files and no outbound network.
- Release artifacts are built from one repository for Linux (x86\_64, arm64) and Windows (x86\_64).
- The CI pipeline tests every backend on its real host OS: Linux on hosted runners, Windows and a Proxmox VE test node on project-owned machines.
- The gateway design has passed a hands-on network check on all three backends before any release is declared stable.
- An automated security test verifies the defaults on every backend: no host files, no outbound network, no readable credentials, no port reachable from the network.
- A developer without container experience creates a first sandbox with the wizard in under 10 minutes, without reading Podman documentation.
- A Git token connected through the credential broker cannot be read from inside the agent container.

## Decisions taken

| Topic | Decision |
| --- | --- |
| Programming language | Go, for the toolkit and for all tests |
| Container engines | Podman, WSL Containers and Proxmox LXC; no Docker Engine or Docker Desktop, because the toolkit relies on unprivileged containers. Exception: WSL Containers use a Docker engine internally and isolate through their own virtual machine |
| Licence | Apache License 2.0 (ADR 0022) |
| Definition file | YAML (`sandbox.yaml`) |
| Windows support | Windows 11 only, with WSL 3.0.1 or later |
| Credential vault | Encrypted with age; the key is held in the operating system's keychain |
| LLM proxy | Optional; prompt-jail only connects to an existing proxy, on the same machine or on another host |
| Credential broker | Part of phase 1 for Git access to Azure DevOps and GitHub; it runs in the gateway, and the token never enters the agent container |
| Browser editor | Tool module in phase 1, as the safer alternative to VS Code Remote-SSH |
| Commit signing | Commits made inside a sandbox are unsigned in phase 1; signing keys stay on the host and the user signs when merging |
| Backend on Windows | WSL Containers; Podman in WSL 2 is a supported environment that runs the Linux build (ADR 0014) |
| Images on Proxmox | Own LXC templates built on the server from the same definitions; no dependency on the OCI import, which is a technology preview (ADR 0017) |
| Signing | Sigstore (cosign) for the base image, the base LXC template and the catalogue of definitions |
| Browser editor product | code-server, because it follows VS Code releases and security fixes closely |
| Provider logins through the proxy | API keys; subscription logins stay with the provider's own agent in direct mode |
| Enforcement point | A gateway container beside every agent container; no background service on the workstation (ADR 0001) |
| Outbound traffic | Steered by DNS through the gateway and filtered by host name; encrypted traffic is not opened; three network modes, all behind the gateway; workstation services allowed by name and port (ADR 0002) |
| Default network | Closed; installing an agent or tool opens the addresses its definition declares (ADR 0003) |
| Inbound access | Published port, reverse proxy, SSH relay and Tailscale all live in the gateway (ADR 0004) |
| Gateway | One Go program from the same repository, released with the CLI, without state of its own (ADR 0005) |
| Inside the agent container | A prompt-jail helper runs as the first process and supervises services, including database servers (ADR 0006) |
| Source of truth | A state store on the workstation; the definition file is input to `create` and output of `export` (ADR 0007) |
| Container lifetime | Disposable agent container, durable volumes; a snapshot is the state record plus the sandbox's own volumes (ADR 0008) |
| Git tokens in the gateway | Handed over at `start`, held in memory only (ADR 0009) |
| Audit log | CLI actions on the workstation plus gateway events on a volume only the gateway mounts (ADR 0010) |
| Proxmox | In phase 1, built last, designed in first; the project comes from a repository; backends declare capabilities (ADR 0011) |
| Proxmox control | A management SSH channel through the gateway, authenticated on first contact by a one-time secret (ADR 0012) |
| Proxmox networks | A pool of isolated networks created once by an administrator (ADR 0013) |
| Local control path | The `podman` and `wslc` commands and their native exec (ADR 0015) |
| WSL Containers sessions | One session, and so one virtual machine, per sandbox (ADR 0016) |
| Image composition | Built locally from a signed base and signed definitions (ADR 0017) |
| Install-time downloads | In a throwaway build container behind its own gateway (ADR 0018) |
| Definition format | Declarative YAML with typed steps and a visible free-form step (ADR 0019) |
| Base distribution | Ubuntu LTS (ADR 0020) |
| Catalogue | Published and signed separately from the binary; automated version bumps with a cooling-off period and a maintainer's approval for capability changes (ADR 0021) |
| Project folder | Shared folders are read-only unless marked writable; `--project` is the named opening with write access |
| Build order and verification | Linux first; a hands-on network check on every backend gates any stable release; Windows and Proxmox are tested on project-owned machines (ADR 0023) |

## Open questions

The design questions are decided; the results are listed under Decisions taken and recorded in `docs/adr/`. The following points are still open.

**Hands-on network checks (the spike).** The gateway design was confirmed from documentation, API descriptions and source code only. These behaviours must be tried on a real machine per backend. If a check on Podman, WSL Containers or the Proxmox network fails, the gateway decision (ADR 0001) is reopened.

| Backend | To be checked |
| --- | --- |
| Rootless Podman | Whether an agent container on an internal network can reach the workstation's loopback; making the gateway the only DNS resolver; publishing a port from a container that is on two networks |
| WSL Containers | A container on an internal and an outbound network at once; creating and selecting a session per sandbox from the `wslc` command; reaching the Windows host name from an internal network |
| Proxmox VE | Token permissions for converting a container into a template and copying it; passing a one-time secret into a new container through the API; whether consoles really reject API tokens |
| Podman inside WSL 2 | Internal networks and published ports; if this fails, Podman inside WSL 2 leaves phase 1 |

**Open work.**

- **Spike checklist:** the checks above are to be written up as a GitHub issue. Open; not yet created.
- **Test machines:** a Windows 11 machine with WSL 3.0.1 or later and a Proxmox VE 9.1 or later node are planned, without an owner or a date yet. Until both exist and the checks have passed, the gateway and the adapter interface are provisional and no stable release is made.
- **Base distribution:** Ubuntu LTS is to be confirmed against the vendors' support pages (SQL Server, Playwright, Azure CLI) when the modules are written.

## Sources

- [WSL containers now generally available](https://blogs.windows.com/windowsdeveloper/2026/09/29/wsl-containers-now-generally-available/) – Windows Developer Blog, 29 Sep 2026
- [WSL container documentation](https://learn.microsoft.com/en-us/windows/wsl/wsl-container) – Microsoft Learn
- [WSL containers are generally available on Windows](https://www.helpnetsecurity.com/2026/09/30/microsoft-wsl-containers-available/) – Help Net Security, 30 Sep 2026 (Compose not yet supported)
- [State of CLI Coding Agents, Mid-2026](https://blog.arcbjorn.com/state-of-cli-coding-agents-2026) – Mistral Vibe, Kimi Code CLI, Qwen Code
- [Best AI Coding Agents in 2026](https://paradev.com/compare/best-coding-agents) – licences of Codex CLI, Qwen Code, Mistral Vibe, Kimi Code
- [Best Open-Source Terminal Coding Agents in 2026](https://agentpedia.codes/blog/best-open-source-terminal-coding-agents-2026) – OpenCode
- [dsh-code README](https://raw.githubusercontent.com/guoxiucai/dsh-code/main/README.md) – refers to the official DeepSeek Harness runtime
- [T3 Code: An Open-Source GUI for Managing AI Coding Agents](https://betterstack.com/community/guides/ai/t3-code/) – Better Stack
- [Orca: A Unified Workspace for Managing AI Coding Agents](https://betterstack.com/community/guides/ai/orca-ai/) – Better Stack, Oct 2026
- [Orca repository](https://github.com/stablyai/orca) – stablyai/orca
- [Token Tracker README](https://raw.githubusercontent.com/mm7894215/TokenTracker/HEAD/README.md)
- [Tokscale repository](https://github.com/junhoyeo/tokscale)
- [Paperclip adapters overview](https://docs.paperclip.ing/reference/adapters/overview) – Paperclip docs
- [CLIProxyAPI on pkg.go.dev](https://pkg.go.dev/github.com/router-for-me/CLIProxyAPI/v6@v6.1.7) – MIT, OpenAI/Gemini/Claude-compatible endpoints
- [Proxmox VE 9.1 Uses OCI Images for LXC Containers](https://heise.de/-11086586) – heise online
- [Userspace networking mode (for containers)](https://tailscale.com/docs/concepts/userspace-networking) – Tailscale docs
- [Paperclip deployment modes](https://docs.paperclip.ing/deploy/deployment-modes) – Paperclip docs
- [T3 Code server options](https://www.mintlify.com/pingdotgg/t3code/configuration/server-options) – T3 Code docs (Mintlify)
- [tokentracker-cli](https://socket.dev/npm/package/tokentracker-cli/overview/0.83.8) – npm package overview
- [hermes-agent on PyPI](https://pypi.org/project/hermes-agent) – Hermes Agent, Nous Research
- ["Vibe Hacking": Abusing Developer Trust in Cursor and VS Code Remote Development](https://blog.calif.io/p/vibe-hacking-abusing-developer-trust) – Calif; quotes Microsoft's Remote-SSH security note
- [WSLC Architecture deep dive](https://devblogs.microsoft.com/commandline/wslc-architecture-deep-dive/) – Microsoft Command Line blog, 29 Sep 2026 (sessions, virtual machines, volumes)
- [Linux Container](https://pve.proxmox.com/wiki/Linux_Container) – Proxmox VE wiki (application containers from OCI images are a technology preview)
- [Signing container images](https://docs.redhat.com/en/documentation/red_hat_enterprise_linux/9/html/building_running_and_managing_containers/assembly_signing-container-images_building-running-and-managing-containers) – Red Hat documentation (sigstore signatures in Podman)
- [Anthropic clarifies ban on third-party tool access to Claude](https://www.theregister.com/2026/02/20/anthropic_clarifies_ban_third_party_claude_access/) – The Register, 20 Feb 2026
- [Using your Claude or ChatGPT plan in coding tools: what's allowed](https://dbggr.dev/articles/claude-chatgpt-subscription-coding-tools/) – Dbggr (OpenAI and Anthropic terms compared)
- [Google limits Antigravity bans to the coding tool, spells out banned agent setups](https://www.infoworld.com/article/4255695/google-limits-antigravity-bans-to-the-coding-tool-spells-out-banned-agent-setups.html) – InfoWorld, 2 Dec 2026
- [code-server](https://github.com/coder/code-server) – Coder (browser editor)
- [podman-network-create](https://docs.podman.io/en/latest/markdown/podman-network-create.1.html) – Podman documentation (internal networks, DNS on internal networks)
- [Podman issue 27315](https://github.com/containers/podman/issues/27315) – internal network on rootless Podman; DNS forwarding disabled there
- [WSL source, release 3.0.5](https://github.com/microsoft/WSL/tree/3.0.5/src/windows) – `wslc network create --internal`, repeated `--network`, session runtime
- [WSL container settings](https://learn.microsoft.com/en-us/windows/wsl/wsl-container-settings) – Microsoft Learn (default session, loopback binding, host name)
- [Proxmox VE API viewer](https://pve.proxmox.com/pve-docs/api-viewer/) – no command execution for LXC; permissions for networks and template upload
- [Proxmox VE user management](https://pve.proxmox.com/pve-docs/chapter-pveum.html) and [SDN](https://pve.proxmox.com/pve-docs/chapter-pvesdn.html) – permissions for creating and using networks
- [Execute command in node with API](https://forum.proxmox.com/threads/execute-command-in-node-with-api.112290/) – Proxmox forum (staff: use SSH to run commands in a container)
