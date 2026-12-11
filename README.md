# prompt-jail

AI coding agents, such as Claude Code or Codex CLI, run commands, install packages and change files with the full rights of the developer who starts them. A faulty or manipulated agent can therefore delete files outside its project or find and send out keys and tokens.

prompt-jail runs agents in sandboxes. A sandbox isolates an agent: the agent sees only the files, network addresses and secrets you opened for it. Everything else is closed by default. prompt-jail creates and manages sandboxes with the same commands on Linux, on Windows and on Proxmox VE, a server system that runs containers and virtual machines. You need no container knowledge to use it. The [glossary](CONTEXT.md) defines "sandbox" and the other words the project uses.

> **Status: early development.** This repository holds the skeleton of the command-line interface: the `prompt-jail` program, its short alias `pjail`, and the rules every later command follows. It also holds the backend interface, which every technology that runs sandboxes will be driven through. The program can show its help, its version and, with `backend list`, the backends it knows. No command creates a sandbox yet. The [concept document](docs/concept/prompt-jail-initial-concept.md) describes what the project is building.
>
> The [helper](docs/helper.md) is the program that will run in each sandbox's agent container. Nothing starts it yet.

## Build

You need [Go](https://go.dev/dl/) 1.27.5 or later and nothing else. The first build downloads the libraries prompt-jail uses, so it needs a network connection. Run this in the root of the repository:

```sh
go build -o bin/ ./cmd/...
ln -s prompt-jail bin/pjail
```

The first line writes the program `prompt-jail` to the `bin` folder. A Linux build for `amd64` or `arm64` also writes `prompt-jail-helper` there. The sandbox will start the helper automatically. You can [try it by hand](docs/helper.md#try-it-by-hand) today. The second line creates `pjail`, an alias for `prompt-jail`: a symbolic link in the same folder that points to the program. The link holds the bare name `prompt-jail`, because a link looks for its target from its own folder. Create the link once; it stays valid when you build again.

`prompt-jail` and `pjail` start the same program, so every command works with either. Under both names the program calls itself `prompt-jail` in help, version and error messages.

```sh
bin/prompt-jail --version
bin/pjail --version
```

Both print the same line, for example `prompt-jail v0.0.0-20261209231424-22efe6b25fdc`. Where the version comes from depends on the build:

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

A backend is a technology that runs sandboxes. prompt-jail knows three: Podman on Linux, WSL Containers on Windows 11 and LXC containers on a Proxmox VE server. Backends differ in what they can do. A capability is something a backend can do, and `backend list` shows which backend has which:

```console
$ prompt-jail backend list
BACKEND  DESCRIPTION                            SHARED-FOLDERS
podman   Podman on Linux                        yes
wslc     WSL Containers on Windows 11           yes
proxmox  LXC containers on a Proxmox VE server  no

Capabilities:
  shared-folders  Can share a folder from your workstation with a sandbox.

This early version of prompt-jail cannot create a sandbox on any backend yet.
The list does not say which backends you can use from your workstation.
```

Your workstation is the machine you run prompt-jail on. A Proxmox VE server is another machine, so it cannot share a folder from your workstation.

Every command follows the same rules:

| Rule | What it means |
| --- | --- |
| `--dry-run` | The command shows what it would do and changes nothing. A command that only reads, such as `version`, prints the same with and without it. |
| `--output json` | The command prints its result as one JSON object on one line, for scripts. Without the option, or with `--output text`, the result is plain text. |
| Help with examples | `prompt-jail help [command]` and `prompt-jail [command] --help` show what a command does, examples and its options. Help is always plain text. |
| Errors | An error message goes to stderr, says what went wrong and, where a command fixes the problem, names that command. When the command line was not understood, that is the help that applies. An error message is always plain text, and stdout stays empty. |
| Exit codes | `0`: the command succeeded. `1`: the command failed. `2`: the command line was not understood, and nothing ran. |

For example:

```console
$ pjail version --output json
{"version":"v0.0.0-20261209231424-22efe6b25fdc"}

$ prompt-jail versio
prompt-jail: unknown command "versio" (did you mean "version"?)
Run "prompt-jail --help" for usage.
```

## Test

```sh
go test ./...
```

All tests are Go tests and need nothing but Go. The first run also needs a network connection: one test lists what the program is built from on Windows, and for that Go downloads one more library, which only the Windows build uses. The tests in `test/e2e` build the program into a temporary folder, create the `pjail` link there and run both names the way a user does: they check the exit code and what the program prints. They leave your `bin` folder alone. The tests in `internal/cli` cover, with made-up commands, the rules that the commands of the program cannot show yet. For example, they show how a dry run affects a command that changes state. The program has no such command yet. They also show how a command with commands of its own behaves; `backend` is the only such command of the program, and the tests in `test/e2e` cover it as well.

The tests in and below `internal/backend` need none of the real backends. They run the contract suite, the rules every backend must keep, against a backend that lives in memory. They also run the suite against backends that each break one rule, to show that it finds the breach. The suite checks what a backend does and reports through the interface. In the temporary folders it asks the backend to share, it also compares directory entries, file contents and the file modes reported by Go. That a sandbox is in fact isolated is for later tests to show, which look from inside a sandbox.

The tests in `internal/helper` start the helper as a process of its own, with small test programs as its services, and a few tests in `test/e2e` run the built helper. Run the [helper tests](docs/helper.md#tests) on Linux `amd64` or `arm64` as your ordinary user. They need no backend such as Podman. One waits 10 seconds, and `go test -short ./...` skips it.

Go reuses the result of an earlier run when nothing has changed, and marks it `(cached)`. The tests in `test/e2e` register every file of the repository with Go, so after a change `go test` runs them again instead of reusing the result. One test checks exactly that by running `go test` itself, which takes about two seconds; `go test -short ./...` skips it.

Every pull request runs `go vet ./...` and `go test -count=1 ./...` on a Linux runner hosted by GitHub; see [.github/workflows/ci.yml](.github/workflows/ci.yml). `-count=1` makes Go run every test, whatever it has cached.

## Layout

| Path | Content |
| --- | --- |
| `cmd/prompt-jail` | The `prompt-jail` program. It only starts the command-line interface. Its alias `pjail` is a link to it, not a program of its own. |
| `cmd/prompt-jail-helper` | The helper program, built for Linux `amd64` and `arm64`. It only starts the helper. |
| `internal/cli` | The command-line interface: commands, options, help, output and errors. Its package comment in `cli.go` lists the rules and the steps to add a command. |
| `internal/backend` | The backend interface: what prompt-jail asks of a technology that runs sandboxes, and the capabilities a backend declares. Its package comment in `backend.go` describes the interface and lists the steps to add an adapter, the code that drives one backend. |
| `internal/backend/backendtest` | The contract suite: the rules of the backend interface as tests that every adapter must pass. |
| `internal/backend/fake` | A backend that lives in memory, for tests. It is not part of the program. |
| `internal/helper` | The helper: it supervises services, acts as the first process of the agent container and serves the management endpoint. |
| `internal/version` | The version of the running build. |
| `test/e2e` | End-to-end tests of the built programs and the alias `pjail`. |
| `CONTEXT.md` | The glossary: the words the project uses for its parts. |
| `docs/adr` | Architecture decision records. |
| `docs/concept` | The concept document. |
| `docs/helper.md` | What the helper does, its files and requests, and how to try it by hand. |

## Licence

[Apache 2.0](LICENSE)
