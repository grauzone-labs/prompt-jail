# Definitions

A definition describes one component: a piece of software that prompt-jail can install into a sandbox. A component is one of three kinds:

- a **module**: a ready-made set of software for one kind of work, such as `python` or `postgresql`
- an **agent**: an AI coding agent, such as Claude Code or Codex CLI
- a **tool**: a program that manages or analyses the work of agents

A definition is a YAML file. It lists the steps that install the component, the services the component runs, and the hosts the component needs. A host is a server on the network, given by its name, such as `pypi.org`. The [glossary](../CONTEXT.md) defines "sandbox", "component" and the other words the project uses.

A definition is not `sandbox.yaml`, the file that describes a whole sandbox. That file names the components a sandbox gets; a definition says what one of those components is made of.

The fields of a typed step show what it installs. This lets prompt-jail preview the installation and refuse incomplete steps, such as a download without a checksum. Installing a package can run installation code supplied by that package. A free-form `run` step shows the commands it will run. The decision is recorded in [ADR 0019](adr/0019-definitions-are-declarative-yaml-with-typed-steps.md).

The format of a definition, with its fields and their rules, is called its schema. This page describes schema version 1.

> **Status.** This version of prompt-jail reads a definition, checks it and shows what it installs, with `prompt-jail definition preview`. It does not install anything from a definition yet. Where this page says what happens when steps run or when a component is installed, it describes how the installing commands will treat a definition; they are not part of this version. Until the first release of prompt-jail, schema 1 itself can still change. From that release on, the rule under [Schema version](#schema-version) holds.

## Example

A definition lives in a folder of its own, together with the files it names. The [catalogue document](catalogue-build.md#catalogue-document) includes the definition and those files under one signature. This is `team-tools.yaml`, the definition of a made-up module:

```yaml
schema: 1
kind: module
name: team-tools
version: "1.4.0"
description: The command-line tools of our team

steps:
  - packages:
      - name: python3
        version: "3.12.3-0ubuntu2"
      - name: jq
        version: "1.7.1-3build1"
  - download:
      url: https://downloads.example.com/uv/0.4.18/uv
      sha256: 5f2c1a9e3b7d4c6f8a0e1d2c3b4a59687f6e5d4c3b2a190817263544536271f0
      to: /usr/local/bin/uv
      mode: "0755"
  - npm:
      package: "@example/lint"
      version: "2.1.5"
      lockfile: package-lock.json
  - pip:
      package: ruff
      version: "0.6.9"
      lockfile: requirements.txt
  - files:
      - from: files/pip.conf
        to: /etc/pip.conf
  - run: |
      curl -fsSL https://get.example.com/install.sh | sh
      rm -rf /var/cache/example

services:
  - name: docs
    command: [/usr/local/bin/docs-server, --title, Team docs]
    user: agent

hosts:
  build:
    - archive.ubuntu.com
    - security.ubuntu.com
    - registry.npmjs.org
    - pypi.org
    - files.pythonhosted.org
    - get.example.com
  runtime:
    - api.example.com
```

Some things in it are there because of YAML, the format of the file, and not because of prompt-jail. [Rules for every value](#rules-for-every-value) says more about the first two:

- Every version and `"0755"` stand in quotes. Without them, YAML reads a value such as `1.10` or `0755` as a number, and `1.10` becomes 1.1. Not every version needs the quotes, but none is harmed by them: quote every version, and you need not think about which.
- `"@example/lint"` stands in quotes, because YAML gives a special meaning to a value that starts with `@`.
- The fields of a step are indented further than the type of the step: `url:` stands two spaces to the right of `download:`.
- `[/usr/local/bin/docs-server, --title, Team docs]` is a list on one line. It means the same as three lines that each start with `- `, as the lists under `hosts` are written. In the form on one line, a comma ends an entry: put an entry that holds a comma in quotes, as in `[/usr/bin/tool, "--list=a,b"]`.

## Preview a definition

`prompt-jail definition preview <file>` shows what a definition installs. The command reads the YAML file and nothing else: it installs nothing, downloads nothing and does not open the files that the definition names.

```console
$ prompt-jail definition preview team-tools.yaml
Module team-tools, version 1.4.0
  Its description: "The command-line tools of our team"

!! Step 6 is a free-form step: it runs commands as they are written, so
!! prompt-jail cannot tell what it installs or changes. Read its commands below
!! before you trust this definition.

Steps, in the order they run:

   1. Install distribution packages, each in exactly this version
        python3 3.12.3-0ubuntu2
        jq 1.7.1-3build1
   2. Download a file and check it against its checksum
        from    https://downloads.example.com/uv/0.4.18/uv
        to      /usr/local/bin/uv (mode 0755)
        sha256  5f2c1a9e3b7d4c6f8a0e1d2c3b4a59687f6e5d4c3b2a190817263544536271f0
   3. Install an npm package and what it needs, as its lockfile lists them
        package   @example/lint 2.1.5
        lockfile  package-lock.json
   4. Install a Python package and what it needs, as its lockfile lists them
        package   ruff 0.6.9
        lockfile  requirements.txt
   5. Place files from the folder of the definition
        files/pip.conf -> /etc/pip.conf (mode 0644)
!! 6. FREE-FORM: run these commands as they are written
!!    1  curl -fsSL https://get.example.com/install.sh | sh
!!    2  rm -rf /var/cache/example

Services, which run in the sandbox as long as the module is installed:

  docs  /usr/local/bin/docs-server --title "Team docs" (as user agent)

Build-time hosts, which the steps may reach while they run:

  archive.ubuntu.com
  downloads.example.com
  files.pythonhosted.org
  get.example.com
  pypi.org
  registry.npmjs.org
  security.ubuntu.com

Runtime hosts, which the sandbox may reach as long as the module is installed:

  api.example.com

!! Review the free-form commands marked above.
```

How to read the preview:

- **The `!!` mark** identifies free-form `run` steps. A `run` step runs commands as written, so prompt-jail cannot tell what it installs or changes. The preview names every free-form step at the top, marks each of its rows, and ends with a reminder to review the commands.
- **The numbers in a free-form step** count the lines of its commands. No row of the preview is wider than 80 columns. When a command line wraps, the next row keeps the `!!` mark and has no line number. The break leaves no character out. If a line breaks before a run of spaces, all those spaces appear at the start of the continued text.
- **Every other row** breaks when its value is too long for 80 columns, as many download addresses are. Continuation rows are indented to set them apart from the start of the entry. To copy the full value, take it from the JSON form, which holds it in one piece.
- **The width of the terminal** must be at least 80 columns. A narrower terminal breaks the rows again, and the rest of a row then stands at the left margin without its `!!`. Widen the terminal, or read the JSON form.
- **Services** have no `!!`, although a service can run any program, a shell with commands included. The preview shows the whole command of a service and the user it runs as. Read them as you read a free-form step. The preview shows arguments in quotes if they contain anything beyond ASCII letters, digits and the characters `-` `_` `.` `/` `=` `:` `@` `+` `,`. These quotes show where the argument starts and ends. Within the quotes, a backslash escapes any `"` or `\` in the argument.
- **Build-time hosts** are the only hosts the steps may reach while they run. The list holds `downloads.example.com` although the definition does not list it under `hosts`: prompt-jail takes the host of every download from its address. See [Hosts](#hosts).
- **Runtime hosts** are the hosts a sandbox may reach from the moment the component is installed in it until the component is removed.
- **The description** stands in quotes because it is what the definition says about itself. prompt-jail does not check it against the steps. A `"` or a `\` in a description is shown with a `\` in front, so that the quotes around it stay the only ones.

A terminal shows letters of scripts that are written from right to left, such as Arabic and Hebrew, in their own direction, and can move digits and punctuation beside them. That holds for the text form and for the JSON form alike, because both print such letters as they are. A program that reads the JSON form gets the characters in their true order. To see that order yourself when the commands of a free-form step hold such letters, print the JSON form with a tool that writes them as escapes, for example `jq -a .`.

### As JSON, for scripts

With `--output json`, the command prints the same content as one JSON object on one line. Here it is laid out over several lines, with two of the six steps:

```json
{
  "schema": 1,
  "kind": "module",
  "name": "team-tools",
  "version": "1.4.0",
  "description": "The command-line tools of our team",
  "steps": [
    {"step": 2, "type": "download", "freeForm": false,
     "details": {"url": "https://downloads.example.com/uv/0.4.18/uv", "host": "downloads.example.com",
                 "sha256": "5f2c1a9e3b7d4c6f8a0e1d2c3b4a59687f6e5d4c3b2a190817263544536271f0",
                 "to": "/usr/local/bin/uv", "mode": "0755"}},
    {"step": 6, "type": "run", "freeForm": true,
     "details": {"command": "curl -fsSL https://get.example.com/install.sh | sh\nrm -rf /var/cache/example\n"}}
  ],
  "freeFormSteps": [6],
  "services": [{"name": "docs", "command": ["/usr/local/bin/docs-server", "--title", "Team docs"], "user": "agent"}],
  "hosts": {
    "build": ["archive.ubuntu.com", "downloads.example.com", "files.pythonhosted.org", "get.example.com", "pypi.org", "registry.npmjs.org", "security.ubuntu.com"],
    "runtime": ["api.example.com"]
  }
}
```

`steps` holds every step in the order the steps run. `step` is the number of the step, `type` its type, `freeForm` says whether it is a free-form step, and `details` holds what the step works on. What `details` holds depends on the type:

| `type` | `details` |
| --- | --- |
| `packages` | `{"packages": [{"name": …, "version": …}, …]}` |
| `download` | `{"url": …, "host": …, "sha256": …, "to": …, "mode": …}` |
| `npm`, `pip` | `{"package": …, "version": …, "lockfile": …}` |
| `files` | `{"files": [{"from": …, "to": …, "mode": …}, …]}` |
| `run` | `{"command": …}`: the commands as one text, with its line breaks |

- `host` is the host of the address in `url`, in lower case. A definition does not write it.
- `mode` is always there. It is `"0644"` when the definition names none.
- `sha256` is in lower case, also when the definition writes capital letters.
- `freeFormSteps` holds the numbers of the free-form steps. It is an empty list when the definition has none, so a script that accepts only definitions without a free-form step checks that this list is empty.
- `hosts.build` and `hosts.runtime` are the build-time and the runtime hosts as prompt-jail derived them, the two lists the text form shows. `hosts.build` therefore holds the hosts of the downloads too, which `hosts.build` in the definition need not list.
- `steps`, `services`, `freeFormSteps` and the two lists of hosts are empty lists, not missing, when there is nothing to show.

### When the file is not a valid definition

The command refuses a file that breaks a rule of this page. This is `broken.yaml`, a file with three problems:

```yaml
schema: 1
kind: module
name: broken
version: 1.10
description: A definition with three problems
licence: MIT
steps:
  - download:
      url: https://downloads.example.com/tool
      to: /usr/local/bin/tool
```

The command exits with code 1. Each problem includes a line number when the command can identify one. In text mode it prints the problems on stderr and leaves stdout empty. With `--output json`, the object on stdout has `error.code` set to `definition_invalid` and lists the problems in `error.details`.

```console
$ prompt-jail definition preview broken.yaml
prompt-jail: "broken.yaml" is not a valid definition (3 problems reported):
  line 4: field "version" must be text. YAML interprets this unquoted value as a number. Write "1.10" with the quotes
  line 6: unknown field "licence" in a definition; its fields are schema, kind, name, version, description, steps, services and hosts
  line 8: a download step needs the field "sha256" with the SHA-256 checksum of the file; a download that cannot be checked is not installed
```

What to know about these messages:

- When a file has more than 20 problems, the command lists the first 20 and counts the rest.
- Errors omit rejected download addresses. A reason can name a single invalid character in the host or give a character's position in the address, counting from 1 after YAML escapes are read. For example, "at position 23" points to the `*` in `https://example.com/uv*`. For an unquoted address on one line, add the reported position minus 1 to the editor column where the address starts. The preview shows an accepted download address in full, including its query.
- A host entry containing `@`, `?` or `#` appears as `[value omitted to protect credentials]`, and the error names the first such separator. Other diagnostics use the same marker for text containing a `?` or `#`, or a colon before an `@`. This applies to field names and YAML tags as well as field values. Use the reported location to find the rejected text in the definition.
- A problem with the `schema` field is reported alone. Put it right first; the command then reports the other problems of the file.
- If the file contains a character YAML cannot read, such as a literal NUL byte, the error gives its line number and Unicode code point when prompt-jail can locate it. For example, `line 5: YAML cannot read the character U+0000. Remove it`. Use your editor's option to show invisible characters or search for the reported code point.
- Replace tabs used for indentation with spaces. Check the reported line and the lines that follow it. The parser can point to the start of a value that spans several lines. If the error also suggests checking the token after a tab, look for a value that needs quotes, such as one that starts with `@` or a backtick.
- For other YAML syntax errors, the error message includes the parser's explanation in parentheses. The parser can report a nearby line or omit the line number. When it names a line, check that line, the line before it and the next few lines. Look for wrong indentation, a missing space after a field's colon as in `name: value`, unclosed quotes or brackets, or a value that needs quotes. If a quote is unclosed, its opening quote can be several lines earlier. See [Rules for every value](#rules-for-every-value).
- A problem with one line of the commands of a `run` step names that line of the file when the commands are written behind `|`, as in `team-tools.yaml` above.

## The fields of a definition

| Field | Required | Value |
| --- | --- | --- |
| `schema` | yes | The version of the schema the definition is written in: the number `1`, without quotes. See [Schema version](#schema-version). |
| `kind` | yes | `module`, `agent` or `tool`. |
| `name` | yes | The name of the component: 1 to 63 lower-case letters, digits and hyphens, with a letter or digit at both ends. |
| `version` | yes | The version of the definition, in quotes. It starts with a letter or digit and holds at most 64 characters drawn from letters, digits and `.` `_` `+` `~` `-`. |
| `description` | yes | One line, at most 200 characters, that says what the component is. It holds single spaces between its words. |
| `steps` | no | The [steps](#steps) that install the component, in the order they run. |
| `services` | no | The [services](#services) the component runs. |
| `hosts` | no | The [hosts](#hosts) the component needs. |

Leave a field that is not required out when the component has nothing for it. A field without a value, such as `steps:` with nothing below it, is refused.

In schema 1, the `kind` changes no rule: a module, an agent and a tool may use the same steps, services and hosts. That may change before the first release. The installing commands will put an agent or a tool into a folder of its own ([ADR 0018](adr/0018-install-time-downloads-in-a-build-container.md)), and the schema may then restrict where the steps of an agent or a tool place files.

## Steps

`steps` is a list. Each entry is one step and has exactly one field: the type of the step. What the step works on is the value of that field, indented further than the type. The steps run in the order they are written.

Five of the six types are typed steps: their fields say what the step installs, and prompt-jail checks them. The sixth, `run`, is the free-form step.

| Type | What the step does | What prompt-jail insists on |
| --- | --- | --- |
| [`packages`](#packages) | Installs packages of the distribution. | An exact version for every package. |
| [`download`](#download) | Downloads one file and places it. | A SHA-256 checksum. |
| [`npm`](#npm-and-pip) | Installs one npm package. | An exact version and a lockfile. |
| [`pip`](#npm-and-pip) | Installs one Python package. | An exact version and a lockfile. |
| [`files`](#files) | Places files from the folder of the definition. | Relative source paths and absolute destination paths, following the [path rules](#paths). |
| [`run`](#run) | Runs commands as they are written. | Commands that a reader can see in full. It is the escape hatch, and the preview highlights it. |

Where a typed step can do the job, use it. A `run` step weakens the preview for everyone who reads the definition after you.

### `packages`

Installs packages of the distribution that sandboxes are built on, Ubuntu. The value is a list with at least one package.

| Field | Required | Value |
| --- | --- | --- |
| `name` | yes | A package name such as `python3` or `g++` has at least two characters drawn from lower-case letters, digits and `+` `.` `-`. It starts with a letter or digit and does not end with `.` or `-`. |
| `version` | yes | The exact version to install, as the distribution writes it and in quotes, such as `"3.12.3-0ubuntu2"` or `"1:2.3-1"`. If the version contains a colon, everything before the first colon is the epoch. Write it as digits for a number up to `2147483647`. The part after the epoch, or the whole version if it has no epoch, starts with a digit, holds letters, digits and the characters `.` `+` `~` `:` `-`, and does not end with `.` `:` or `-`. A range such as `">=3.12"` or a pattern such as `"*"` is refused. |

The part after the last hyphen, if present, is the Debian revision and cannot contain a colon. For example, `"1:2.0:pre-1"` is accepted because the second colon comes before the revision.

The steps reach the servers of the distribution only if you list them under `hosts.build`, the list `build` under `hosts`. On a computer with an Intel or AMD processor, Ubuntu gets its packages from `archive.ubuntu.com` and `security.ubuntu.com`.

prompt-jail does not check that a package or a version exists. Which release of Ubuntu sandboxes are built on, and with it which versions there are, is settled with the base image: the system that every sandbox starts from, before any component is installed. This version of prompt-jail does not have a base image yet.

### `download`

Downloads one file over HTTPS, checks it against its checksum and places it as it is. A checksum is a fingerprint of the content of a file: when a single byte of the file changes, the checksum no longer matches. A file whose checksum differs from the one in the definition is not placed.

| Field | Required | Value |
| --- | --- | --- |
| `url` | yes | The address of the file. It starts with `https://`, names the host by its full name (see [Hosts](#hosts)) and has a path that ends in a file name. A query may follow that path. After decoding escapes, the last path part cannot be empty, `.` or `..`. After the host name the address holds letters, digits, the characters `/` `.` `_` `~` `-` `+` `,` `:` `@` `=` `&` `?` and escapes from `%20` to `%7E`, which stand for printable ASCII characters, including space. An escape for another character, such as `%C3`, is refused, and so are a user name, a password, a port and a part behind `#`. |
| `sha256` | yes | The SHA-256 checksum of the file: 64 characters from `0`-`9` and `a`-`f`. Capital letters are read as the same checksum. `sha256sum <file>` prints it on Linux, `shasum -a 256 <file>` on macOS and `Get-FileHash <file>` in PowerShell on Windows. |
| `to` | yes | The absolute path at which the file is placed. See [Paths](#paths). |
| `mode` | no | The permissions of the placed file, as four digits in quotes. Without the field it is `"0644"`: the owner may write the file, everyone may read it, nobody may run it. Use `"0755"` for a program. See [File permissions](#file-permissions). |

Schema 1 has no step that unpacks an archive. A download places the file it fetched; to unpack one, add a `run` step.

The host of `url` is a build-time host; you need not list it under `hosts.build`. The steps reach no other host, so when the address passes the download on to another host, list that host under `hosts.build`.

### `npm` and `pip`

Install one package from the npm registry or from the Python Package Index, in one exact version. A package usually needs other packages, and those need others. A lockfile is a file, written by the tools of npm or pip, that lists every one of them with its exact version and its checksum. With it, everyone gets the same software.

| Field | Required | Value |
| --- | --- | --- |
| `package` | yes | The name of the package alone, without its version. For npm it holds lower-case letters, digits and the characters `.` `_` `-`, starts with a letter or digit and may have a scope in front, as in `typescript` or `"@scope/name"`. For pip it holds letters, digits and the characters `.` `_` `-`, with a letter or digit at both ends, as in `ruff`. An address or a file in place of a name is refused, and so is a name that ends in `.tgz`, `.tar` or `.tar.gz`. |
| `version` | yes | The exact version in quotes, such as `"5.6.2"` for npm or `"0.6.9"` for pip. Ranges such as `"^5.6.2"` and labels such as `latest` are refused. |
| `lockfile` | yes | The path of the lockfile in the folder of the definition, such as `package-lock.json` or `requirements.txt`. See [Paths](#paths). |

An npm version has at most 256 characters. It starts with three numbers separated by dots. Each number is at most `9007199254740991` and has no leading zeroes. An optional prerelease suffix starts with `-`, and an optional build suffix starts with `+`. If both appear, the prerelease comes first. Each suffix has one or more parts made of letters, digits and hyphens. Dots separate the parts, as in `"1.2.3-beta.1+build.5"`. A prerelease part made only of digits also has no leading zeroes.

A pip version has one or more numeric parts separated by dots. An epoch can come first as digits followed by `!`. The optional suffixes, in order, are `a`, `b` or `rc` followed by digits, `.post` followed by digits, and `.dev` followed by digits. For example, `"1.0rc1"` and `"1.0.post1"` are accepted. Local versions containing `+`, such as `"2.1.0+cu118"`, are refused.

The preview shows the path of the lockfile, not what the lockfile lists. This version of prompt-jail does not open the lockfile, so it does not check that the file exists or what it holds.

List the hosts of the registry, the server that the packages come from, under `hosts.build`: for example `registry.npmjs.org` for npm, and `pypi.org` and `files.pythonhosted.org` for pip.

### `files`

Places files that come with the definition. The value is a list with at least one file.

| Field | Required | Value |
| --- | --- | --- |
| `from` | yes | The path of the file in the folder of the definition, such as `files/pip.conf`. |
| `to` | yes | The absolute path at which the file is placed. |
| `mode` | no | The permissions of the placed file, as four digits in quotes. Without the field it is `"0644"`. See [File permissions](#file-permissions). |

See [Paths](#paths) for how to write `from` and `to`. The preview shows the two paths of every file, not what the file holds.

### `run`

The free-form step: it runs commands as they are written. It exists for installers that no typed step covers. The value is text, one or more lines of shell commands:

```yaml
  - run: |
      curl -fsSL https://get.example.com/install.sh | sh
      rm -rf /var/cache/example
```

Use `|` when the commands span several lines in the file. It tells YAML to keep the line breaks. You can also write a command on one line after `run:`. prompt-jail refuses `>` and other multiline forms that can join source lines.

prompt-jail cannot tell what such a step installs or changes, and it cannot check a download the commands make. It does two things instead: the preview highlights the step, and the commands reach only the build-time hosts. List every host the commands need under `hosts.build`.

The commands can contain letters from any script and follow the [printable text rules](#rules-for-every-value). The preview also relies on these limits:

- A line holds at most 200 characters. End a line with `\` to continue a command on the next line.
- No line ends with a space.
- The commands hold no tab. Indent with spaces.

## Services

A service is a program that keeps running in the sandbox as long as the component is installed, such as a database server or the web interface of a tool. `services` is a list.

| Field | Required | Value |
| --- | --- | --- |
| `name` | yes | The name of the service has 1 to 64 lower-case letters, digits and single hyphens between them, such as `web-ui`. A definition cannot have two services of the same name. |
| `command` | yes | A list: the program as an absolute path (see [Paths](#paths)), then each argument as an entry of its own. An argument is one line of 1 to 200 characters, with single spaces between its words and none at its start or end. No shell reads the command, so `&&`, a pipe and `$VAR` have no special meaning in it. Write an argument that YAML would read as a number in quotes, such as `"8080"`. |
| `user` | yes | The name of the user account the service runs under, such as `postgres`. It starts with a lower-case letter or `_` and holds at most 32 lower-case letters, digits and the characters `_` `-`. |

prompt-jail does not check that the account in `user` exists. An account that the component brings itself is created by one of its steps: installing the PostgreSQL packages, for example, creates the account `postgres`. Which accounts a sandbox has from the start is settled with the base image, the system that every sandbox starts from, which this version of prompt-jail does not have yet; `agent` in the example stands for the account that agents work under.

A service is not a typed step: its command can be any program with any arguments, a shell with commands included. The preview shows the command and the user of every service, and does not highlight them.

## Hosts

A sandbox is closed by default: it reaches only the hosts that someone opened. A definition says which hosts its component needs, in two lists under `hosts`:

| Field | Required | Value |
| --- | --- | --- |
| `build` | no | Hosts the steps need while they run, such as a package registry. |
| `runtime` | no | Hosts the component needs while it is used, such as the server of the company whose AI model an agent talks to. |

From these lists and the steps, prompt-jail derives what may be reached:

- **Build-time hosts:** every host under `hosts.build` and the host of every `download` step. While the steps of a definition run, they may reach these hosts and no others.
- **Runtime hosts:** every host under `hosts.runtime`. From the moment the component is installed in a sandbox until it is removed, the sandbox may reach them: they are on its allow-list, the list of hosts a sandbox may reach. The host of a download is not a runtime host.

The preview shows both lists as prompt-jail derived them: every host once, in lower case, in alphabetical order.

Write a host as its full name and nothing else, such as `api.example.com`. Capital letters are read as lower case. These are refused:

- an address with `https://`, a port or a path, such as `https://pypi.org/simple` or `pypi.org:443`
- a pattern such as `*.example.com`: a definition names every host
- an IP address, in any way of writing it
- a name without a dot, such as `localhost`, and a name that ends in `.localhost`
- a name with characters other than the letters `a` to `z`, digits and hyphens. A name with other letters has a second form in these characters, which starts with `xn--`: `bücher.example` is written `xn--bcher-kva.example`.

A name for private use, such as `registry.corp.internal`, is a full host name like any other.

## Rules for every value

- **Unknown fields are refused**, at every level, with the fields that are known. So is a field that is set twice.
- **Quote text that looks like a number or a boolean.** Write values such as `"3.10"`, `"0755"` and `"1e999"` in quotes when the field calls for text. YAML readers can interpret them as numbers. Some readers also interpret `1:30` as 90 and `yes`, `no`, `on`, `off`, `y` and `n` as true or false, so quote those values too.
- **Some values need quotes to be valid YAML.** Quote text that starts with a character YAML treats specially, such as `@`, `*`, `>`, `&`, `!`, `%` or a pipe. For example, write `"@scope/name"`, `"*"` or `">=3.12"`. Quote a value that holds a colon followed by a space, as in `description: "Tools: for us"`. A space followed by `#` starts a comment, so `description: Tools # for us` is read as the description `Tools`. Quote the value to keep the rest.
- **Indent with spaces.** YAML tells by the indentation which field belongs to what, and it allows no tab for it.
- **One line per value.** Every text but the commands of a `run` step is one line: a value with `>` or `|` in front is refused. YAML itself lets a value go on in the next line when that line is indented further, and joins the two with a space; the preview shows what came of it.
- **Letters means the letters `a` to `z`** wherever a rule of this page speaks of letters, in lower case and capitals unless it says lower case. A description, an argument of a service and the commands of a `run` step may hold other letters.
- **Printable text.** The reader uses Go's Unicode tables to decide whether a character is printable. Examples of refused characters include controls such as tabs, spaces other than ordinary spaces, invisible formatting characters such as direction overrides and zero-width joiners, private-use code points, and characters unassigned in those tables. It also rejects variation selectors and certain printable blanks, such as the Braille blank. This means some spellings and emoji sequences that use joiners or non-joiners are refused.
- **Plain YAML only.** An alias (`*name`) repeats a value that stands elsewhere in the file, and an anchor (`&name`) names a value for an alias; a tag (`!name`) changes what a value is read as; a line that starts with `%` changes how the file is read. All four are refused: write every value out where it is used.
- **A file in UTF-8.** Save the file as UTF-8 without a byte-order mark. Some editors on Windows put this invisible character at the start of a file. A mark at the start of any line is refused. Lines end the way Linux or Windows ends them.
- **One definition per file**, of at most 1 MiB.

### Paths

A path is made of parts between single `/`. A part holds letters, digits and the characters `.` `_` `+` `@` `-`, and does not start with `-`. The parts `.` and `..` are refused.

- A path in the sandbox (`to`, and the program of a service) starts with `/`, as in `/usr/local/bin/uv`. Review destinations in the preview before trusting the definition. For example, placing a file at `/etc/pip.conf` can change pip's settings for the sandbox.
- A path relative to the definition's folder (`from`, `lockfile`) has no leading `/`, as in `files/pip.conf`. The preview checks the path as written and leaves symbolic-link resolution to installation.

### File permissions

`mode` holds the permissions of a placed file the way Linux writes them: a `0`, then one digit each for the owner of the file, for its group and for everyone else. A digit is the sum of 4 (may read), 2 (may write) and 1 (may run).

| `mode` | Meaning |
| --- | --- |
| `"0644"` | The owner may read and write; everyone else may read. The value when the field is missing. |
| `"0755"` | As `"0644"`, and everyone may run the file: a program. |
| `"0600"` | Only the owner may read and write. |

The owner of a placed file is the account under which the steps run. Which account that is, the installing commands decide; this version has none of them.

Only the owner can get the right to write: the digits for the group and for everyone else are 0, 1, 4 or 5. A file that every user of a sandbox may change, and a program that runs with the rights of its owner (set-user-ID), cannot be placed by a typed step. That takes a `run` step, which the preview highlights.

## Schema version

The schema is a public interface: modules that teams write depend on it. Every definition therefore names the version of the schema it is written in, with `schema: 1`, and prompt-jail refuses a definition without it.

From the first release of prompt-jail on, the number rises with every change of the schema after which

- a definition that was valid is refused,
- a definition that was valid means something else, or
- an earlier version of prompt-jail would reject a newly valid definition, such as one using a new field, a new step type or a newly permitted field value.

In the last case, the new number tells an older prompt-jail to say "update prompt-jail". Without the new number it would report a valid field or value as wrong.

Whether a later prompt-jail keeps reading definitions in schema 1 once a schema 2 exists is not decided yet. It will be decided, and written here, before the first release.

This version of prompt-jail reads schema 1. It refuses a definition with a higher number and tells you to update prompt-jail. Whatever is wrong with the `schema` field, it reports that problem alone, without judging anything else in the file: a later schema may mean something else by the same fields.
