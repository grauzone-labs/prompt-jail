# prompt-jail

AI coding agents, such as Claude Code or Codex CLI, run commands, install packages and change files with the full rights of the developer who starts them. A faulty or manipulated agent can therefore delete files outside its project or find and send out keys and tokens.

prompt-jail runs agents in sandboxes. A sandbox isolates an agent: the agent sees only the files, network addresses and secrets you opened for it. Everything else is closed by default. prompt-jail creates and manages sandboxes with the same commands on Linux, on Windows and on Proxmox VE, a server system that runs containers and virtual machines. You need no container knowledge to use it. The [glossary](CONTEXT.md) defines "sandbox" and the other words the project uses.

> **Status: early development.** This repository holds the skeleton of the command-line interface: the `prompt-jail` program, its short alias `pjail`, and the rules every later command follows. The program has two commands, `help` and `version`. No command creates a sandbox yet. The [concept document](docs/concept/prompt-jail-initial-concept.md) describes what the project is building.

## Build

You need [Go](https://go.dev/dl/) 1.27.5 or later and nothing else. The first build downloads the libraries prompt-jail uses, so it needs a network connection. Run this in the root of the repository:

```sh
go build -o bin/ ./cmd/...
ln -s prompt-jail bin/pjail
```

The first line writes one program, `prompt-jail`, to the `bin` folder. The second line creates `pjail`, an alias for it: a symbolic link in the same folder that points to the program. The link holds the bare name `prompt-jail`, because a link looks for its target from its own folder. Create the link once; it stays valid when you build again.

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
```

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

All tests are Go tests and need nothing but Go. The tests in `test/e2e` build the program into a temporary folder, create the `pjail` link there and run both names the way a user does: they check the exit code and what the program prints. They leave your `bin` folder alone. The tests in `internal/cli` cover the rules that no command of the program can show yet, with made-up commands: above all what a dry run does to a command that changes something and how a command with commands of its own behaves.

Go reuses the result of an earlier run when nothing has changed, and marks it `(cached)`. The tests in `test/e2e` register every file of the repository with Go, so after a change `go test` runs them again instead of reusing the result. One test checks exactly that by running `go test` itself, which takes about two seconds; `go test -short ./...` skips it.

Every pull request runs `go vet ./...` and `go test -count=1 ./...` on a Linux runner hosted by GitHub; see [.github/workflows/ci.yml](.github/workflows/ci.yml). `-count=1` makes Go run every test, whatever it has cached.

## Layout

| Path | Content |
| --- | --- |
| `cmd/prompt-jail` | The one program. It only starts the command-line interface. Its alias `pjail` is a link to it, not a program of its own. |
| `internal/cli` | The command-line interface: commands, options, help, output and errors. Its package comment in `cli.go` lists the rules and the steps to add a command. |
| `internal/version` | The version of the running build. |
| `test/e2e` | End-to-end tests of the built program and its alias. |
| `CONTEXT.md` | The glossary: the words the project uses for its parts. |
| `docs/adr` | Architecture decision records. |
| `docs/concept` | The concept document. |

## Licence

[Apache 2.0](LICENSE)
