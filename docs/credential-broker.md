# Credential broker

A connected Git provider gives Git in the agent container access to a host and organisation using a brokered secret. The Git remote points to a dedicated HTTP endpoint on the gateway's internal network. The gateway checks each Git request against the connected provider and authenticates a separate HTTPS request using the token. Git receives the provider's Git protocol response.

The credential broker options and `broker` management commands require Linux. You can try the gateway binary on a Linux workstation. Starting the sandbox and gateway from the workstation CLI is part of the planned Podman lifecycle. [Issue #22](https://github.com/grauzone-labs/prompt-jail/issues/22)

The project glossary and ADRs describe the gateway, explicit Git endpoint, and token handover. [Glossary](../CONTEXT.md) · [ADR 0002](adr/0002-dns-steered-egress-filtered-by-host-name.md) · [ADR 0009](adr/0009-brokered-secrets-pushed-at-start-in-memory-only.md)

The gateway's DNS and TLS forwarding services are separate from this endpoint. Connecting a Git provider creates no allow-list entry and requires no certificate in the agent container.

## Troubleshoot a Git failure

Read the `remote:` message from Git alongside the HTTP status code. Run [`broker status`](#manage-tokens-in-a-running-gateway) as the gateway user to see the current provider and audit state.

| HTTP status | What to check |
| --- | --- |
| 400 | Use the [Git remote format](#set-the-git-remote). Leave out the provider's `https://` prefix and check the repository name. |
| 403 | Check the host and organisation against the connected Git providers. |
| 404 | Verify that the repository exists at this URL and the token has access to it. |
| 502 | Look up the provider's [`lastResult`](#provider-results) for certificate, network, access or response errors. |
| 503 | If the gateway holds no token, use `broker put`. If it cannot record the request, [check the audit file](#recover-git-access). |

[GitHub clone errors](https://docs.github.com/en/repositories/creating-and-managing-repositories/troubleshooting-cloning-errors) · [Azure Repos checkout errors](https://learn.microsoft.com/en-us/azure/devops/pipelines/repos/azure-repos-git#failing-checkout)

## Start the gateway

Keep the provider file, management socket and audit file in gateway-owned paths outside the agent container.

**Management socket.** Use an absolute socket path in a directory dedicated to this gateway process. Create the directory with mode `0700` and give the gateway user ownership.

**Audit file.** Choose a path on the gateway's audit volume so events survive replacement of the gateway container. The gateway creates the file with mode `0600` if it is missing. An existing file must be a private regular file.

Give the gateway user write access to the audit file's parent directory. Use a filesystem that supports syncing directories to disk and Linux user extended attributes. The gateway uses those attributes to recover blocked-request totals after a crash. Live rotation also needs hard links so the gateway can preserve the previous file while it installs the replacement.

The gateway verifies provider certificates against the system trust store. It uses the public CA roots built into the binary only when the system has no roots. For a private certificate authority, set `SSL_CERT_FILE` before starting the gateway. In a binary-only image, this bundle replaces the fallback roots. If you also use GitHub.com or Azure DevOps, include the public roots those providers need alongside your private CA certificate. Keep the bundle on the gateway and restart it after changing the bundle. [Go fallback roots](https://pkg.go.dev/golang.org/x/crypto/x509roots/fallback)

If the gateway fails to start, check the following.

- The gateway user can read the provider file and access the management directory.
- The audit directory exists and the audit path points directly to a regular file or is unused. The gateway refuses symbolic links at the file path.
- Each gateway has its own management directory and audit file. A second gateway cannot lock either one while the first is running.

The provider file holds a nonempty JSON array of up to 1 MiB. Give each connection a unique ID and each host and organisation pair a single entry. The gateway connects to providers on HTTPS port 443.

```json
[
  {"id":"github-work","kind":"github","host":"github.com","organisation":"example-team"},
  {"id":"enterprise-work","kind":"github-enterprise","host":"git.example.com","organisation":"example-team"},
  {"id":"azure-work","kind":"azure-devops","host":"dev.azure.com","organisation":"example-team"},
  {"id":"azure-legacy","kind":"azure-devops","host":"example-team.visualstudio.com","organisation":"example-team"}
]
```

The `id` identifies the provider in management commands. Use 1 to 63 lower-case ASCII letters, digits and hyphens. Start and end with a letter or digit. Supply the organisation for each connected provider. A host can have multiple connections, each scoped to one organisation.

Use 1 to 63 ASCII letters, digits or hyphens for the organisation, starting and ending with a letter or digit. The broker compares organisation names without regard to case. For a personal GitHub repository, use the account name that owns it.

| Kind | Host |
| --- | --- |
| `github` | `github.com` |
| `github-enterprise` | Your GitHub Enterprise Server host. Subdomains of `github.com` are refused. |
| `azure-devops` | `dev.azure.com` or the legacy `<organisation>.visualstudio.com` host for the configured organisation |

To enable the broker, supply the provider file, management socket and audit file together. Using any broker option without all three is a usage error (exit code 2).

Set `--listen` to an address on the sandbox's internal network. Keep the Git port on that network so only the agent container can reach it.

```sh
prompt-jail-gateway --listen 10.89.0.2 \
  --broker-providers /etc/prompt-jail/git-providers.json \
  --broker-socket /run/prompt-jail/credentials.sock \
  --broker-audit /var/log/prompt-jail/git.jsonl
```

## Set the Git remote

The Git endpoint listens for HTTP on port 8081 by default. Set `--broker-port` to choose a different HTTP port. From the agent container, use `http://<gateway>:8081/git/<provider-host>/<repository-path>` as the Git remote. Keep the provider's host and repository path, including any escaped spaces, and omit the provider URL's user information. These remotes use the gateway from the preceding command.

```text
http://10.89.0.2:8081/git/github.com/example-team/project.git
http://10.89.0.2:8081/git/git.example.com/example-team/project.git
http://10.89.0.2:8081/git/dev.azure.com/example-team/Project%20Name/_git/Repo
http://10.89.0.2:8081/git/example-team.visualstudio.com/Project%20Name/_git/Repo
http://10.89.0.2:8081/git/example-team.visualstudio.com/DefaultCollection/Project%20Name/_git/Repo
```

The endpoint serves Git smart HTTP clone, fetch and push. It accepts up to 128 simultaneous connections per listening address and allows 10 seconds for the provider TLS handshake. Git LFS and SSH remotes are unsupported. Each request can run for up to 30 minutes. The provider has one minute to start replying after the gateway sends the request.

GitHub repository names can use up to 100 ASCII letters, digits, periods, hyphens or underscores, with an optional `.git` URL suffix. Azure DevOps project and repository names can use up to 64 UTF-16 code units each. [GitHub repository names](https://docs.github.com/en/repositories/creating-and-managing-repositories/creating-a-new-repository) · [Azure DevOps naming restrictions](https://learn.microsoft.com/en-us/azure/devops/organizations/settings/naming-restrictions)

For Azure names, the broker accepts Unicode letters, numbers and marks, ASCII spaces between characters, and the punctuation `.`, `_`, `-`, `'`, `(`, `)`, `&` and `!`. Project names exclude apostrophes. Names must start with a character other than a period or underscore and end with a character other than a period. The broker returns 400 for names outside these rules and records them as `git-refused-invalid` while the `other-refusals` allowance has space.

Use the repository's current clone URL because the gateway refuses provider redirects. An ordinary HTTPS remote does not select the credential broker. Set the remote URL explicitly in the agent container. For example, in an existing checkout, run the following command.

```sh
git remote set-url origin http://10.89.0.2:8081/git/github.com/example-team/project.git
```

Workstation Git commands and sandbox creation from a repository are tracked in [issue #28](https://github.com/grauzone-labs/prompt-jail/issues/28).

## Try on a Linux workstation

From the repository root, build the binary as described in the [README](../README.md#build). The commands below start the gateway on loopback with unprivileged ports. Keep this example token-free. Any local process that can reach the loopback port could use a token handed to this gateway.

```sh
broker_dir="$(mktemp -d)"
install -d -m 0700 "$broker_dir/management"
cat > "$broker_dir/providers.json" <<'JSON'
[{"id":"github-work","kind":"github","host":"github.com","organisation":"example-team"}]
JSON

bin/prompt-jail-gateway --listen 127.0.0.1 \
  --dns-port 0 --tls-port 0 --http-port 0 --broker-port 8081 \
  --broker-providers "$broker_dir/providers.json" \
  --broker-socket "$broker_dir/management/credentials.sock" \
  --broker-audit "$broker_dir/git.jsonl" &
gateway_pid=$!
```

In the same shell, wait until the gateway prints its Git endpoint. Check that the provider shows `hasToken: false`, then send a Git discovery request. The gateway returns 503 and records a missing-token event.

```sh
bin/prompt-jail-gateway broker status "$broker_dir/management/credentials.sock"
curl --noproxy '*' -i 'http://127.0.0.1:8081/git/github.com/example-team/project.git/info/refs?service=git-upload-pack'
cat "$broker_dir/git.jsonl"
kill "$gateway_pid"
wait "$gateway_pid"
rm -r "$broker_dir"
```

To see a successful clone, push and fetch on Linux, run the integration test from the repository root with Git and Go installed. It starts local HTTPS fixtures, generates test tokens and repeats the Git operations across token replacement and withdrawal. You can run it without a container or a provider account.

```sh
go test -count=1 -v -run '^TestGitUsesTheCurrentTokenForEachConnectedProvider$' ./internal/gateway/credentialbroker
```

## Manage tokens in a running gateway

The Podman examples below assume you have already started a gateway container. The workstation CLI will create it as part of [issue #22](https://github.com/grauzone-labs/prompt-jail/issues/22).

Run the `prompt-jail-gateway broker` commands as the gateway user in the gateway container through the management channel. Pipe a personal access token of 1–4096 visible ASCII characters to `put`. The command removes one final line ending and refuses terminal input. Keep the token out of the provider file, command arguments and environment. If the command cannot reach the socket, check that the gateway is running, both processes use the same user, and the socket exists with mode `0600` in its private directory.

- For GitHub and GitHub Enterprise Server, use a fine-grained personal access token where available. Select the repository owner and only the repositories the sandbox needs. Grant **Contents** read access for clone and fetch, or read and write access for push. Follow the organisation's SSO and approval requirements. [GitHub token permissions](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/managing-your-personal-access-tokens) · [GitHub SSO authorisation](https://docs.github.com/en/enterprise-cloud@latest/authentication/authenticating-with-single-sign-on/authorizing-a-personal-access-token-for-use-with-single-sign-on)
- For Azure DevOps, select the connected organisation when creating the personal access token. Use **Code (Read)** for clone and fetch or **Code (Read & Write)** for push. The token can only use repositories the issuing account can access. [Azure DevOps personal access tokens](https://learn.microsoft.com/en-us/azure/devops/organizations/accounts/use-personal-access-tokens-to-authenticate?view=azure-devops) · [Azure DevOps code scopes](https://learn.microsoft.com/en-us/azure/devops/extend/develop/manifest?view=azure-devops)

```bash
# Replace example-gateway with the container name. These examples assume
# the gateway user is the container's default user.
IFS= read -r -s -p 'Git provider token: ' broker_token
printf '\n'
printf '%s' "$broker_token" | podman exec -i example-gateway \
  prompt-jail-gateway broker put /run/prompt-jail/credentials.sock github-work
unset broker_token

podman exec example-gateway \
  prompt-jail-gateway broker status /run/prompt-jail/credentials.sock
podman exec example-gateway \
  prompt-jail-gateway broker delete /run/prompt-jail/credentials.sock github-work
```

The first `put` hands the token over. A subsequent `put` replaces it, and `delete` withdraws it. A request that already acquired the previous token may finish with it. Status reports token presence in the `providers` array, sorted by ID.

The `audit` object shows usage and allowances in bytes. `broker status` warns on standard error when an allowance is at least 80% used so you can rotate before it fills. When an event cannot fit, status reports `exhausted: true` for that allowance and warns that it is full.

A fresh gateway with the four-provider file in [Start the gateway](#start-the-gateway) and an empty audit file reports the following.

```json
{"providers":[{"id":"azure-legacy","hasToken":false},{"id":"azure-work","hasToken":false},{"id":"enterprise-work","hasToken":false},{"id":"github-work","hasToken":false}],"audit":{"moved":false,"archivePending":false,"credentialUse":{"bytes":0,"limit":12582912,"exhausted":false},"destinationRefusals":{"bytes":0,"limit":3145728,"exhausted":false},"otherRefusals":{"bytes":0,"limit":1048576,"exhausted":false}}}
```

Status omits `lastResult` until a result is available. The audit fields `directorySyncPending`, `archiveCheckFailed` and `problem` and the allowance field `countSyncFailed` only appear on faults. An allowance includes `blockedRequests` only when requests have been blocked for lack of space and `recentDestinations` only when their destinations are known.

Tokens live only in memory. The gateway clears its input buffers and discards the stored authorization header on replacement, withdrawal or shutdown. Temporary copies in the HTTP and TLS libraries can remain in process memory. After the gateway restarts, `broker status` shows `hasToken: false`, and Git receives 503 until you hand the token over again with `broker put`.

## Provider results

After a Git request with the current token, the provider's entry in `broker status` shows `lastResult`. Replacing or withdrawing the token clears the label.

| Result | Meaning |
| --- | --- |
| `access-rejected` | The provider returned 401 or 403. Check the token's expiry, permissions and any organisation approval. |
| `certificate-rejected` | The gateway rejected the provider's TLS certificate. Check the configured host name and the gateway's trust store. |
| `unreachable` | The gateway did not receive a provider response. Check the host name, connectivity and HTTPS port 443. The gateway refuses loopback, link-local and its own addresses. |
| `repository-unavailable` | The provider returned 404. Check the repository URL and the token's repository access. |
| `request-refused` | The provider returned another non-200 response, including redirects. Check the provider and use the repository's current clone URL. |
| `unexpected-response` | The provider answered without the expected Git media type. Check that the host and URL serve Git smart HTTP. |
| `git-response` | The broker passed through a Git response. Git reports the operation's outcome. |

## Audit file

This section covers capacity and recovery for people running the gateway. The gateway appends Git events as JSON lines. Each event has a schema `version` (currently 1), a UTC timestamp (`at`) and an `event` name. The validated repository URL is `destination`, and `operation` is `info/refs`, `git-upload-pack` or `git-receive-pack`.

| Event | When it is written | Additional fields |
| --- | --- | --- |
| `git-credential-use` | About to contact the provider with a token | `provider`, `destination`, `operation` |
| `git-refused-destination` | Host or organisation is outside the configured scope | `destination`, `operation` |
| `git-refused-missing-token` | Connected provider has no token | `provider`, `destination`, `operation` |
| `git-refused-invalid` | Request does not match the Git endpoint | `host`, if the host name could be validated |
| `git-audit-allowance-full` | The broker must return 503 because an event will not fit in its allowance | `allowance` |
| `git-audit-capacity-summary` | Rotation or orderly shutdown after requests failed for lack of audit space | `allowance`, `blockedRequests`, `recentDestinations` when known |

### Capacity and warnings

The audit file holds up to 16 MiB. It contains no authorization headers or request bodies. Each allowance reserves 16 KiB for a capacity marker and a shutdown summary.

| Allowance in audit events | Field in `broker status` | Space | Requests |
| --- | --- | --- | --- |
| `credential-use` | `credentialUse` | 12 MiB | Requests about to use a token |
| `destination-refusals` | `destinationRefusals` | 3 MiB | Requests outside the connected scope |
| `other-refusals` | `otherRefusals` | 1 MiB | Malformed requests and requests for a Git provider with no token |

Warnings use the allowance name from the event with spaces in place of hyphens. For example, `credential-use` appears as “credential use”.

At 200 bytes per event, the credential-use allowance holds about 62,000 requests. Actual capacity depends on the lengths of repository addresses. A single Git command can make several requests.

The gateway admits four requests per second across all connected destinations, including those without a token, and another 20 per second for malformed and out-of-scope requests combined. Excess requests wait before the gateway reads a token or writes an audit event. Management commands can still run.

At startup, the gateway prints the same audit warnings as `broker status` on standard error. While running, it warns when usage reaches 80% of an allowance and again when an event first fails to fit. Capacity warnings name only the allowance. The gateway also warns when it detects a new audit fault. A listening Git endpoint can still return 503.

An agent can deliberately fill an allowance even with these limits. Repeated requests within scope can stop Git access for every connected provider. Repeated out-of-scope requests can exhaust individual refusal logging. The gateway records a capacity marker and returns 503 for affected requests until rotation. Other allowances remain available. The gateway always syncs credential use to disk before contacting a provider.

When an allowance fills, `broker status` reports `blockedRequests` for that allowance, including the first request that failed to fit. The total includes requests with no identifiable destination. Where available, `recentDestinations` counts requests for the eight most recent distinct repository URLs or validated host names, most recent first. A destination's count starts again if it drops off the list and returns.

Rotation saves these counts in the new file before switching. A failed rotation that leaves the old file in place keeps the counts in memory. An orderly shutdown saves a summary in the active file. Repeated restarts without rotation can exhaust the reserved space, in which case shutdown reports a write failure. After either a rotation or a successful shutdown summary, the next count starts at zero.

For every request blocked by a full allowance, the gateway saves its total in a 16-byte extended attribute on the active file and syncs it to disk. After a crash the gateway recovers that total and the exhaustion marker. The list of recent destinations starts empty. A completed summary changes the allowance byte count, so the gateway ignores the old total when it reads the file again.

### Recover Git access

If Git reports an audit failure, run `broker status` and check the `audit` object.

- If `moved: true`, the active file was moved, replaced or deleted. Restore the original file to its configured path to resume logging without restarting.
- If the original is gone, leave the path vacant and rotate while the gateway still has the file open. The gateway copies the records into the archive and creates a new active file. It refuses to overwrite a replacement file. Stopping the gateway first can lose the deleted file's records.
- If an allowance shows `countSyncFailed: true`, check free space, disk errors and support for user extended attributes. The total may be incomplete after a crash. Rotate to save the available counts. The affected requests still fail with 503.
- If `archiveCheckFailed: true`, check access to the audit directory before relying on `archivePending`.
- If `directorySyncPending: true`, check whether the filesystem can sync the audit directory. Git requests retry that sync and return 503 while it continues to fail.
- An audit `problem` blocks Git while DNS and forwarding continue. Check for malformed records, unsupported versions or events, or a file over 16 MiB. The gateway trims an incomplete final line on startup. If a sync fails after a write, it attempts to roll back the append and refuses the request.
- If no problem or exhausted allowance appears, check free space and write permissions on the audit volume. Once writes succeed again, the next request can proceed without rotation.

### Rotate the audit file

If `archivePending: true` appears in status, collect the previous file and move it off the audit volume before rotating again. On Proxmox, ask the server administrator to do this. The gateway retains only one archive and never overwrites it.

For an exhausted allowance or an audit `problem`, use `broker rotate-audit` through the management channel. It preserves the previous file and keeps tokens in memory.

```sh
podman exec example-gateway \
  prompt-jail-gateway broker rotate-audit /run/prompt-jail/credentials.sock
```

The command prints the archive path, which ends in `.previous`. If a crash leaves the active path and archive pointing to the same file, startup removes the redundant archive link and resumes appending to the active file.

If the gateway installs a new file but cannot confirm the directory change reached disk, the command prints the archive path and warns on standard error. Check `directorySyncPending` before using Git.

If rotation fails before it prints an archive path, check for an uncollected archive or a replacement at the active path. Check disk space, filesystem I/O errors and directory write permissions. The filesystem must support hard links and directory sync. Recovery of a missing file also requires an atomic rename that refuses to overwrite an existing file.

### Unattended collection

The credential broker writes its own file on the audit volume. The collector will also need to collect separate files for other runtime events such as refused host names and SSH connections. [Proposed audit handoff](adr/0024-credential-broker-audit-handoff.md)

Before [#22](https://github.com/grauzone-labs/prompt-jail/issues/22) enables unattended use of the credential broker, [#14](https://github.com/grauzone-labs/prompt-jail/issues/14) must provide collection and acknowledgement through the management channel. The collector needs to check `archivePending` and the per-allowance `exhausted` flags, preserve uncollected records and reclaim space after acknowledgement.

The workstation CLI will collect runtime events into its audit log and record the developer’s actions, including token handover, replacement, withdrawal and audit rotation. Today the gateway does not record manual `put`, `delete` or `rotate-audit` commands. [ADR 0010](adr/0010-audit-log-from-two-sources.md)
