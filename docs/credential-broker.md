# Credential broker

A connected Git provider gives Git in the agent container access to a host and organisation using a brokered secret. The Git remote points to a dedicated HTTP endpoint on the gateway's internal network. The gateway checks each Git request against the connected provider and authenticates a separate HTTPS request using the token. Provider certificates are verified using the gateway's system trust store. Git receives the provider's Git protocol response. For a provider using a private certificate authority, include its public CA certificate in the gateway's trust store. On Linux, `SSL_CERT_FILE` can point the gateway process at a CA bundle that includes that certificate.

Run the gateway binary directly to try the broker. Starting the sandbox and gateway from the workstation CLI is part of the planned Podman lifecycle. [Issue #22](https://github.com/grauzone-labs/prompt-jail/issues/22)

The project glossary and ADRs describe the gateway, explicit Git endpoint, and token handover. [Glossary](../CONTEXT.md) · [ADR 0002](adr/0002-dns-steered-egress-filtered-by-host-name.md) · [ADR 0009](adr/0009-brokered-secrets-pushed-at-start-in-memory-only.md)

The gateway's DNS and TLS forwarding services are separate from this endpoint. Connecting a Git provider creates no allow-list entry and requires no certificate in the agent container.

## Start the gateway

Keep the provider file, management socket and audit file in gateway-owned paths outside the agent container. Use an absolute socket path in a directory dedicated to that gateway process. Create the directory with mode `0700` and give the gateway user ownership. Put the audit file, a regular file with mode `0600`, on the gateway's audit volume so events survive replacement of the gateway container. Collection and storage of runtime audit events are tracked in [issue #14](https://github.com/grauzone-labs/prompt-jail/issues/14).

The provider configuration is a JSON array with one entry per connection.

```json
[
  {"id":"github-work","kind":"github","host":"github.com","organisation":"example-team"},
  {"id":"enterprise-work","kind":"github-enterprise","host":"git.example.com","organisation":"example-team"},
  {"id":"azure-work","kind":"azure-devops","host":"dev.azure.com","organisation":"example-team"},
  {"id":"azure-legacy","kind":"azure-devops","host":"example-team.visualstudio.com","organisation":"example-team"}
]
```

The `id` identifies the provider in management commands. Use 1 to 63 lower-case ASCII letters, digits and hyphens. Start and end with a letter or digit. Supply the organisation for each connected provider. A host can have multiple connections, each scoped to one organisation.

| Kind | Host |
| --- | --- |
| `github` | `github.com` |
| `github-enterprise` | Your GitHub Enterprise Server host. Subdomains of `github.com` are refused. |
| `azure-devops` | `dev.azure.com` or the legacy `<organisation>.visualstudio.com` host for the configured organisation |

To enable the broker, supply the provider file, management socket and audit file together. Using any broker option without all three is a usage error (exit code 2).

```sh
prompt-jail-gateway --listen 10.89.0.2 \
  --broker-providers /etc/prompt-jail/git-providers.json \
  --broker-socket /run/prompt-jail/credentials.sock \
  --broker-audit /var/log/prompt-jail/git.jsonl
```

The Git endpoint listens for HTTP on port 8081 by default. Set `--broker-port` to choose a different HTTP port. From the agent container, use `http://<gateway>:8081/git/<provider-host>/<repository-path>` as the Git remote. Keep the provider's host and repository path, including any escaped spaces, and omit the provider URL's user information. These remotes use the gateway from the preceding command.

```text
http://10.89.0.2:8081/git/github.com/example-team/project.git
http://10.89.0.2:8081/git/git.example.com/example-team/project.git
http://10.89.0.2:8081/git/dev.azure.com/example-team/Project%20Name/_git/Repo
http://10.89.0.2:8081/git/example-team.visualstudio.com/Project%20Name/_git/Repo
http://10.89.0.2:8081/git/example-team.visualstudio.com/DefaultCollection/Project%20Name/_git/Repo
```

The endpoint serves Git smart HTTP clone, fetch and push. Each request can run for up to 30 minutes. The provider has one minute to start replying after the gateway sends the request.

GitHub repository names can use up to 100 ASCII letters, digits, periods, hyphens or underscores, with an optional `.git` URL suffix. Azure DevOps project and repository names can use up to 64 UTF-16 code units each. [GitHub repository names](https://docs.github.com/en/repositories/creating-and-managing-repositories/creating-a-new-repository) · [Azure DevOps naming restrictions](https://learn.microsoft.com/en-us/azure/devops/organizations/settings/naming-restrictions)

For Azure names, the broker accepts Unicode letters, numbers and marks, ASCII spaces between characters, and the punctuation `.`, `_`, `-`, `'`, `(`, `)`, `&` and `!`. Project names exclude apostrophes. Names must start with a character other than a period or underscore and end with a character other than a period. The broker returns 400 for names outside these rules and records them as `git-refused-invalid` while the refusal allowance has space.

Use the repository's current clone URL because the gateway refuses provider redirects. Set the remote URL explicitly when using the gateway binary. Workstation Git commands and sandbox creation from a repository are tracked in [issue #28](https://github.com/grauzone-labs/prompt-jail/issues/28).

## Manage tokens in a running gateway

Run the gateway binary through the management channel. Pipe a personal access token of 1–4096 visible ASCII characters to `put`. The command removes one final line ending and refuses terminal input. Keep the token out of the provider file, command arguments and environment.

```bash
# On Podman, replace example-gateway with the name of the gateway container.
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

The first `put` hands the token over. A subsequent `put` replaces it, and `delete` withdraws it. A request that already acquired the previous token may finish with it. Status returns the ID and token presence of every connected provider, sorted by ID. With the example configuration, after a restart the response shows all four providers awaiting handover.

```json
[{"id":"azure-legacy","hasToken":false},{"id":"azure-work","hasToken":false},{"id":"enterprise-work","hasToken":false},{"id":"github-work","hasToken":false}]
```

Git receives 400 for an unsupported request, 403 for a host or organisation outside the configured scope, and 503 when the gateway holds no token. A 404 means the provider could not find the repository. A 502 means the provider refused the request, could not be reached, or did not return a Git response. An expired token or insufficient repository permissions can cause a provider refusal. `broker status` reports token presence only. Use `broker put` with a replacement token if the provider rejects the current one.

## Audit file

The gateway appends Git events as JSON lines. Each event has a UTC timestamp (`at`) and an `event` name. The validated repository URL is `destination`, and `operation` is `info/refs`, `git-upload-pack` or `git-receive-pack`.

| Event | When it is written | Additional fields |
| --- | --- | --- |
| `git-credential-use` | About to contact the provider with a token | `provider`, `destination`, `operation` |
| `git-refused-destination` | Host or organisation is outside the configured scope | `destination`, `operation` |
| `git-refused-missing-token` | Connected provider has no token | `provider`, `destination`, `operation` |
| `git-refused-invalid` | Request does not match the Git endpoint | `host`, if the host name could be validated |
| `git-refusals-suppressed` | The gateway reached the refusal logging ceiling | None |

The audit file contains no authorization headers or request bodies. Refusals have a 4 MiB allowance, including space for a suppression marker. The gateway writes the marker when the allowance runs out and continues refusing requests without individual audit entries. Credential-use events have a separate 12 MiB allowance. Restarting the gateway preserves both allowances' usage and any existing suppression marker.

Each file holds up to 16 MiB in total. If the gateway cannot record credential use, it returns 503 before contacting the provider. To reset the two allowances, stop the gateway and move the audit file aside. When the gateway restarts it creates a new file at the configured path with mode `0600`. The management channel must hand over tokens again after restart.
