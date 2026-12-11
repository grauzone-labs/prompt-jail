# Credential broker

A connected Git provider gives Git in the agent container access to a host and
organisation using a brokered secret. The Git remote points to a dedicated HTTP
endpoint on the gateway's internal network. The gateway checks each Git request
against the connected provider and authenticates a separate HTTPS request using
the token. Provider certificates are verified using the gateway's system trust
store. Git receives the provider's Git protocol response.

The gateway's DNS and TLS forwarding services are separate from this endpoint.
Connecting a Git provider creates no allow-list entry and requires no certificate
in the agent container.

## Start the gateway

Keep the provider file, management socket and audit file in gateway-owned paths
outside the agent container. The management socket's parent directory must be
owned by the gateway user and private, with mode `0700`. Use a directory
dedicated to that gateway process. Mount the audit file on the audit volume if
events need to survive replacement of the gateway container.

Save the provider configuration as a JSON array, for example:

```json
[
  {"id":"github-work","kind":"github","host":"github.com","organisation":"example-team"},
  {"id":"enterprise-work","kind":"github-enterprise","host":"git.example.com","organisation":"example-team"},
  {"id":"azure-work","kind":"azure-devops","host":"dev.azure.com","organisation":"example-team"}
]
```

The `id` identifies the provider in management commands. Use lower-case ASCII
letters, digits and hyphens. GitHub and Azure DevOps require an organisation.
For GitHub Enterprise Server, omitting `organisation` opens Git repositories
across the configured host. The host can have either a host-wide connection or
organisation-specific connections. Azure DevOps also accepts the legacy
`<organisation>.visualstudio.com` host when configured explicitly.

```sh
prompt-jail-gateway --listen 10.89.0.2 \
  --broker-providers /etc/prompt-jail/git-providers.json \
  --broker-socket /run/prompt-jail/credentials.sock \
  --broker-audit /var/log/prompt-jail/git.jsonl
```

The Git endpoint listens on port 9418 by default. From the agent container, use
`http://<gateway>:9418/git/<provider-host>/<repository-path>` as the Git remote.
Keep the provider's host and repository path, including any escaped spaces, and
omit the provider URL's user information. For example:

```text
http://10.89.0.2:9418/git/github.com/example-team/project.git
http://10.89.0.2:9418/git/git.example.com/example-team/project.git
http://10.89.0.2:9418/git/dev.azure.com/example-team/Project%20Name/_git/Repo
http://10.89.0.2:9418/git/example-team.visualstudio.com/Project%20Name/_git/Repo
```

The endpoint serves Git smart HTTP clone, fetch and push. Redirects from the
provider are refused, so use the repository's current clone URL. The broker is
enabled only when the provider file, management socket and audit file are all
configured.

## Manage tokens in a running gateway

Run the gateway binary through the management channel. Supply a personal access
token on standard input to `put`. The provider file, command arguments and
environment should contain no token.

```sh
prompt-jail-gateway broker put /run/prompt-jail/credentials.sock github-work
prompt-jail-gateway broker status /run/prompt-jail/credentials.sock
prompt-jail-gateway broker delete /run/prompt-jail/credentials.sock github-work
```

The first `put` hands the token over. A subsequent `put` replaces it, and
`delete` withdraws it. A request that already acquired the previous token may
finish with it. Status returns the ID and token presence of every connected
provider. After a restart, each provider reports `"hasToken":false` until the
management channel hands a token over again.

The gateway appends Git credential use and refusals as JSON lines. A destination
event records the validated repository address and operation. The audit file
contains no authorization headers or request bodies. If an event cannot be
recorded, the request fails before the broker contacts the provider.
