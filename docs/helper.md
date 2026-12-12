# The helper

`prompt-jail-helper` is the first process in the agent container of a sandbox. The agent container is the part of a sandbox in which agents and their tools run; the [glossary](../CONTEXT.md) defines the words used here. [ADR 0006](adr/0006-helper-as-first-process-in-the-agent-container.md) records why prompt-jail brings a program of its own for this.

> **Status: early development.** No command of `prompt-jail` creates a sandbox yet, so nothing starts the helper for you. You can build it and [try it by hand](#try-it-by-hand) on the planned Linux release targets, `amd64` (x86-64) and `arm64`. On other targets the build writes `prompt-jail` and `prompt-jail-gateway`. On Windows their filenames end in `.exe`.

## What the helper does

| Duty | What it means |
| --- | --- |
| It supervises services | A service is a program that runs for as long as the sandbox runs, such as a tool's web interface or a database server. The helper starts every declared service when it starts, each as the user its declaration names. It stops and starts a service on request and reports the state of all of them. |
| It acts as the first process | On Linux, the first process of a system has two duties that no other process has. When a process ends, an entry stays behind until its parent has cleaned it up; a process whose parent ended before it is handed to the first process, which must clean it up instead. And a signal, a short message that Linux delivers to a process, goes to the first process alone when it is meant to stop the container. The first process must act on it for the services it started. |
| It serves the management endpoint | The management endpoint is an SSH server inside the helper. Through it, `prompt-jail` will manage a sandbox that runs on another machine. It accepts one key only: the sandbox's management key. |

In a sandbox, the helper runs as root and agents run as ordinary users. The helper checks the ownership and write permissions of the services file and the management key file. An agent can connect to the management endpoint and must prove it holds the management key to use it. An agent can signal services that run as its own user. Run a service under another user to protect it from those signals.

A service gets nothing of the helper's own, whoever controls the service: not the helper's environment, not a file the helper has open, and not the helper's output, which a process that holds it could bring to a halt.

## Command line

```sh
prompt-jail-helper [options]
```

| Option | Meaning |
| --- | --- |
| `--services <file>` | Read the services to supervise from the [services file](#the-services-file). Without the option, the helper supervises no service. |
| `--management-listen <address>` | Serve the [management endpoint](#the-management-endpoint) on this address, such as `10.89.0.2:2222` or `[::1]:2222`. `0.0.0.0` and `[::]` are wildcard addresses. Use a specific IP to limit where the endpoint listens. Needs `--management-key`. |
| `--management-key <file>` | Read the public half of the [management key](#the-management-key) from this file. Needs `--management-listen`. |
| `--stop-timeout <time>` | How long the helper waits after SIGTERM before sending SIGKILL. Also limits the [restart wait](#when-a-start-waits) for the previous process group. A number with a unit, such as `500ms`, `5s` or `1m30s`. The default is `5s`. |
| `-h`, `--help` | Show the help. |
| `--version` | Show the version. It is the version of `prompt-jail` from the same build. |

The helper writes a line to stderr when a service starts, is asked to end, is killed after the stop timeout, ends or cannot be started; when no service is declared; when the management endpoint is ready; and when the helper itself is told to end. It does not log connections or requests. The helper passes the output of the services on to its own stdout and stderr, so the backend, the technology that runs the sandbox, such as Podman, finds all of it in one place.

The helper queues output without waiting for a reader. If the queue fills, the helper reports how many pieces it dropped once output resumes. A piece is one helper log line or up to 16 KiB of service output.

| Exit code | Meaning |
| --- | --- |
| `0` | The helper was told to end, stopped its services and ended. Or it showed the help or the version. |
| `1` | The helper failed to start, ended because of an internal error or could not write the help or version. |
| `2` | The command line was not understood. Nothing ran. |

If the services file is missing or the management address is in use, the helper exits with code `1` before starting any service. An internal error can also cause exit code `1` after services have started.

If a service fails its [account and program checks](#how-a-service-runs), only that service becomes `failed`. The helper keeps running.

## The services file

The services file tells the helper which services to supervise. A [definition](../CONTEXT.md) declares the services of its component. `prompt-jail` will write the services of the installed components into this file; that part does not exist yet. You write the file by hand only to try the helper.

> **Open point.** ADR 0006 rejected a ready-made supervisor "with generated service files" because that would be "a second configuration format". This file is generated too. It differs in that nobody writes or reads it but `prompt-jail` and the helper, both from this repository; whether it stays, or the helper reads definitions itself, is to be settled with the definition schema.

The file is JSON with one field, `services`, a list:

```json
{
  "services": [
    {
      "name": "database",
      "command": ["/usr/lib/postgresql/17/bin/postgres", "-D", "/var/lib/postgresql/data"],
      "user": "postgres"
    },
    {
      "name": "web-interface",
      "command": ["/opt/tool/bin/server", "--port", "3000"],
      "user": "tool"
    }
  ]
}
```

| Field | Meaning |
| --- | --- |
| `name` | The name under which requests and reports refer to the service. At most 64 lower-case letters, digits and single hyphens between them. Each name occurs once. |
| `command` | The program and its arguments, as a list. The program is an absolute path, one that starts with `/`: the helper does not search for a program by its name. The helper runs the program directly, not through a shell, so every argument is one entry of the list. |
| `user` | The login name of the account the service runs as. The service runs as root if the account's user ID is 0. |

All three fields are required. The helper refuses a file with a field it does not know, so that a mistyped field cannot go unnoticed.

The file decides which programs run as which user. The helper therefore reads it only if it belongs to root, or to the user the helper runs as, and if no other user can change it. Otherwise it ends with exit code 1 and names the command that corrects the file, such as `chmod go-w services.json`. The check covers the file itself. The folder it lies in must be protected the same way by whoever places the file there.

When a service runs as a user other than the agent, keep its executable and every directory on the resolved path writable only by trusted users. The sandbox image must also protect the account database that supplies service user and group IDs. The helper checks the services file and relies on whoever builds the image and installs the executable to protect those other paths.

The helper reads the file once, when it starts. A service that is added to the file later is not known to a running helper.

### How a service runs

- **User.** The service runs as the user of its declaration, with that user's group and further groups. Only root can start a program as another user. A helper that does not run as root, as in the tests, can start services only as its own user.
- **Environment.** The service gets four environment variables: `PATH` with the usual program folders of a Linux system, `HOME` with the home folder of its user, and `USER` and `LOGNAME` with the user's name. It gets nothing from the environment of the helper.
- **Folder.** The service starts in the folder `/`.
- **Input and output.** The service reads nothing from stdin. What it writes to stdout and stderr goes into two pipes, which all services share and from which the helper copies to its own stdout and stderr.
- **The program is the service.** The helper watches the process it started, and the service lasts as long as that process. A program that starts its work in another process and ends at once counts as ended. The helper then ends the processes left in the service's process group. See [How a service ends](#how-a-service-ends). Name the program itself in `command`. When a shell script is needed, let its last line begin with `exec`, which turns the shell into the program.
- **A session of its own.** Each service runs in a session and a process group of its own. A session is how Linux groups the processes of one login. A new one separates the service from the helper's terminal, if it has one. A process group is a set of processes Linux can signal together. The service's process leads its group. The processes it starts inherit that group and can later leave it.

Before each launch, the helper runs the **account and program checks**. It looks up the user account named in `user` and checks that the program is a regular file marked as executable. If either check fails, the service enters the `failed` state immediately.

Some problems appear only when the program runs as the service's user. For example, that user may lack permission to enter a folder on the program's path. In that case the service briefly appears as `running` before it becomes `failed`. Whether a check fails or the program cannot run as the service's user, the `error` field and a line in the helper's log explain why.

### The states of a service

| State | Meaning |
| --- | --- |
| `running` | The service's process runs. |
| `stopped` | The helper stopped the service or [cancelled a pending restart](#stopping-during-a-start) on request. |
| `exited` | The service's process ended although nobody asked for it. The helper does not start it again by itself. |
| `failed` | The service could not start. The user or program may be missing, the program may have failed to run, or the [restart wait may have timed out](#investigate-a-restart-timeout). See `error` for the reason. |

### How a service ends

To stop a service, the helper sends its process the signal SIGTERM, which asks a program to end. If the process still runs after the time set by `--stop-timeout`, the helper sends SIGKILL to the service's process group. A program cannot ignore SIGKILL, but a process waiting for a disk operation can take time to disappear.

Linux keeps an ended process's exit code or signal until its parent collects it. Collecting that result is called **reaping**. When a service's process ends, the helper sends SIGKILL to any remaining members of its process group, then collects the result.

At that point `service stop` answers and `service list` shows `stopped` or `exited` with the original exit code or signal. During shutdown the helper waits for each service's own process to end. It can then exit even if other members of the group remain.

A new run could need a resource that another process in the group still holds, such as a port. The helper starts the service again only after it confirms that group is empty. If the [restart wait](#when-a-start-waits) times out, the start fails. A [stop during that wait](#stopping-during-a-start) cancels the start.

A descendant that has left the service's process group, for example by starting a session of its own, can keep running after the service ends, including after a successful `service stop`. When the helper runs as the first process of the container, Linux ends any such processes that are still running when the helper exits.

## Signals

The helper acts on these signals:

| Signal | What the helper does |
| --- | --- |
| `SIGTERM`, `SIGINT`, `SIGPWR` | The helper begins shutdown, stops every running service and ends with exit code 0. Podman sends SIGTERM to stop a container. LXC, the container technology of Proxmox VE, sends SIGPWR to shut one down and SIGINT to restart it. |
| `SIGHUP`, `SIGQUIT`, `SIGUSR1`, `SIGUSR2` | It passes the signal on to the process of every running service, unchanged. |

During startup the helper keeps listening for stop signals, even if the [account and program checks](#how-a-service-runs) are blocked. It continues to forward signals to running services. A separate queue for stop signals keeps a burst of forwarded signals from crowding them out.

- Before launching each service or serving the management endpoint, the helper checks for a queued stop. If it finds one, it skips that step and begins shutdown immediately.
- A stop signal that arrives during a launch also starts shutdown immediately. The helper stops all running services, including any that just started. It does not wait for a blocked check to finish. Once shutdown begins, a late check cannot start a service and the helper cannot begin serving the management endpoint.

Only the services get time to end. When the first process of a container ends, Linux kills every process left in the container, including the agent and any processes a service left behind.

During shutdown, the helper asks all running services to stop before waiting for them to end. Their stop timeouts overlap. A backend that stops a container waits a while and then kills it. Podman waits 10 seconds by default. Leave time after the helper's stop timeout to clean up services, plus up to 3 seconds to drain pending output. The helper keeps the management address bound through shutdown and the output drain.

## The management endpoint

`prompt-jail` will reach a sandbox on the workstation through the backend itself. A sandbox on a Proxmox VE server has no such way in, so `prompt-jail` will connect to it over SSH, through the sandbox's gateway, to the management endpoint ([ADR 0012](adr/0012-proxmox-management-channel-over-ssh-through-the-gateway.md)). The helper serves the endpoint only when `--management-listen` and `--management-key` are given.

The endpoint is not a general SSH server. This is all it does:

- It accepts a connection that proves to hold the management key. It refuses a password, any other key, a certificate, and a connection without authentication. The user name of the connection does not matter.
- It answers the [requests](#requests) below. For a connection it runs no command and no shell, gives no terminal, transfers no files and forwards no connections.
- It agrees on keys and encrypts in a few current ways only, and offers none of the older ones that SSH servers keep for the sake of old clients. The OpenSSH of the last years knows them.

Processes in the agent container can connect to the endpoint, because it listens on an address of the container. The root helper process handles the SSH handshake before authentication. Without the management key a connection cannot authenticate. A connection has 10 seconds to prove the key. At most 8 connections may try at the same time. The helper closes further connections at once.

> **Known limit.** A process that keeps those 8 places taken can keep `prompt-jail` from connecting for as long as it does so. It gains nothing else by that, and the sandbox can still be stopped and deleted, which does not go through the endpoint.

### The management key

The management key is an SSH key pair that belongs to one sandbox. `prompt-jail` will keep the private half in its vault on the workstation. The helper gets only the public half, in the file that `--management-key` names. That file holds the key as one line in OpenSSH format, the way `ssh-keygen` writes a `.pub` file:

```text
ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIHZXG85E+EdO11fH/mSNcIQThX5pjbwB1yHO7Q/OxB0o
```

A management key is an Ed25519 key: its line starts with `ssh-ed25519`. The helper refuses a key of another kind.

The file holds exactly one key. Blank lines and lines that start with `#` are ignored. The helper refuses malformed lines and options in front of the key, such as `command="..."`. The file is public, so everyone may read it, but it is protected like the services file: it must belong to root, or to the user the helper runs as, and no other user may be able to change it.

### The host key

An SSH server proves who it is with a host key. The helper makes a new host key every time it starts and keeps it in memory only. It prints the key's fingerprint when the endpoint is ready:

```text
prompt-jail-helper: management endpoint listens on 10.89.0.2:2222 with host key SHA256:6qrLF9XYKzrwuq2Efa1eAZlLQ662osikNPjQf73761c
```

When you try the helper by hand, you can compare the fingerprint that `ssh` shows with this line. Do not rely on the line for more than that: the output of the services appears in the same place, and one of them could print a line that looks like it. How `prompt-jail` makes sure that it talks to the helper of its sandbox is part of the management channel, which is later work.

### Requests

A request is the command of an SSH connection, as in `ssh <address> service list`. The answer comes the way a command's output does: a result on stdout, or an error message on stderr, and an exit status. A connection without a request gets no answer; `ssh` then reports that the shell request failed.

| Request | What the helper does | Result on stdout |
| --- | --- | --- |
| `service list` | Reports every declared service, in the order of the services file. | `{"services":[<service>,...]}` |
| `service start <name>` | Starts the service unless it already runs. See [When a start waits](#when-a-start-waits). | `<service>`, as it is after the start |
| `service stop <name>` | Stops a running service and answers when its process ends. If a start is in progress, see [Stopping during a start](#stopping-during-a-start). A service that is neither running nor starting keeps its state. | `<service>`, as the stop left it |

#### When a start waits

To start a service again, `service start` waits for the previous process and its group to end, checks the account and program, then launches the new run.

1. If the service is still stopping, the helper waits for the service's process to end. The `--stop-timeout` option determines when the helper sends SIGKILL. Linux may take longer to end the process, so this first wait has no fixed deadline.
2. If the helper can confirm that the [previous process group](#how-a-service-ends) is empty, the start proceeds immediately. Otherwise the **restart wait** begins. The helper allows up to `--stop-timeout` for the group to empty, regardless of how long the stop took.

If the helper cannot confirm that the group is empty by the deadline, the start returns exit status `1`. The service becomes `failed`. Its `error` field and the helper's log give the process group ID and how long the helper waited. You can [check which processes remain](#investigate-a-restart-timeout) and try `service start` again.

More start requests for the same service during the restart wait or the [account and program checks](#how-a-service-runs) join the first request. The helper launches the service at most once. All callers share the result, except when shutdown or an internal error interrupts a request.

If you send one request at a time and the helper stays up, you can skip to [Request results](#request-results). The next two tables cover overlapping requests and shutdown.

#### Stopping during a start

If you send `service stop` while a start is in progress, the result depends on which step the helper has reached.

| When the stop arrives | What happens |
| --- | --- |
| While the previous service process is still stopping | The stop waits for that process to end and reports its result. The start continues independently. Even if the stop reports `stopped`, the next run can begin. To keep the service down, wait for the start to finish and stop the service again if it started. |
| During the restart wait | The stop cancels the pending start and immediately returns `stopped` with exit status `0`. The service stays stopped when the group empties. |
| During the account and program checks | The stop waits for that start and stops only the run it launched. A later run is unaffected. If shutdown interrupts a check, see [During shutdown](#during-shutdown). |

When a stop cancels a pending restart, the original `service start` and any starts that joined it return exit status `1`. Each gets a message on stderr, and the helper logs it once. For example, cancelling a start of `database` gives this message.

```text
prompt-jail-helper: service "database" could not be started: cancelled by service stop
```

The stop reply and `service list` both show `stopped`. If the service was `stopped` or `exited`, both keep its exit code or signal. If a previous restart timed out, the service was `failed` and had neither an exit code nor a signal. Cancelling the retry clears the error and leaves just the name and state. A new `service start` still has to wait for the old group to empty.

A stop that waits for the checks succeeds with exit status `0` even if the run has already ended or the start failed. If the run ended, the stop reports its final state. If the start failed, the stop reports `failed` and the reason in `error`.

If a check panics during `service start`, a waiting stop returns exit status `0` with state `failed` and `error` set to `internal error starting the service`. This indicates a bug in the helper. The helper closes the original start's SSH session without sending an exit status. OpenSSH returns `255` for that request. Starts that joined it receive exit status `1`. The helper keeps running and logs where to [report the bug](https://github.com/grauzone-labs/prompt-jail/issues).

If a check hangs, a stop for that service waits without a deadline until the check returns or [shutdown begins](#during-shutdown). You can still use `service list` and stop other services.

#### During shutdown

The helper refuses new starts. An interrupted start launches nothing and leaves the state shown by `service list` unchanged.

| Request in progress when shutdown begins | Helper's reply |
| --- | --- |
| A start waiting for the previous process or its group | Exit status `4` immediately. |
| A start running the account and program checks | The first request runs the checks and returns `4` only after they finish. Requests that joined it get `4` immediately. |
| A stop waiting for those checks | Exit status `0` immediately, with the service state from before the checks began. |

If the helper exits before sending a reply, OpenSSH returns `255` instead.

#### Request results

A result is one JSON object on one line. `<service>` is an object with these fields:

| Field | Meaning |
| --- | --- |
| `name` | The name of the service. |
| `state` | One of the [states](#the-states-of-a-service). |
| `pid` | The ID of the service's process, as counted inside the agent container. Only in the state `running`. |
| `exitCode` | The exit code of the process. In the states `stopped` and `exited`, when the process ended by exiting. |
| `signal` | The number of the signal that ended the process, such as `15` for SIGTERM or `9` for SIGKILL. In the states `stopped` and `exited`, in place of `exitCode`, when a signal ended the process. |
| `error` | Why the service could not be started. Only in the state `failed`. |

For example:

```json
{"services":[{"name":"database","state":"running","pid":17},{"name":"web-interface","state":"exited","exitCode":1}]}
```

The exit status tells a program what happened, without reading the message:

| Exit status | Meaning |
| --- | --- |
| `0` | The request was carried out. The result is on stdout. For `service start` this means that the process of the service exists, not that its program runs: a program that cannot be run leaves the service `failed` a moment later; see [How a service runs](#how-a-service-runs). |
| `1` | The service could not be started. One line on stderr says why. The state is `failed` unless a [stop cancelled the start](#stopping-during-a-start), in which case it is `stopped`. |
| `2` | The request was not understood. Nothing changed. |
| `3` | No service has the name in the request. |
| `4` | The helper is shutting down. It refuses new starts, even for a running service. A pending start may have to finish its checks before it can reply. See [During shutdown](#during-shutdown) for the timing and when OpenSSH returns `255`. |

OpenSSH returns the exit status from the helper when it receives one. It returns `255` for SSH errors, for example if login fails, the helper refuses a shell request, or the helper [exits before replying](#during-shutdown) during shutdown.

## Investigate a restart timeout

Read the timeout message to see which check ran, then [look for remaining processes](#look-for-remaining-processes).

For example, suppose the previous run of `database` left a process in group 60. If the helper confirms that group still has members after the default five-second [restart wait](#when-a-start-waits), `service start database` returns exit status `1`. The client receives this message on stderr and the helper logs the same line.

```text
prompt-jail-helper: service "database" could not be started: processes of the previous run remain in process group 60 after waiting 5s
```

If `database` is the only service, `service list` then returns this result.

```json
{"services":[{"name":"database","state":"failed","error":"processes of the previous run remain in process group 60 after waiting 5s"}]}
```

This message means the helper confirmed that the original group still had members at the deadline. The group may have emptied by the time you investigate.

A **numeric check** uses only process and group IDs to decide whether the group is empty. If that was the only check available at the deadline, the message on stderr and in the log looks like this instead.

```text
prompt-jail-helper: service "database" could not be started: could not confirm that process group 60 was empty after waiting 5s: pidfd check unavailable: invalid argument (numeric check only)
```

The `error` field gives the same reason and ends with `(numeric check only)`. Linux can reuse a group number. If another parent has already collected the replacement group's leader, the number alone cannot tell the two groups apart. A restart can then time out even though the original group is gone. See [when the helper warns about numeric checks](#when-the-helper-warns-about-numeric-checks).

### Look for remaining processes

Use the `ps` command from procps to look for remaining processes. It must be installed where the helper runs. The management endpoint cannot run `ps`.

- If you started the helper [by hand](#try-it-by-hand), run `ps -e -o pid,ppid,pgid,stat,comm` in another terminal on the same machine.
- If you run the helper in an agent container, use the container's view of process IDs. For example, for a Podman container named `demo` with procps installed, run [`podman exec demo ps -e -o pid,ppid,pgid,stat,comm`](https://docs.podman.io/en/latest/markdown/podman-exec.1.html).

Look for the group number from the error in the `PGID` column. Compare program names in `COMMAND` and parent IDs in `PPID` with the service and its logs. These are clues. **Do not kill processes based on the group number alone.**

You can retry `service start database` as soon as the original members are gone. The helper checks again on each attempt. If it can identify the original group, an unrelated group that reused the number does not delay the retry. With numeric checks alone, you may get another timeout until the number disappears from `PGID`.

If the timeout persists, check the [process state](https://man7.org/linux/man-pages/man1/ps.1.html#PROCESS_STATE_CODES) in `STAT` and the program that owns each process.

- **`D` (uninterruptible wait).** The helper already sent SIGKILL to the original group. Sending it again cannot interrupt a disk wait. Check the underlying storage and wait for the operation to finish.
- **`Z` (zombie).** The process has ended. Find its parent by matching the child's `PPID` to a `PID`. If the parent never collects the result, ask its owner to fix or restart the parent so the child can be collected.

### If a numeric check keeps timing out

If another program appears to have taken the old group number, use `PPID`, `COMMAND` and the service logs to identify which service or tool started each process. If you cannot rule out a process from the original run, wait until the number disappears from `PGID` before retrying.

If the group is unrelated, let it finish or arrange a normal stop with whoever runs that service or tool. You can also restart the helper to make it forget the old group number. Plan for downtime because restarting interrupts all services.

- If the helper runs as process 1, restart the agent container. For the Podman example above, run [`podman restart demo`](https://docs.podman.io/en/latest/markdown/podman-restart.1.html) on the workstation.
- If you started the helper by hand, press Ctrl+C in its terminal, wait for it to exit and run the same helper command again. Expect a new [host key](#the-host-key). Before reconnecting, follow the instructions for a changed host key in [Try it by hand](#try-it-by-hand).

### When the helper warns about numeric checks

**A warning alone usually needs no action.** If the restart timed out, use the [timeout message](#investigate-a-restart-timeout) to identify the cause.

Linux 6.9 added [process-group checks](https://man7.org/linux/man-pages/man2/pidfd_send_signal.2.html) through a [process file descriptor (pidfd)](https://man7.org/linux/man-pages/man2/pidfd_open.2.html). The helper opens the descriptor before collecting the leader so it can identify the original group even after the leader is gone. A **probe** asks the kernel whether that group still has members. The restart wait still ends at `--stop-timeout`.

- `pidfd check unavailable` means the helper uses numeric checks for the rest of that group's lifetime. It could not open the descriptor, the descriptor was invalid (`bad file descriptor`), or the kernel could not reliably check the group. Older kernels may lack `pidfd_open` (`function not implemented`) or group checks (`invalid argument`). If the first probe reports `no such process` while the leader is still present, the helper also falls back to numbers. Only after collecting the leader can it treat that reply as evidence that the group is empty.
- `pidfd probe failed` means the helper used a numeric check this time and kept the descriptor to try again at the next check. For example, the kernel may have denied permission to check the group.

The helper logs each combination of warning and system error **once per helper run**, naming the first service and group affected.

A security policy in the agent container can deny a probe even if no restart times out. For example, the helper might log this warning.

```text
prompt-jail-helper: service "database": using numeric checks for process group 60: pidfd probe failed: operation not permitted
```

Other services can encounter the same error without another warning. For a particular restart, read the reason in the timeout message.

## Try it by hand

You need Linux `amd64` or `arm64`, Go, and the OpenSSH programs `ssh` and `ssh-keygen`. You do not need root or a backend: started by hand, the helper runs as your user and can start services as your user only.

Run every command below in the root of the repository, in both terminals. Build the programs as the [README](../README.md#build) describes:

```sh
go build -o bin/ ./cmd/...
```

Create a folder to try things in, with a services file and a key pair. The folder lies in `bin`, which Git ignores. The service here prints the time every five seconds:

```sh
mkdir bin/try
cat > bin/try/services.json <<EOF
{
  "services": [
    {
      "name": "clock",
      "command": ["/bin/sh", "-c", "while true; do date; sleep 5; done"],
      "user": "$(id -un)"
    }
  ]
}
EOF
chmod go-w bin/try/services.json
ssh-keygen -q -t ed25519 -N "" -f bin/try/management-key
```

`chmod go-w` takes write access from everyone but you; the helper insists on that. `ssh-keygen` writes the private half of the key to `bin/try/management-key` and the public half to `bin/try/management-key.pub`.

Start the helper. It keeps running and prints what happens:

```console
$ bin/prompt-jail-helper --services bin/try/services.json \
      --management-listen 127.0.0.1:2222 --management-key bin/try/management-key.pub
prompt-jail-helper: starting service "clock" as process 48211
prompt-jail-helper: management endpoint listens on 127.0.0.1:2222 with host key SHA256:6qrL...
Thu Dec 10 20:54:41 UTC 2026
```

If the helper ends with `address already in use`, another program has the port 2222; use another number in this command and in the next one.

In a second terminal, define this shortcut for sending requests. The shortcut uses its own settings so you can check the helper's host key on the first connection.

- `-F /dev/null` skips your usual SSH configuration.
- `-p 2222` selects the port set by `--management-listen`.
- `-i` names the private half of the management key (`bin/try/management-key`). `IdentitiesOnly=yes` keeps `ssh` from offering other keys from your SSH agent.
- `StrictHostKeyChecking=ask` makes `ssh` ask before accepting an unfamiliar host key.
- `UserKnownHostsFile` keeps the host key in `bin/try/known_hosts`. `GlobalKnownHostsFile=/dev/null` skips the system list of known hosts.

```sh
helper() {
    ssh -F /dev/null -p 2222 -i bin/try/management-key \
        -o IdentitiesOnly=yes -o StrictHostKeyChecking=ask \
        -o GlobalKnownHostsFile=/dev/null \
        -o UserKnownHostsFile=bin/try/known_hosts \
        prompt-jail@127.0.0.1 "$@"
}
```

On the first connection, compare the fingerprint with the one the helper printed. Answer `yes` only if they match. The warning that `ssh` added the key is expected.

If `ssh` reports that the host key has changed, stop and investigate. The helper makes a new host key every time it starts. If you restarted the helper yourself and expected the change, remove `bin/try/known_hosts` and compare the new fingerprint on the next connection.

```console
$ helper service list
The authenticity of host '[127.0.0.1]:2222 ([127.0.0.1]:2222)' can't be established.
ED25519 key fingerprint is SHA256:6qrL...
Are you sure you want to continue connecting (yes/no/[fingerprint])? yes
Warning: Permanently added '[127.0.0.1]:2222' (ED25519) to the list of known hosts.
{"services":[{"name":"clock","state":"running","pid":48211}]}

$ helper service stop clock
{"name":"clock","state":"stopped","signal":15}

$ helper service start clock
{"name":"clock","state":"running","pid":48302}

$ helper id
prompt-jail-helper: request "id" not understood: the requests are "service list", "service start <name>" and "service stop <name>"
```

The clock is a shell that was ended by SIGTERM, the signal with the number 15, so the answer to the stop says `"signal":15`. The helper logs these lines in the first terminal, alongside the clock's date output:

```text
prompt-jail-helper: stopping service "clock": sending SIGTERM to process 48211
prompt-jail-helper: service "clock" was ended by SIGTERM
prompt-jail-helper: starting service "clock" as process 48302
```

End the helper with Ctrl+C in the first terminal, which sends it the signal SIGINT. It stops the service and ends:

```console
^Cprompt-jail-helper: received SIGINT
prompt-jail-helper: stopping the services
prompt-jail-helper: stopping service "clock": sending SIGTERM to process 48302
prompt-jail-helper: service "clock" was ended by SIGTERM
```

When you are done, run these commands in the second terminal. The first removes the folder that holds the private key. The second removes the `helper` shell function with `unset -f`.

```sh
rm -r bin/try
unset -f helper
```

## What the helper does not do yet

- **No automatic restart.** A service that ends by itself stays `exited` until it is started on request.
- **No new services while it runs.** The helper learns its services when it starts.
- **No commands over the management endpoint.** Running a command or a shell in a sandbox and copying files into it over the endpoint are later work.
- **No requests without the management endpoint.** The requests arrive over SSH only. A sandbox on the workstation, which `prompt-jail` reaches through the backend, will need another way to send them.
- **No check of the helper by `prompt-jail`.** The host key is new at every start; see [The host key](#the-host-key).

## Tests

Run the helper tests on Linux `amd64` or `arm64` as your ordinary user.

```sh
go test ./internal/helper
```

Most tests start the helper as a process of its own and watch it from the outside: through the management endpoint, through the signals they send it, and through what it prints and how it ends. The services are small test programs and the tests run without a container backend. A few tests in `test/e2e` run the built program to check its version, a wrong command line, and one service until SIGTERM.

Some tests run helper code inside an isolated test process. They hold the program check open to verify that the helper still handles signals, collects ended processes and answers `service list`. The restart tests control when the helper collects an ended process so they can check exactly when a waiting start proceeds. Go's [`testing/synctest`](https://pkg.go.dev/testing/synctest) package lets the tests advance time without waiting for a real timeout.

To check the replies to a stop that arrives during a start, run these tests.

```sh
go test -v ./internal/helper -run 'TestWaitingStopLeavesSuccessorAlone|TestWaitingStopAfterRealRestart|TestStopDuringProgramCheckStopsTheNewRun|TestProgramCheckPanicReleasesThePendingStart'
```

- `TestWaitingStopLeavesSuccessorAlone` simulates a failed start or a quick exit followed by another launch. The waiting stop must leave the later run alone.
- `TestWaitingStopAfterRealRestart` starts the service twice. It delays the waiting stop until the helper has collected the first run and launched the next. The stop must report the first run's exit code and leave the second run alone.
- `TestStopDuringProgramCheckStopsTheNewRun` checks the stop reply after a successful launch and when shutdown interrupts the checks.
- `TestProgramCheckPanicReleasesThePendingStart` checks that if the program check panics, the stop reports `failed` and the internal error.

To check the restart cases, run these tests.

```sh
go test -v ./internal/helper -run 'TestStartWaitsForPreviousProcessGroup|TestStopCancelsRestartOfStoppedService|TestRestartAfterAnotherParentCollectsTheReusedLeader|TestRestartWithoutGroupHandle'
```

These tests run under `beside_other_processes` and `as_process_1`. Each test process logs its results in an indented block. Keep `-v` and look for `PASS` beside each test name. Without `-v`, the package can report `ok` even if a test reported `SKIP`.

- `TestStartWaitsForPreviousProcessGroup` covers `empty`, `empty_at_deadline`, `stop`, `timeout` and `shutdown`. The first two cases check that a start proceeds when the helper collects the last process or discovers at the deadline that the group is empty. The `stop` case checks that a stop cancels all starts sharing the wait. The [troubleshooting example](#investigate-a-restart-timeout) shows the error message and service state after a timeout.
- `TestStopCancelsRestartOfStoppedService` checks that a second stop cancels a pending restart even when the service already shows `stopped`. The service stays stopped after the last group member disappears.
- `TestRestartAfterAnotherParentCollectsTheReusedLeader` simulates reuse of a group number after both leaders have been collected. It verifies that the restart proceeds immediately.
- `TestRestartWithoutGroupHandle` simulates a kernel without `pidfd_open`, so it tests the numeric fallback on every supported kernel. It checks that a retry succeeds once the unrelated group empties.

Run `go test -v ./internal/helper -run TestGroupHandleLifetime` to check how the helper handles the descriptor and reports fallback errors.

- If the first probe misses the leader, the helper checks for remaining group members by number.
- The helper keeps the descriptor after a temporary error, including a permission denial. It closes the descriptor when the last member is collected or group checks become unavailable.
- The timeout reason reflects the latest check. The helper logs each distinct fallback reason once across services.

`TestRestartAfterAnotherParentCollectsTheReusedLeader` and `TestGroupHandleLifetime` need group checks through a pidfd. If either reports `SKIP` because the probe is unavailable, run `uname -r` to check for Linux 6.9 or later. Even on a recent kernel, a seccomp policy can block the check. If you ran the tests in a restricted environment, try them on a Linux workstation that allows the probe. The helper uses numeric checks while the restriction applies.

Linux CI sets `PROMPT_JAIL_TEST_REQUIRE_GROUP_PROBE=1` so these two tests fail if the probe is unavailable. Only `1` requires the probe. The tests can skip if the variable is unset or has any other value, including `0` or `true`. To require the probe locally, run this command.

```sh
PROMPT_JAIL_TEST_REQUIRE_GROUP_PROBE=1 go test -count=1 -v ./internal/helper -run 'TestRestartAfterAnotherParentCollectsTheReusedLeader|TestGroupHandleLifetime'
```

The main reaping and signal tests, including the tests for restarts, slow program checks and stop signals during startup, run twice. The first run uses the helper as an ordinary process. The second runs the helper as process 1 of its own process namespace, as it would run in an agent container.

A process namespace gives its processes their own view of process IDs, starting at 1. Linux can allow ordinary users to create one. On a system that forbids it, `go test -v ./internal/helper` shows that the process-1 runs were skipped. Set this variable to make the suite fail if those runs cannot start.

```sh
PROMPT_JAIL_TEST_REQUIRE_PROCESS_1=1 go test -v ./internal/helper
```

The process-1 runs use a user namespace that forbids changing groups. If you run Go as root, starting services in those runs fails with `set the groups: operation not permitted`. When an ordinary user runs `unshare -r`, it maps the test runner to root and disables group changes for the entire suite. Service starts can then fail in both ordinary and process-1 runs. If you use an isolated network to restrict the suite to loopback, keep your original non-root user ID.

Tests in `process_test.go` check which user and groups a root helper hands to the launcher. Running a service under a different user in a real agent container remains untested.

One test waits the 10 seconds that the endpoint gives a connection; `go test -short ./internal/helper` skips it.
