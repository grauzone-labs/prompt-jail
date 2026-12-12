# Maintain the CI checks on main

The "Protect main" ruleset should require two checks from GitHub Actions,
`Go tests on Linux` and `Go vulnerability scan`. GitHub matches the job
names exactly. Coordinate any rename with a repository administrator so
a missing check cannot block every pull request.

## Before merge (pull request author)

On the pull request that introduces the checks, temporarily change the
test command in the [workflow](../.github/workflows/ci.yml) to
`go test -v -count=1 ./...`. In the **Go tests on Linux** log, check for
`--- PASS` beside each case ending in `as_process_1` and no `--- SKIP` lines
in `internal/helper`. Some tests run the [helper as the first process](helper.md#tests)
without that suffix.

Link the log in the pull request, remove `-v` and wait for both
jobs to pass again. If the scan reports a vulnerability, record it on
the issue and stop before merging.

## After merge (repository administrator)

Wait until the workflow is on `main` before requiring either check.
Use Bash with `gh` and `jq` in a fresh directory outside the repository.
Run the following in one shell.

```bash
repo=repos/grauzone-labs/prompt-jail
ruleset=$repo/rulesets/29168777
gh api "$ruleset" > before.json &&
jq '.rules[] | select(.type == "required_status_checks")' before.json
```

Confirm that "Protect main" is active and targets `main` in `before.json`.
If the rule already requires both jobs from GitHub Actions (app ID 15368),
skip to [Dependabot](#dependabot). If the rule exists but differs, reconcile
it manually to preserve other checks. If the read succeeded and printed no
rule, prepare the change below. It adds both checks without requiring every
pull request branch to be up to date with `main`.

```bash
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
policy change. For the initial rollout, record the before and after
JSON on [#69](https://github.com/grauzone-labs/prompt-jail/issues/69).

### Dependabot

The [weekly version updates](../.github/dependabot.yml) have a seven-day
cooldown. Security updates can arrive immediately. In the same shell, run

```bash
gh api --method PUT "$repo/vulnerability-alerts" &&
gh api --method PUT "$repo/automated-security-fixes" &&
gh api --include "$repo/vulnerability-alerts" &&
gh api "$repo/automated-security-fixes"
```

Expect HTTP 204 for alerts and `"enabled": true` with `"paused": false` for
security updates.
