# prompt-jail

AI coding agents, such as Claude Code or Codex CLI, run commands, install packages and change files with the full rights of the developer who starts them. A faulty or manipulated agent can therefore delete files outside its project or find and send out keys and tokens.

prompt-jail runs agents in sandboxes. A sandbox isolates an agent: the agent sees only the files, network addresses and secrets you opened for it. Everything else is closed by default. prompt-jail creates and manages sandboxes with the same commands on Linux, on Windows and on Proxmox VE, a server system that runs containers and virtual machines. You need no container knowledge to use it. The [glossary](CONTEXT.md) defines "sandbox" and the other words the project uses.

> **Status: early development.** The `prompt-jail` CLI and its alias `pjail` show help and version information. The `backend list` command shows backend capabilities and readiness. The `agent list --available` and `module list` commands list entries from the [catalogue](docs/catalogue.md). The default source build has an empty catalogue, so both lists are empty. The `definition preview` command shows what a module, an agent or a tool would install. The `doctor` and `setup` commands are available and have no prerequisite checks to run in this version. This version cannot create a sandbox. The repository contains the interface for backend adapters.
>
> The [helper](docs/helper.md) supervises services in the agent container. The [gateway](#the-gateway) controls which hosts an agent may reach and provides [inbound access](#inbound-access) to tool web interfaces and user-facing SSH. Both programs can be started by hand. Automatic startup is planned. The [concept document](docs/concept/prompt-jail-initial-concept.md) describes what the project is building.

## Build

You need [Go](https://go.dev/dl/) 1.27.5 or later and nothing else. The first build downloads the libraries prompt-jail uses, so it needs a network connection. Run this in the root of the repository:

```sh
go build -o bin/ ./cmd/...
ln -s prompt-jail bin/pjail
```

The first line writes `prompt-jail`, the command-line interface, and `prompt-jail-gateway`, the gateway, to the `bin` folder, including on 32-bit Linux (`386` and `arm`). On Linux `amd64` and `arm64` it also writes `prompt-jail-helper`. A sandbox will start the helper automatically. You can [try it by hand](docs/helper.md#try-it-by-hand) today.

For the Linux release build with [Tailscale access](#tailscale-access), use the tagged build command in that section in place of the first line.

The second line creates `pjail`, an alias for `prompt-jail`: a symbolic link in the same folder that points to the program. The link holds the bare name `prompt-jail`, because a link looks for its target from its own folder. Create the link once; it stays valid when you build again.

This source build uses an empty signed catalogue and makes no catalogue requests. You can [try a verified download locally with Go](docs/catalogue-build.md#try-a-download-with-go) or [build a configured CLI](docs/catalogue-build.md#sign-a-catalogue-and-build-the-cli) with your own catalogue.

`prompt-jail` and `pjail` start the same program, so every command works with either. Under both names the program calls itself `prompt-jail` in help, version and error messages.

```sh
bin/prompt-jail --version
bin/pjail --version
```

Both print the same line, for example `prompt-jail v0.0.0-20261209231424-22efe6b25fdc`. `bin/prompt-jail-gateway --version` and, on Linux `amd64` and `arm64`, `bin/prompt-jail-helper --version` print the same version under their own names. The programs are built and released together. Where the version comes from depends on the build:

| Build | Version |
| --- | --- |
| In a Git clone of the repository | Taken from the commit it was built from: `v0.0.0`, because no release exists yet, then the date and time of the commit (UTC), then the beginning of the commit's ID. It ends in `+dirty` when the clone has uncommitted changes, new files that Git does not ignore included. |
| Without Git information, for example from a source archive or with `go run` | `dev` |
| A release | The release version, stamped in when the release is built. |

The examples below, the help and the error messages write `prompt-jail` or `pjail`. In your clone, type `bin/prompt-jail` or `bin/pjail` instead, or add the `bin` folder to your `PATH`.

## Use

```sh
# Show what prompt-jail can do, with examples
prompt-jail help

# Show the help of one command
prompt-jail help version

# Show each backend with its capabilities
prompt-jail backend list
```

A backend is a technology that runs sandboxes. prompt-jail knows three: Podman on Linux, WSL Containers on Windows 11 and LXC containers on a Proxmox VE server. Backends differ in what they can do. A capability is something a backend can do. Readiness tells you whether your workstation meets a backend's prerequisites. Here is the list on Linux.

```console
$ prompt-jail backend list
BACKEND  DESCRIPTION                            SHARED-FOLDERS  READINESS
podman   Podman on Linux                        yes             unknown
wslc     WSL Containers on Windows 11           yes             unknown
proxmox  LXC containers on a Proxmox VE server  no              unknown

This version has no prerequisite checks, so readiness is unknown.
For manual checks, run "prompt-jail backend list --help".

Capabilities:
  shared-folders  Can share a folder from your workstation with a sandbox.

"prompt-jail setup --backend podman" cannot run checks in this version.
```

Your workstation is the machine you run prompt-jail on. A Proxmox VE server is another machine, so it cannot share a folder from your workstation.

Readiness is `unknown` if a check reports ERROR or the backend has no checks of its own, even if a shared prerequisite is missing. Otherwise it is `needs setup` if any prerequisite is missing or outdated, and `ready` if every shared and backend check passes. In JSON, the `readiness` field uses `unknown`, `needs_setup` or `ready`. The list exits 0 for all three results.

When no backend is ready, the last line in text mode points to `setup` for the default backend on your operating system, or to `prompt-jail doctor` if there is no default. If no checks apply, the last line tells you that the command cannot run checks. When only shared checks apply, the list also points to manual checks. Use `prompt-jail backend list --help` to find the vendor documentation for each backend.

Compare your operating system, software versions and settings with the vendor's requirements. See [Podman installation](https://podman.io/docs/installation), [WSL Containers](https://learn.microsoft.com/en-us/windows/wsl/wsl-container) or [Proxmox VE hardware requirements](https://www.proxmox.com/en/products/proxmox-virtual-environment/requirements).

`doctor` checks the programs and system settings that backends need, including workstation requirements they share. It exits with code 0 when it can determine the status of each prerequisite, including when a prerequisite is missing or outdated.

`setup` shows the proposed fixes, asks for confirmation in the terminal, and rechecks the prerequisites after attempting fixes unless interrupted. It defaults to Podman on Linux and WSL Containers on Windows. Use `--backend` to choose a backend explicitly.

Use `--dry-run` to preview fixes without applying them. When applying fixes interactively, wait for the question before answering. Setup discards earlier input. If your terminal cannot discard input, review the dry run before using `--yes` to apply the plan.

Ctrl-C during the initial checks or confirmation stops setup before it applies any fixes. During an automatic fix, Ctrl-C asks it to stop. Setup skips later automatic fixes and reports each step's outcome without checking again. If a recheck is already running, setup discards its partial results.

An interrupted fix may have made changes or left an installer running. Wait for any installer to finish, then run `prompt-jail setup --backend <name> --dry-run` to see what remains. Replace `<name>` with the backend you were setting up.

The examples below exit with code 1 in this early version because prerequisite checks are unavailable.

```sh
# Check the workstation and all backends
prompt-jail doctor

# Preview the fixes for Podman on Linux
prompt-jail setup --backend podman --dry-run
```

A definition is a YAML file that describes a module, an agent or a tool you can install into a sandbox. To try `definition preview`, save the example from the [definition guide](docs/definitions.md) as `team-tools.yaml`.

```sh
# Show what a definition installs, without installing anything
prompt-jail definition preview team-tools.yaml
```

The catalogue holds the definitions of available components. List its agents or modules with:

```sh
prompt-jail agent list --available
prompt-jail module list
```

Both commands show the catalogue version and source. Add `--offline` to read the embedded baseline, the signed copy in the binary. The [catalogue guide](docs/catalogue.md) explains how to identify your build, read the JSON output and [troubleshoot downloads](docs/catalogue.md#troubleshooting-downloads).

Every command follows the same rules:

| Rule | What it means |
| --- | --- |
| `--dry-run` | The command shows what it would do and changes nothing. A command that only reads, such as `version`, prints the same with and without it. |
| `--output json` | For scripts, success and failure both print one JSON object on one line on stdout and leave stderr empty. The default is plain text (`--output text`). |
| Options starting with `-test.` | The CLI rejects arguments such as `-test.v` anywhere before the `--` separator so a copied or mistyped option cannot go unnoticed. For a file whose name starts with `-test.`, prefix it with `./` or use the separator, as in `prompt-jail definition preview -- -test.yaml`. |
| Help with examples | `prompt-jail help [command]` and `prompt-jail [command] --help` show what a command does, examples and its options. Help is always plain text. |
| Warnings | In text mode, a successful command can warn on stderr. In JSON mode, catalogue lists signal automatic fallback with `"fallback":true` on stdout. |
| Errors | In text mode, errors and failure reports go to stderr and stdout stays empty. An error explains what went wrong and names a command that can fix it when one is available. An invalid command line points to the relevant help. JSON failures include an `error` object alongside any report fields, with a stable `code`, a `message` and a `details` array of strings (empty if none). See `prompt-jail --help` for all codes. |
| Ctrl-C | Press Ctrl-C to stop the command. In JSON mode, the error code is `interrupted`. Press Ctrl-C again to force an immediate exit, which can leave output empty or incomplete in either mode. SIGTERM works the same way, as does Ctrl-Break on Windows. Closing the Windows console, signing out or shutting down can send SIGTERM. Windows may end the process before it reports the interruption. |
| Exit codes | `0` means success and `1` means failure. `2` means the command line was not understood and nothing ran. Ctrl-C (SIGINT) gives `130`. On Windows, Ctrl-Break also gives `130`. SIGTERM gives `143`. If two signals arrive, the first determines the exit code. |

In these examples, `version` succeeds with exit code 0, `doctor` reports `no_checks` and exits 1, and the mistyped `versio` exits 2.

```console
$ pjail version --output json
{"version":"v0.0.0-20261209231424-22efe6b25fdc"}

$ prompt-jail doctor --backend podman --output json
{"error":{"code":"no_checks","message":"this version has no prerequisite checks for podman","details":[]}}

$ prompt-jail versio
prompt-jail: unknown command "versio" (did you mean "version"?)
Run "prompt-jail --help" for usage.
```

### Setup output for scripts

In text mode, a successful dry run prints the plan on stdout. If a check reports ERROR, the plan goes to stderr. When applying fixes, setup writes the plan and any prompt to stderr.

With `--output json`, setup never prompts. Without `--dry-run` or `--yes`, it exits 1 with `confirmation_required` before running checks. This version has no prerequisite checks, so either option gives `no_checks` and exit 1. There is no plan to preview or apply.

When checks are available, pass `--dry-run` to preview the plan or `--yes` to apply it. Both include the plan in the final report. An automatic fix is also called a repair. If one fails, setup returns `repair_failed` and exits 1.

If you interrupt a dry run or the initial checks, the JSON object contains only `error`. Once setup starts applying fixes, an interrupt leaves `shared` and `checks` as `null` because no final results are available. Look in `error.details` for errors from automatic fixes or restart warnings.

| Setup report field | Meaning |
| --- | --- |
| `backend`, `backend_checks_available` | The selected backend and whether it has checks of its own. If the flag is false, only shared workstation checks ran. |
| `plan` | Each step names the `check` and `fix` and sets `shared`, `automatic`, `requires_admin` and `requires_restart`. Automatic steps include a `source`. |
| `plan[].outcome` | When automatic fixes run, each step records `applied`, `manual`, `failed`, `interrupted` or `skipped`. An interrupted fix may have made changes. |
| `check_errors` | Initial checks that reported an error, if any. Each has the same fields as a doctor check and a `shared` flag. |
| `shared`, `checks` | Outside a dry run, the final workstation and backend results. Each has `name`, `reason`, `fix` and a `status` of `ok`, `missing`, `outdated` or `error`. |
| `restart_required` | An applied fix needs a restart. Checks waiting for that restart have `restart_pending` set to true. After an interrupt, read `error.details` even if `restart_required` is false. |

## The gateway

A sandbox runs two containers. The agent runs in the agent container, and its network traffic goes through the gateway beside it. The gateway container runs `prompt-jail-gateway`. For now, running that program directly is the only way to start it. Startup through the `prompt-jail` CLI is planned.

The gateway handles egress (the agent container's outbound traffic) and [inbound access](#inbound-access) from the workstation. In the default `allowlist` mode, it uses an allow-list of host names such as `api.example.com`, read from a file at startup. It also allows configured TCP forwards and workstation services.

| The agent container | What the gateway does |
| --- | --- |
| Asks for the address of a host name (a DNS query) | For a permitted name, it answers with its own address, so that the connection comes to the gateway. For every other name, it answers that the name does not exist. The gateway answers DNS queries locally. |
| Opens an encrypted connection (TLS, which HTTPS uses) | It reads the host name at the start of the handshake. When the network mode permits the connection, the gateway dials port 443 of that host and passes every byte through. A refused name receives an `unrecognized_name` TLS alert before closing. A malformed handshake, ECH, or failure to reach the destination closes the connection silently. |
| Sends a plain HTTP request | It reads the host name in the request's `Host` header and dials port 80 when the network mode permits the connection. When the gateway refuses it, the HTTP response explains why. |
| Connects to a dedicated TCP port | The gateway forwards the byte stream to that port's configured destination. |

The gateway never decrypts TLS. It needs no TLS private key or server certificate for egress. Traffic encrypted between the agent container and an allowed host stays unreadable to the gateway.

For egress, the gateway serves only DNS, named TLS, plain HTTP and TCP on configured dedicated ports.

### Try it out

Write an allow-list, one host name per line, and start the gateway on your workstation, the machine you work on. Ports below 1024, such as the usual 53, 443 and 80, need special rights on most systems, so this example uses others. It writes the allow-list into the `bin` folder, which Git ignores; a new file elsewhere in the clone would make the next build call its version `+dirty`.

```sh
printf 'example.com\n' > bin/allow-list.txt
bin/prompt-jail-gateway --listen 127.0.0.1 --allow-list bin/allow-list.txt \
    --dns-port 1053 --tls-port 8443 --http-port 8080
```

The gateway prints what it allows and where it listens, and runs until you stop it with Ctrl+C. In this example it prints nothing for the connections it forwards or refuses.

```text
Allowing 1 host name.
Listening for DNS on 127.0.0.1:1053
Listening for TLS on 127.0.0.1:8443
Listening for HTTP on 127.0.0.1:8080
```

From a second terminal, send the same requests an agent container would make. To ask the gateway for addresses, use `dig`, a tool for DNS queries that comes with the BIND DNS software. If you do not have it, continue with the `curl` examples.

```sh
dig @127.0.0.1 -p 1053 example.com
dig @127.0.0.1 -p 1053 example.org
```

For `example.com`, which is on the allow-list, the answer is the gateway's own address, `127.0.0.1`. For `example.org`, which is not, the status of the answer is `NXDOMAIN`: this name does not exist.

Then open connections with `curl`. `--connect-to` makes `curl` connect to the gateway, as the DNS answer would in a sandbox. `--noproxy '*'` makes `curl` connect directly even if your shell sets a proxy. A host that is not on the allow-list is refused, over TLS and over plain HTTP:

```console
$ curl --noproxy '*' --connect-to example.org:443:127.0.0.1:8443 https://example.org/
curl: (35) TLS connect error: error:0A000458:SSL routines::tlsv1 unrecognized name

$ curl --noproxy '*' --connect-to example.org:80:127.0.0.1:8080 http://example.org/
prompt-jail: the host "example.org" is not on the allow-list of this sandbox.
```

The wording of the first error depends on your version of `curl`. If you see a TLS version error or a connection reset, check that HTTPS goes to port 8443 and plain HTTP goes to port 8080.

Use a host name in the HTTPS URL. With the gateway's IP address in the URL, `curl` sends no TLS server name and the gateway closes the connection.

A host on the allow-list is reached. This command contacts `example.com` on the internet through the gateway and prints its page:

```sh
curl --noproxy '*' --connect-to example.com:443:127.0.0.1:8443 https://example.com/
```

When the gateway cannot reach an allowed host, it gives a reason in the HTTP response and closes a TLS connection without a reason. For more detail after a TLS failure, send a plain HTTP request for the same host: `curl --noproxy '*' --connect-to example.com:80:127.0.0.1:8080 http://example.com/`. Both requests look up the same name. The time limit includes the lookup and the connection attempts. The HTTP request uses the host's port 80, while TLS uses port 443.

`bin/prompt-jail-gateway --help` lists the options.

### What the allow-list holds

- **Whole host names.** `example.com` allows that host alone, not `www.example.com`. There are no wildcards.
- **Names, not addresses.** An address such as `192.0.2.1` cannot be on the list.
- **No ports or paths.** Each entry grants access to the whole host over TLS on port 443 and plain HTTP on port 80. For any other destination port, configure a TCP forward with `--forward`.
- **Reserved names.** The gateway reserves `workstation.internal` and its subdomains, along with `host.containers.internal`, `gateway.containers.internal`, `host.docker.internal` and `gateway.docker.internal`. A line with any of these names prevents startup. Configure a workstation service to grant access to one workstation port.
- **Loopback names.** `localhost` and its subdomains refer to loopback. The gateway rejects them in allow-list files, as TCP forward destinations and in egress requests.
- **One name per line.** Upper and lower case make no difference. Empty lines and lines that start with `#` are skipped, so a comment goes on a line of its own.

The gateway reads the allow-list once, when it starts. If a line holds no host name, the gateway does not start, and names the line and what is wrong with it.

### Network modes and dedicated TCP ports

Set `--network-mode` at startup. In `none` mode the gateway also keeps [inbound access](#inbound-access) closed, even after a reload.

| Mode | Outbound access |
| --- | --- |
| `allowlist` (default) | HTTP and TLS to listed host names, plus configured TCP forwards and workstation services. |
| `none` | DNS says the name does not exist (NXDOMAIN). HTTP, TLS, TCP forwards and workstation services are blocked. |
| `full` | HTTP and TLS to public addresses by host name. Allow-list entries can also grant access to non-public addresses. Configured TCP forwards and workstation services are available. Permitted outbound attempts are audited. TLS still refuses ECH and GREASE ECH, so Chrome and Chromium need the [ECH browser policy](#egress-limits). |

In `full`, DNS answers valid host names with the gateway's address, except for loopback names and the reserved aliases listed above. Names under `workstation.internal` resolve only for configured workstation services. When an agent connects by name, the gateway looks up the destination and checks the address before dialing. Unlisted names need a public destination. The gateway filters out private and special-use ranges, known IPv6 transition ranges and Azure's WireServer platform address. It limits public IPv6 destinations to the global unicast range `2000::/3`. Add a name to the file passed to `--allow-list` to grant HTTP or TLS access to a destination outside the automatic public-address filter. Connect to configured TCP forwards on their dedicated ports. [IANA IPv6 address space](https://www.iana.org/assignments/ipv6-address-space) · [Azure WireServer](https://learn.microsoft.com/en-us/azure/virtual-network/what-is-ip-address-168-63-129-16)

If HTTPS to an unlisted name closes without an alert after an audit event appears, the name may have no permitted public address. The event records the attempt. Send a plain HTTP request to the same name through the gateway to see any destination refusal. For HTTP or TLS to a trusted non-public destination, add its name to the allow-list file and restart the gateway.

For example, stop any earlier gateway using these ports, then start this one in `full` mode and send an HTTPS request from a second terminal. The gateway prints an event such as `{"event":"egress","host":"example.com","at":"2026-12-11T12:00:00.123Z"}` on stderr.

```sh
bin/prompt-jail-gateway --listen 127.0.0.1 --network-mode full \
    --dns-port 1053 --tls-port 8443 --http-port 8080
curl --noproxy '*' --connect-to example.com:443:127.0.0.1:8443 https://example.com/
```

In `full` mode without `--audit-events`, the gateway writes outbound audit events to stderr. Each event contains a host name and a UTC timestamp. The gateway writes it before any lookup or dial. For a workstation service, it records the service's internal name. Without `--audit-events`, `allowlist` produces no events. The `none` mode produces no outbound events.

In `allowlist` or `full`, use `--audit-events /path/to/egress.jsonl` to append events to a regular file. The gateway needs read access to check the final byte and write access to append. Creating a new file also requires write access to its directory. Give each gateway its own file.

On Unix except AIX, the gateway holds an exclusive advisory lock until it closes the file. If another gateway holds the lock, startup fails immediately. Use a filesystem that supports `flock`. On AIX and non-Unix systems, including Windows, the gateway skips locking. On every platform, keep other programs from writing to the file while the gateway runs.

At startup the gateway refuses a nonempty file that lacks a final newline, so a new event cannot join an incomplete record. Move an incomplete file aside before restarting.

If an append fails or would take the file above 16 MiB, the gateway closes its listeners and exits with code 1. The gateway waits up to one second to report the error on stderr. If stderr is blocked, the message may be lost. On Unix, a closed pipe can instead terminate the gateway with `SIGPIPE`. Move a full file aside before restarting.

In `full` mode without `--audit-events`, keep reading stderr. In this configuration the gateway limits every write to stderr, including diagnostics, to one second.

- If a write fails or times out, later writes through the same gateway writer fail immediately. Pausing terminal output can cause a timeout.
- If an audit event write fails or times out, the gateway stops forwarding, closes its listeners and exits with code 1. On Unix, a closed pipe can instead terminate the gateway with `SIGPIPE`.
- A blocked stderr cannot carry a shutdown message. If the reader resumes, a timed-out event may still appear. It records a connection attempt that the gateway refused. Restart with a working stderr reader or choose an audit file.

Refused names and collection into the workstation's audit log are tracked in [issue #14](https://github.com/grauzone-labs/prompt-jail/issues/14).

#### TCP forward

`--forward 15432=db.example:5432` makes `db.example` resolve to the gateway. The agent connects to `db.example:15432` and reaches port 5432 on the destination. The gateway chooses the destination by the dedicated port the client connects to. If a client uses a fixed port, use that port on the gateway too, for example `--forward 5432=db.example:5432`. Use a DNS host name as the destination. Choose a gateway port distinct from DNS, TLS, HTTP and every other dedicated port. Add the bare name to the allow-list to enable HTTP or TLS through the standard listeners in `allowlist`, or to grant those protocols access to a non-public address in `full`.

To try a TCP forward by hand, stop any earlier gateway listening on these ports, then start this one from the first terminal. From a second terminal, check the DNS answer and send an HTTP request through the dedicated port.

```sh
bin/prompt-jail-gateway --listen 127.0.0.1 --forward 18080=example.com:80 \
    --dns-port 1053 --tls-port 8443 --http-port 8080
dig @127.0.0.1 -p 1053 example.com
curl --noproxy '*' -i --connect-to example.com:80:127.0.0.1:18080 http://example.com/
```

Startup shows `Listening for TCP forward on 127.0.0.1:18080 -> example.com:80`. The DNS answer is `127.0.0.1`, and the HTTP status line comes from the destination. If `dig` is unavailable, you can still run the `curl` command, which connects directly to the gateway. If the connection closes or resets without a reply, check that the gateway can resolve the destination and reach its port. A TCP forward to `localhost` is rejected at startup.

#### Workstation service

`--workstation-service model=192.0.2.7:11434` gives the agent access to `model.workstation.internal:11434`. Replace `192.0.2.7` with the workstation's address as seen from the gateway. This needs a gateway running on another machine or in a separate network namespace, such as a gateway container. When the gateway runs directly on the workstation, as in the examples above, it refuses loopback and its own interface addresses. In a rootless Podman container using pasta's default workstation mapping, use `--workstation-service model=169.254.1.2:11434`. This explicit grant can use the IPv4 link-local mapping because the gateway dials the pinned address and port without resolving a name. [Podman network options](https://docs.podman.io/en/latest/markdown/podman-run.1.html)

The gateway listens on the service's own port. That port must be free on every `--listen` address and different from the DNS, TLS and HTTP ports, which default to 53, 443 and 80. If they clash in a manual setup, run the workstation service on a different port or use `--dns-port`, `--tls-port` or `--http-port` to change the gateway port that clashes. Run `dig @GATEWAY_ADDRESS model.workstation.internal`, replacing `GATEWAY_ADDRESS` with the gateway's address. If you changed the DNS port, pass it to `dig` with `-p`. Then use the service's normal client to connect to `model.workstation.internal:11434`. The gateway reserves names under `workstation.internal` for configured workstation services. HTTP and TLS forwarding and TCP forwards cannot reach a configured workstation address. Whether you configure IPv4 or an IPv6 form that embeds it, the gateway reserves the IPv4 address and all these forms together: IPv4-mapped, IPv4-translated, IPv4-compatible, NAT64 (`64:ff9b::/96`) and 6to4. The backend network must isolate other translation prefixes.

If the connection closes without a response, check that the gateway can reach the configured address and port. With a direct address, check that the service listens on that address. With a pasta mapping such as `169.254.1.2`, check the workstation address the mapping reaches. By default pasta uses the workstation's global address, so a service that listens only on `127.0.0.1` needs a listener on that workstation address for this mapping. [pasta address mapping](https://passt.top/builds/latest/web/passt.1.html#options-map-guest-addr)

On one machine, run `go test ./internal/gateway -run '^TestWorkstationServiceUsesOnlyItsNamedPort$' -v` to verify the gateway with a local fake workstation service. The test checks the DNS alias, the dedicated byte stream and the refusal to forward to the workstation through the HTTP listener.

TCP forwards and workstation services send bytes to a destination fixed at startup. All dedicated ports share one connection limit, so a busy TCP forward can make a connection to a workstation service wait. These listeners pass TLS bytes through unchanged, so ECH does not affect the choice of destination.

### Egress limits

- **It sees the host name a connection begins with, and nothing after it.** A later request on the same connection, or the encrypted request inside a TLS connection, can ask the reached host for the content of another host. On a host that serves many names, such as a content-delivery network, that stays possible. Allow only hosts you trust.
- **The gateway refuses Encrypted Client Hello (ECH).** ECH can hide the host name the client wants. If the first TLS message carries the `encrypted_client_hello` extension, the gateway closes the connection even if the visible name is allowed. Some browsers send a look-alike called GREASE ECH even when they have no encrypted name to send. The gateway cannot reliably tell the two apart and closes both. Its DNS answers carry no ECH configuration.

  An ECH refusal closes TLS without an alert. If HTTPS fails in the browser while plain HTTP or another TLS client works for the same host, check the browser's ECH setting.

  For Google Chrome on Linux, including the full browser running headless, put `{"EncryptedClientHelloEnabled": false}` in a JSON file in `/etc/opt/chrome/policies/managed/` inside the agent container and restart Chrome. For Chromium use `/etc/chromium/policies/managed/`, and for Chrome for Testing use `/etc/opt/chrome_for_testing/policies/managed/`. If your browser cannot use the policy, use a client that sends neither ECH nor GREASE ECH. [Chrome policy](https://chromeenterprise.google/policies/encrypted-client-hello-enabled/) · [Linux policy directories](https://chromium.googlesource.com/chromium/src/+/HEAD/docs/enterprise/policies.md#policy-sources)
- **The host's DNS server chooses its addresses.** Whoever controls DNS for an allow-list entry or TCP forward destination can point the name at a private machine on your network. When dialing by host name, the gateway skips its own addresses, loopback, link-local, multicast and unspecified addresses. It checks its current interface addresses before dialing and again before forwarding. If it cannot read them, it refuses to forward. In `full` mode an unlisted name must lead to a permitted public address. If a network supplies only known IPv6 translation addresses for IPv4 destinations, those destinations need explicit grants even in `full`. Isolating the workstation and other sandboxes, including when a network uses its own translation prefixes, requires the network that the backend will build. That integration is tracked in [issue #20](https://github.com/grauzone-labs/prompt-jail/issues/20) and [issue #27](https://github.com/grauzone-labs/prompt-jail/issues/27).
- **Forwarding requires a host on another machine.** The gateway refuses connections to its own addresses, including when an allowed name resolves to one of them.
- **DNS isolation depends on the network blocking forged sender addresses.** The gateway sends an answer to the address the query claims as its sender. Because the answer repeats the question, a forged address can send that question outside the sandbox. The DNS isolation for client queries relies on the surrounding network stopping that traffic. In `full`, host names from permitted connection attempts can still reach the gateway's upstream resolver. [ADR 0002](docs/adr/0002-dns-steered-egress-filtered-by-host-name.md)

### Inbound access

In `allowlist` or `full` mode, start `prompt-jail-gateway` with `--access-config <file>` to serve tool web interfaces and optionally relay user-facing SSH. In `none` mode the gateway skips the file at startup and on `SIGHUP`. Restart in `allowlist` or `full` mode to open inbound access.

Inbound requests and user-facing SSH connections produce no `egress` events. The gateway does not log individual tool HTTP requests. [ADR 0010](docs/adr/0010-audit-log-from-two-sources.md#inbound-access) assigns user-facing SSH connections their own runtime events in [issue #14](https://github.com/grauzone-labs/prompt-jail/issues/14). An egress audit failure stops the whole gateway, including inbound access.

Keep reading stdout and stderr. With `--access-config`, the gateway waits at most one second per write to either stream, starting with the egress announcements. If it cannot print those startup lines, it exits with code 1. This limit also keeps a blocked reader from stalling shutdown during a reload. After a timeout, later writes to that stream fail immediately. A diagnostic or the workstation listener announcement can be lost. If the Tailscale announcement fails, the gateway stops before serving the tailnet listener. If stderr carries audit events, a failed event write stops the gateway.

Inbound access requires Unix file permissions and uses `SIGHUP` for reloads. On Windows, omit `--access-config` to run egress.

The configuration is a JSON object in a regular file accessible only by its owner. In a sandbox, put the file on a memory-backed file system (tmpfs) mounted only into the gateway container. The backend must keep the workstation listener unreachable from the agent container and publish it on the workstation's loopback address (`127.0.0.1` or `::1`). The gateway also rejects connections directly from the configured agent container IP.

```json
{
  "listen": "10.89.1.2:7000",
  "agent_container": "10.89.0.3",
  "token": "<replace with a random per-sandbox access token>",
  "routes": {"editor.sandbox.localhost": 8080},
  "user_facing_ssh_port": 22,
  "user_facing_ssh": false
}
```

| Field | When it can change | Value |
| --- | --- | --- |
| `listen` | When the workstation listener opens | The IP address and port of the workstation listener. The tailnet listener uses the same port on its own address. |
| `agent_container` | When the workstation listener opens | The agent container's IP address on its internal network. |
| `user_facing_ssh_port` | When the workstation listener opens | The user-facing SSH server port on the agent container. Omit it if the sandbox will never enable user-facing SSH. |
| `token` | Reload | The per-sandbox access token for inbound requests. |
| `routes` | Reload | A map from each tool's `.localhost` host name to its service port in the agent container. Use a new name to change the destination. |
| `user_facing_ssh` | Reload | Whether the user-facing SSH relay is enabled. Defaults to `false`. |

Each complete access configuration requires `listen`, `agent_container` and `token`. Keep the following addresses and ports separate.

- Use different IP addresses for `listen` and `agent_container`. Both must be distinct from every `--listen` address and every reserved workstation service address.
- Choose a `listen` port different from all gateway DNS, TLS, HTTP, TCP forward and workstation service ports. With port 0 the gateway selects an available port outside that set.
- In the agent container, reserve `user_facing_ssh_port` for user-facing SSH even when the relay is off. Tool routes use other ports. Agent container ports are independent of gateway listener ports.

While the workstation listener is open, repeat the same values for `listen`, `agent_container` and `user_facing_ssh_port` on every reload. Restart the gateway to change those settings.

Generate a different token per sandbox using at least 32 random bytes encoded as unpadded base64url. The gateway accepts 32 to 256 base64url characters.

Open a configured tool's host name on the published port. Enter `prompt-jail` as the HTTP Basic username and the token as the password when the browser prompts. Other HTTP clients can send the same credentials directly. Every request needs the token, including on an existing HTTP connection.

The gateway removes `Authorization` and `Proxy-Authorization` before forwarding and replaces the tool's cache policy with `Cache-Control: no-store`. It issues the Basic challenge itself and suppresses authentication challenges from the tool. A tool can use its own session cookies for authentication.

Route names must end in `.localhost`. They match exactly, ignoring case and a trailing dot. A request to a `.localhost` name with no configured route gets 404 after authentication. Requests to other names get 400 before any sign-in challenge. Each tool's service must listen on the agent container's internal address. Use a distinct host name for each sandbox, such as `editor.<sandbox-name>.localhost`. Browsers can share cookies across ports that use the same host name.

#### Try inbound access directly on Linux

This example uses Python 3, OpenSSL, curl and jq. Use separate loopback addresses for egress, access and the service. In one terminal, start a sample service that serves only a disposable directory.

```sh
demo_site=$(mktemp -d)
printf 'Editor demo\n' > "$demo_site/index.html"
python3 -m http.server 8080 --bind 127.0.0.3 --directory "$demo_site"
```

In a second terminal, create an owner-only access configuration and start the gateway in the background. Keep the printed path for the next terminal.

```sh
demo_access=$(mktemp -d)
(
  umask 077
  token=$(openssl rand -base64 32 | tr '+/' '-_' | tr -d '=')
  cat > "$demo_access/access.json" <<EOF
{"listen":"127.0.0.1:7000","agent_container":"127.0.0.3",
 "token":"$token","routes":{"editor.sandbox.localhost":8080}}
EOF
)
printf 'Demo access file: %s\n' "$demo_access/access.json"
bin/prompt-jail-gateway --listen 127.0.0.4 --dns-port 0 --tls-port 0 \
  --http-port 0 --access-config "$demo_access/access.json" &
gateway_pid=$!
```

Startup prints `Allowing 0 host names.` and the egress listener addresses with their assigned ports. In this example, the last line gives the workstation listener address.

```text
Listening for access on 127.0.0.1:7000
```

In a third terminal, open the private access configuration at the printed path and read its `token` field. The first request returns 401. Enter the demo token when the second request prompts for a password. It returns `Editor demo`. You can also open `http://editor.sandbox.localhost:7000/` directly in a browser and enter `prompt-jail` and the token at the login prompt.

```sh
curl --noproxy '*' -i http://editor.sandbox.localhost:7000/
curl --noproxy '*' -i \
  --user prompt-jail http://editor.sandbox.localhost:7000/
```

In the second terminal, replace the route and reload the running gateway. The temporary file is readable only by its owner and is moved over the old file before the signal is sent.

```sh
(
  umask 077
  jq '.routes = {"editor-next.sandbox.localhost": 8080}' \
    "$demo_access/access.json" > "$demo_access/access.next" &&
  mv "$demo_access/access.next" "$demo_access/access.json" &&
  kill -HUP "$gateway_pid"
)
```

In the third terminal, use the same token for both requests. After the reload, the old address returns 404 and the new address returns `Editor demo` with status 200. If the gateway is still applying the update, retry the requests.

```sh
curl --noproxy '*' -i --user prompt-jail http://editor.sandbox.localhost:7000/
curl --noproxy '*' -i --user prompt-jail http://editor-next.sandbox.localhost:7000/
```

In the second terminal, run `kill -TERM "$gateway_pid"` and `wait "$gateway_pid"`, then remove the private access configuration with `rm -r -- "$demo_access"`. In the first terminal, stop the sample service with Ctrl+C and run `rm -r -- "$demo_site"`.

#### Tailscale access

A tailnet is a private Tailscale network. To reach the same tools and user-facing SSH from another device on yours, enable Tailscale in the Linux gateway. It is off by default. The gateway joins as a temporary device, without a system Tailscale daemon, exit node, subnet routing or public Tailscale Funnel. Only the gateway joins. Its embedded network stack supplies no interface or dialer to the agent container.

Use the Linux release build below. The two build tags exclude Tailscale's file-backed logging and automatic router port mapping. An untagged development build refuses `--tailscale` in modes that allow access. The gateway needs a writable memory-backed file system (tmpfs) at `/dev/shm`, trusted CA certificates, and outbound connectivity to Tailscale. Leave the sandbox's allow-list unchanged. The gateway contacts Tailscale directly. Adding Tailscale hosts to the allow-list would grant the agent container access to them.

```sh
CGO_ENABLED=0 go build -tags ts_omit_logtail,ts_omit_portmapper -o bin/ ./cmd/...
```

Use the private access file described above. Keep the existing workstation listener private. The backend must still isolate its address from the agent container and publish only to loopback. With `--tailscale`, the gateway reserves `100.64.0.0/10` and `fd7a:115c:a1e0::/48` for the tailnet. Choose other addresses for `--listen`, inbound access and workstation services. Even explicit allow-list entries and TCP forwards cannot dial these ranges.

Use a short-lived, single-use Tailscale auth key for a temporary device (select **Ephemeral**). OAuth client secrets are unsupported. If your tailnet requires device approval, use a pre-approved key where your policy allows it or arrange for approval within one minute. Limit access to the gateway port in your tailnet policy. The Tailscale auth key enrolls the gateway. The embedded library can hold it in memory for the lifetime of the process. The separate access token in the private file signs you in to the gateway.

To try this without containers, follow [Try inbound access directly on Linux](#try-inbound-access-directly-on-linux) through creation of the access file. In the second terminal, replace the gateway startup and `gateway_pid` lines with the command below. Leave the sample service running and skip the route change. This example uses systemd's password prompt to avoid echoing the key.

**Have the key ready before you start.** The gateway reads one key from a pipe on standard input before opening any ports. You have 10 seconds from the start of that read to answer the prompt and let the pipe close. Use printable ASCII without spaces. The 4096-byte limit includes an optional final newline (LF only). Keep the key out of command arguments, environment variables, files and logs.

```sh
systemd-ask-password 'Tailscale auth key' | bin/prompt-jail-gateway \
  --listen 127.0.0.4 --dns-port 0 --tls-port 0 --http-port 0 \
  --access-config "$demo_access/access.json" --tailscale
```

In network mode `none`, the gateway skips both the key and the access file and never joins.

The gateway waits for the entire announcement to reach stdout before serving the tailnet listener. If that write fails or exceeds one second, the gateway closes its listeners and exits with code 1. Disregard any announcement that arrives late during shutdown. On Unix a closed pipe can instead terminate it with `SIGPIPE`. Restart with a fresh Tailscale auth key.

Wait for `Listening for Tailscale access on`. The gateway prints its Tailscale address, port and a fresh device name beginning with `prompt-jail-`. Use the name to find this gateway in the device list. On another device connected to your tailnet, replace `100.80.20.10` below with the printed address. Keep the brackets around an IPv6 address, for example `[fd7a:115c:a1e0::1]`. If you chose a different port, replace all three occurrences of `7000`. The example uses curl to connect to the gateway while preserving the configured tool name in the HTTP request. Enter the sandbox access token at curl's password prompt. The demo returns `Editor demo`.

```sh
curl --noproxy '*' --user prompt-jail \
  --connect-to editor.sandbox.localhost:7000:100.80.20.10:7000 \
  http://editor.sandbox.localhost:7000/
```

**Open the demo in a browser**

A browser resolves `.localhost` to its own device. Forward a loopback port on that device to the gateway. On a Linux device with systemd's socket tools, run the following in a terminal. Replace `100.80.20.10:7000` with the printed address and port, including brackets for IPv6. Keep the listening address on `127.0.0.1`.

```sh
systemd-socket-activate -l 127.0.0.1:7000 \
  /usr/lib/systemd/systemd-socket-proxyd 100.80.20.10:7000
```

Open `http://editor.sandbox.localhost:7000/` and sign in as `prompt-jail` with the access token. If the local port is busy, change it in both the listening address and the browser URL. Stop the forwarder with Ctrl+C when finished.

For user-facing SSH, use the printed address and port as the HTTP proxy for the CONNECT client described below.

To finish the demo, stop the gateway with Ctrl+C in the second terminal and remove its file with `rm -r -- "$demo_access"`. Stop the sample service with Ctrl+C in the first terminal and run `rm -r -- "$demo_site"`.

**Connection limits and privacy**

Both listeners use the same authentication and live policy. Each allows up to 512 connections. The gateway drops the Tailscale peer address from the reverse proxy's `X-Forwarded-For` header.

**Enrollment and recovery**

Enrollment starts once the workstation listener opens and has a one-minute deadline. An invalid access file delays enrollment until a successful reload. The Tailscale auth key can expire while you correct the file.

If enrollment fails, the workstation listener and egress continue. The gateway distinguishes a working directory problem, an enrollment timeout, another enrollment failure and a listener failure. It suppresses library error details to protect the key. Check the tmpfs mount, connectivity, key validity and device approval as indicated. Restart with a fresh Tailscale auth key to retry enrollment or recover a stopped tailnet listener.

If the workstation listener stops, the tailnet listener closes too. A reload can reopen only the workstation listener. The gateway reminds you that restoring Tailscale access requires a fresh key. Restart without `--tailscale` to disable Tailscale access.

#### User-facing SSH

User-facing SSH uses the same published port. OpenSSH can use a `ProxyCommand` client that speaks HTTP CONNECT. The client always sends `CONNECT prompt-jail-ssh:22` over HTTP/1.x, using that exact case-sensitive authority regardless of the configured target port. It supplies the same Basic credentials in `Proxy-Authorization`. A missing or invalid token yields a `407 Proxy Authentication Required` challenge. OpenSSH's user-facing SSH configuration is part of the [user-facing SSH commands](https://github.com/grauzone-labs/prompt-jail/issues/32).

The gateway returns `200 Connection Established` when the relay is enabled and its target is reachable. A valid token with the relay disabled gets 404. An unreachable target gets 502. Set `user_facing_ssh_port` to the port of the user-facing SSH server, which authenticates the connecting user. Keep the [helper's management endpoint](docs/helper.md#the-management-endpoint) on a separate port.

#### Changing the access configuration

To add or remove a route, rotate the token, or switch user-facing SSH on or off, write a new mode-0600 file in the same directory and move it over the old file. Send the gateway `SIGHUP` after startup prints the egress listeners. A successful reload is silent when the workstation listener is already open. Rejected updates leave the last access policy in effect and print a diagnostic. In route names, diagnostics mask runs of 32 or more letters, digits, hyphens or underscores as `<possible access token>`. This can hide long labels even when they contain no token. Removing a route closes its active requests, including upgrades. Rotating the token closes all active requests, including user-facing SSH tunnels. Disabling user-facing SSH closes its tunnels.

To move a tool to a different port, remove its old route and add a fresh host name for the new port in the same file. Each gateway process remembers the first agent container IP address and port for each host name, ignoring case and a trailing dot. It rejects the whole update if a name changes destination, even after route removal or token rotation. You can restore the same name at its original destination. The process remembers up to 4096 distinct names and refuses additional names without forgetting earlier ones.

If you reopen a failed workstation listener with a different `agent_container` IP address in the same process, use fresh names for routes to the new address. The workstation listener stays closed if the replacement file includes a name bound to the old address. Removed names that are absent from the file do not prevent reopening.

Give a different service a fresh host name, even if it takes over the same IP address and port. The gateway cannot detect that replacement, whether it happens while the gateway runs or across a restart. A new gateway process starts with no remembered names. Reuse an old name only for the same service in the same sandbox.

Reloading or restarting does not clear browser data. Tool authors should use host-only cookies because cookies scoped to a parent domain can reach sibling tool names.

In `allowlist` and `full` modes, a missing or invalid access file leaves egress running, including any dedicated ports. If the workstation listener fails, the tailnet listener closes too and egress stays available. Supply a valid file and send `SIGHUP` to open the workstation listener. The gateway prints `Listening for access on …` when it opens. The first successful load can start Tailscale enrollment.

A reload cannot restore a stopped tailnet listener. Restart the gateway with a fresh Tailscale auth key to restore Tailscale access.

This file-and-signal interface is available for running the gateway directly. How each backend delivers updates is part of backend integration.

#### Browser and local access limits

The workstation listener uses plain HTTP on the published loopback port. For remote use, carry that port inside an encrypted tunnel and keep the browser URL on `http://`. An HTTPS front end needs its own origin handling. The gateway refuses cross-origin and same-site browser requests identified by `Origin` or `Sec-Fetch-Site`, including requests between two tool host names. Clicking a tool link on another web page can return 403. Open the tool directly by entering its address in your browser or using a bookmark. The gateway requires `.localhost` route names so browsers that treat them as trustworthy can send fetch metadata over HTTP. Use a browser that sends these headers. [Secure Contexts](https://www.w3.org/TR/secure-contexts/#is-origin-trustworthy) · [Fetch Metadata](https://www.w3.org/TR/fetch-metadata/#sec-fetch-site-header)

Tools serve content from the agent container. The gateway removes the tool's browser reporting headers (`Reporting-Endpoints`, `Report-To`, `NEL` and `Content-Security-Policy-Report-Only`) and the `report-uri` and `report-to` directives from its [Content Security Policy](https://www.w3.org/TR/CSP3/). This keeps the tool's restrictions in place without letting it choose where the browser sends reports through those headers. The gateway drops Early Hints and adds its own Content Security Policy that limits resource loads, WebSockets and form submissions to the tool's origin, with allowances for embedded data, blob URLs for tool resources and inline or dynamically evaluated scripts. Tools that load assets from a CDN need to serve those assets from their own origin.

The gateway refuses service worker script requests with 403 when it sees `Service-Worker` or `Sec-Fetch-Dest: serviceworker`. Its [worker policy](https://developer.mozilla.org/en-US/docs/Web/HTTP/Reference/Headers/Content-Security-Policy/worker-src) allows dedicated and shared workers only from `blob:` URLs. Browsers that enforce this policy block `data:` workers and even same-origin worker scripts such as `new Worker('/worker.js')`. Tools that require these workers or service workers may lose features. The gateway still allows ordinary page scripts and WebSockets from the tool's own origin.

A service worker already registered on the tool's origin can answer requests even after route removal, token rotation or gateway shutdown. An earlier build or another server on the workstation could have registered that worker under the same scheme, host name and port. If a registration might already exist, use a fresh tool host name or close the tool's tabs and clear that site's data, including service workers, in the browser before opening the tool.

Browser navigation uses the workstation's network outside the sandbox's allow-list. WebRTC and DNS prefetch can also use that network in browsers that ignore the gateway's WebRTC and DNS-prefetch controls. [Content Security Policy](https://www.w3.org/TR/CSP3/#directive-webrtc) · [DNS prefetch control](https://secure-headers-project.owasp.org/response-headers/)

A local program can temporarily exhaust all 512 inbound connection slots. Each request has a 10-second deadline for its headers, and the gateway closes refused requests without waiting for the rest of their bodies. Repeated connection attempts can still keep the listener busy. Once the gateway has sent a request to a tool, the tool has 10 seconds to send its response headers. A timeout returns 502.

## Test

```sh
go mod download
go test ./...
```

The first line fills the local module cache, including dependencies used only by the Windows build. The suite can then run with Go and loopback networking on machines without a container runtime or an internet connection.

The tests in `test/e2e` build the CLI and gateway into a temporary folder and build the helper there on Linux `amd64` and `arm64`. They create the `pjail` link there and run the programs as subprocesses. They check output and exit codes, keep the `backend list`, catalogue and definition guide examples in sync with the commands, and exercise gateway startup, shutdown, DNS answers, and connection refusals. They also cover inbound authentication, live route updates and the user-facing SSH tunnel.

The catalogue tests in `test/e2e` also build a CLI with a signed baseline and a catalogue server on loopback. They check both list commands, rejection of changed content, refusal to send proxy credentials over plaintext and use of the baseline when the server is unreachable. See [Testing catalogue publication](#testing-catalogue-publication). The tests in `internal/catalogue` check the signed baseline, the bytes and digest of each entry, and how catalogue downloads handle proxy failures.

The tests in `internal/cli` use test commands to cover CLI rules such as dry runs of commands that change state and the behaviour of nested commands. They exercise `doctor` and `setup` with example prerequisite checks, including checks that use temporary folders. Some preview tests construct definitions that the parser would reject and check that the preview escapes their values.

The tests in `internal/definition` check the parser and schema with their own definitions.

The tests in and below `internal/backend` need none of the real backends. They run the contract suite, the rules every backend must keep, against a backend that lives in memory. They also run the suite against backends that each break one rule, to show that it finds the breach. The suite checks what a backend does and reports through the interface. In the temporary folders it asks the backend to share, it also compares directory entries, file contents and the file modes reported by Go. That a sandbox is in fact isolated is for later tests to show, which look from inside a sandbox.

The tests in `internal/gateway` send DNS queries, TLS handshakes and HTTP requests to a gateway listening on loopback with ports chosen by the system. The DNS and forwarding tests use local fakes to record lookups and connection attempts. A loopback DNS server also exercises the gateway's default resolver.

The tests in `internal/gateway/access` check the workstation listener, resource limits, HTTP proxy and user-facing SSH relay against local fakes.

Most tests in `internal/helper` start the helper as a separate process with small test programs as its services. Some run the helper's code inside an isolated test process so they can control when a check finishes or when the helper reads a child's exit status. A few tests in `test/e2e` run the built helper. Run the [helper tests](docs/helper.md#tests) on Linux `amd64` or `arm64` as your ordinary user. They need no backend such as Podman. One waits 10 seconds, and `go test -short ./...` skips it.

Three tests in `internal/gateway` are fuzz tests of the code that reads what an agent container sends. `go test` runs them with a fixed set of inputs. `go test -fuzz FuzzClientHello ./internal/gateway`, and the same with `FuzzRequestHead` and `FuzzDNSQuery`, let Go search for new inputs that break it, until you stop it with Ctrl+C.

Two fuzz tests in `internal/gateway/access` cover requests from the workstation. Run `go test -run '^$' -fuzz '^FuzzAccessRequestTarget$' ./internal/gateway/access` for request targets, or replace `FuzzAccessRequestTarget` with `FuzzAccessBrowserOrigin` for browser origins.

Go reuses the result of an earlier run when nothing has changed, and marks it `(cached)`. The tests in `test/e2e` register every file of the repository with Go, so after a change `go test` runs them again instead of reusing the result. One test checks exactly that by running `go test` itself, which takes about two seconds; `go test -short ./...` skips it.

Every pull request runs `go vet ./...` and `go test -count=1 ./...` on a Linux runner hosted by GitHub; see [.github/workflows/ci.yml](.github/workflows/ci.yml). `-count=1` makes Go run every test, whatever it has cached.

### Test terminal input and Ctrl-C on Linux

The [terminal test](internal/cli/terminal_linux_test.go) checks that typing `y` before the question cannot approve a fix. It also checks that setup refuses if it cannot clear pending input. The test uses a Linux pseudo-terminal. If `/dev/ptmx` cannot be opened, the test skips itself unless `CI` is true (for example, `CI=true` or `CI=1`) or `GITHUB_ACTIONS=true`. In those environments, a missing terminal fails the test.

```sh
go test -count=1 -v -run '^TestSetupDiscardsInputBeforeAsking$' ./internal/cli
```

To try Ctrl-C yourself, run these commands from the repository root in an interactive shell. The [test binary](internal/cli/interrupt_unix_test.go) runs setup with a fake repair that makes no changes. Go test binaries accept `-test.run` to select a test. The regular CLI rejects it. Press Ctrl-C each time the repair asks. Both runs should exit with code 130.

```sh
tmp=$(mktemp -d)
go test -c -o "$tmp/cli.test" ./internal/cli
PROMPT_JAIL_INTERRUPT_TEST=manual-setup-text "$tmp/cli.test" -test.run='^TestInterrupt$'
echo "Exit code $?"
PROMPT_JAIL_INTERRUPT_TEST=manual-setup-twice-text "$tmp/cli.test" -test.run='^TestInterrupt$'
echo "Exit code $?"
```

The first run reports an applied fix, an interrupted fix and a skipped fix. The second asks for another Ctrl-C while the repair is stopping. It exits immediately with a warning that a fix may be incomplete. After both runs, use `rm "$tmp/cli.test"` and `rmdir "$tmp"` in the same shell to remove the test binary and its temporary directory.

### Testing catalogue publication

The Linux end-to-end test runs the [publication check](docs/catalogue-build.md#check-the-download) against a local HTTPS server. It needs Bash, `sha256sum` and jq. A missing tool fails the test on GitHub Actions, when `CI=true` or when `PROMPT_JAIL_TEST_REQUIRE_PUBLICATION` is nonempty. Otherwise the test skips if a tool is missing.

To require the test locally on Linux and see each result, run

```sh
PROMPT_JAIL_TEST_REQUIRE_PUBLICATION=1 go test -count=1 -v -run '^TestCataloguePublicationRequiresExactDownload$' ./test/e2e
```

## Layout

| Path | Content |
| --- | --- |
| `cmd/prompt-jail` | The program of the command-line interface; it only starts it. Its alias `pjail` is a link to it, not a program of its own. |
| `cmd/prompt-jail-gateway` | The gateway program's command line, startup and access policy reload. |
| `cmd/prompt-jail-helper` | The helper program, built for Linux `amd64` and `arm64`. It only starts the helper. |
| `internal/backend` | The backend interface: what prompt-jail asks of a technology that runs sandboxes, and the capabilities a backend declares. Its package comment in `backend.go` describes the interface and lists the steps to add an adapter, the code that drives one backend. |
| `internal/backend/backendtest` | The contract suite: the rules of the backend interface as tests that every adapter must pass. |
| `internal/backend/fake` | A backend that lives in memory, for tests. It is not part of the program. |
| `internal/catalogue` | Fetches and verifies the catalogue and supplies the definitions and the files they name. |
| `internal/cli` | The command-line interface: commands, options, help, output and errors. Its package comment in `cli.go` lists the rules and the steps to add a command. |
| `internal/commandline` | Exit codes and command-line diagnostics shared by `prompt-jail` and `prompt-jail-gateway`. |
| `internal/definition` | Definitions: reads one from YAML, checks it against the schema and derives the hosts it needs. |
| `internal/gateway` | Gateway DNS, network modes, HTTP and TLS forwarding, dedicated TCP ports and outbound audit events. See its package comment in `doc.go`. |
| `internal/gateway/access` | Inbound access: the token-gated HTTP reverse proxy and opt-in user-facing SSH tunnel. |
| `internal/gateway/hostname` | Host name validation and normalization shared by inbound access and egress. |
| `internal/gateway/relay` | Stream copying shared by egress and user-facing SSH. |
| `internal/helper` | The helper: it supervises services, acts as the first process of the agent container and serves the management endpoint. |
| `internal/terminal` | Escaping for text shown in a terminal. |
| `internal/version` | The version of the running build. |
| `test/e2e` | End-to-end tests of the built programs and of the alias. |
| `CONTEXT.md` | The glossary: the words the project uses for its parts. |
| `docs/adr` | Architecture decision records. |
| `docs/catalogue.md` | List components and troubleshoot downloads. |
| `docs/catalogue-build.md` | Sign a catalogue, replace the embedded baseline for source builds and build a configured CLI. |
| `docs/concept` | The concept document. |
| `docs/definitions.md` | The format of a definition and its preview. |
| `docs/helper.md` | What the helper does, its files and requests, and how to try it by hand. |

## Licence

[Apache 2.0](LICENSE)
