# Enable the CI checks on main

For the repository administrator handling [#69](https://github.com/grauzone-labs/prompt-jail/issues/69).
Wait until both jobs pass on the pull request and the [workflow](../../.github/workflows/ci.yml)
has merged. Requiring a check before it runs can block every pull request.

Before merging, link a hosted test log in the pull request. To collect one,
temporarily add `-v` to the test command. Check that the helper cases ending
in `as_process_1` show `PASS`, remove `-v`, then wait for both jobs again.

## Require both checks after merge

Use Bash with `gh` and `jq` in a fresh directory outside the repository.
The following commands prepare a change to the rules list only. They bind
both checks to GitHub Actions (app ID 15368) and leave the choice of when
to update a pull request branch with its author.

```bash
repo=repos/grauzone-labs/prompt-jail
ruleset=$repo/rulesets/29168777
gh api "$ruleset" > before.json &&
jq -e '
  select(.name == "Protect main" and .enforcement == "active"
         and all(.rules[]; .type != "required_status_checks"))
  | {rules: (.rules + [{
      type: "required_status_checks",
      parameters: {
        strict_required_status_checks_policy: false,
        required_status_checks: [
          {context: "Go tests on Linux", integration_id: 15368},
          {context: "Go vulnerability scan", integration_id: 15368}
        ]
      }
    }])}
' before.json > update.json &&
cat update.json
```

Stop if preparation failed or a status check rule already exists. Inspect
the proposed rules. In the same shell, apply them only if the ruleset still
matches the saved copy. Coordinate with other administrators because GitHub
can accept another edit between the comparison and the write.

```bash
gh api "$ruleset" > current.json &&
cmp before.json current.json &&
gh api --method PUT "$ruleset" --input update.json --silent &&
gh api "$ruleset" > after.json &&
diff -u <(jq -S . before.json) <(jq -S . after.json)
```

Expect a diff (exit status 1). Confirm the two required checks are the only
policy change. Record the before and after JSON on #69.

## Enable Dependabot alerts and security updates

The [weekly version updates](../../.github/dependabot.yml) have a seven-day
cooldown. Security updates can arrive immediately. In the same shell, run

```bash
gh api --method PUT "$repo/vulnerability-alerts" &&
gh api --method PUT "$repo/automated-security-fixes" &&
gh api --include "$repo/vulnerability-alerts" &&
gh api "$repo/automated-security-fixes"
```

Expect HTTP 204 for alerts and `"enabled": true` with `"paused": false` for
security updates.
