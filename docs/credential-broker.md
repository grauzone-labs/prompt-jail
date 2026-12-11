# Credential broker

A connected Git provider gives Git in the agent container access to a host and
organisation using a brokered secret. The Git remote points to a dedicated HTTP
endpoint on the gateway's internal network. The gateway checks each Git request
against the connected provider and authenticates a separate HTTPS request using
the token. Provider certificates are verified using the gateway's system trust
store. Git receives the provider's Git protocol response. For a provider
using a private certificate authority, include its public CA certificate in
the gateway's trust store. On Linux, `SSL_CERT_FILE` can point the gateway
process at a CA bundle that includes that certificate.

The gateway's DNS and TLS forwarding services are separate from this endpoint.
Connecting a Git provider creates no allow-list entry and requires no certificate
in the agent container.

## Start the gateway

Keep the provider file, management socket and audit file in gateway-owned paths
outside the agent container. Use an absolute socket path in a directory
dedicated to that gateway process. Create the directory with mode `0700` and
give the gateway user ownership. Put the audit file, a regular file with mode
`0600`, on the gateway's audit volume so events survive replacement of the
gateway container.
Collection and storage of runtime audit events are tracked in
[issue #14](https://github.com/grauzone-labs/prompt-jail/issues/14).

The provider configuration is a JSON array with one entry per connection.

```json
[
  {"id":"github-work","kind":"github","host":"github.com","organisation":"example-team"},
  {"id":"enterprise-work","kind":"github-enterprise","host":"git.example.com","organisation":"example-team"},
  {"id":"azure-work","kind":"azure-devops","host":"dev.azure.com","organisation":"example-team"}
]
```

The `id` identifies the provider in management commands. Use 1 to 63
lower-case ASCII letters, digits and hyphens. Start and end with a letter
or digit. Supply the organisation for each connected provider. A host can
have multiple connections, each scoped to one organisation.

| Kind | Host |
| --- | --- |
| `github` | `github.com` |
| `github-enterprise` | Your GitHub Enterprise Server host |
| `azure-devops` | `dev.azure.com` or the explicitly configured legacy `<organisation>.visualstudio.com` host |

```sh
prompt-jail-gateway --listen 10.89.0.2 \
  --broker-providers /etc/prompt-jail/git-providers.json \
  --broker-socket /run/prompt-jail/credentials.sock \
  --broker-audit /var/log/prompt-jail/git.jsonl
```

The Git endpoint listens for HTTP on port 9418 by default. Set `--git-port`
to choose a different HTTP port. From the agent container, use
`http://<gateway>:9418/git/<provider-host>/<repository-path>` as the Git remote.
Keep the provider's host and repository path, including any escaped spaces, and
omit the provider URL's user information. These remotes use the gateway from
the preceding command.

```text
http://10.89.0.2:9418/git/github.com/example-team/project.git
http://10.89.0.2:9418/git/git.example.com/example-team/project.git
http://10.89.0.2:9418/git/dev.azure.com/example-team/Project%20Name/_git/Repo
http://10.89.0.2:9418/git/example-team.visualstudio.com/Project%20Name/_git/Repo
```

The endpoint serves Git smart HTTP clone, fetch and push. Each Git request
can run for up to 30 minutes. Use the repository's current clone URL because
the gateway refuses provider redirects. The broker is enabled only when the
provider file, management socket and audit file are all configured. Set the
remote URL explicitly when using the gateway binary. Workstation Git commands
and sandbox creation from a repository are tracked in
[issue #28](https://github.com/grauzone-labs/prompt-jail/issues/28).

## Manage tokens in a running gateway

Run the gateway binary through the management channel. Pipe a personal access
token to `put` on standard input from the process that has it in memory. Keep
the token out of the provider file, command arguments and environment.

```sh
# Invoke put with standard input connected to the token source.
prompt-jail-gateway broker put /run/prompt-jail/credentials.sock github-work
prompt-jail-gateway broker status /run/prompt-jail/credentials.sock
prompt-jail-gateway broker delete /run/prompt-jail/credentials.sock github-work
```

The first `put` hands the token over. A subsequent `put` replaces it, and
`delete` withdraws it. A request that already acquired the previous token may
finish with it. Status returns the ID and token presence of every connected
provider. After a restart, each provider reports `"hasToken":false` until the
management channel hands a token over again. For example, a connected provider
awaiting handover is reported as `{"id":"github-work","hasToken":false}`.

The gateway appends one JSON line per request. Each event has a UTC timestamp
(`at`) and an `event` name. The validated repository URL is `destination`,
and `operation` is `info/refs`, `git-upload-pack` or `git-receive-pack`.

| Event | When it is written | Additional fields |
| --- | --- | --- |
| `git-credential-use` | About to contact the provider with a token | `provider`, `destination`, `operation` |
| `git-refused-destination` | Host or organisation is outside the configured scope | `destination`, `operation` |
| `git-refused-missing-token` | Connected provider has no token | `provider`, `destination`, `operation` |
| `git-refused-invalid` | Request does not match the Git endpoint | `host`, if the host name could be validated |

The audit file contains no authorization headers or request bodies. If an event
cannot be recorded, the request fails before the broker contacts the provider.
