# AGENTS.md

## Agent skills

### Model routing

At the start of every session, before starting or delegating any task, load and apply the `model-routing` skill when available. Follow its model selection, harness fallback, and session-reuse rules.

### Issue tracker

Issues and specs are tracked in GitHub Issues on `grauzone-labs/prompt-jail` via the `gh` CLI. Before creating or reading tickets, publishing specifications, changing hierarchy, triaging, wayfinding, or completing work, use the operations and mappings in `docs/agents/issue-tracker.md`.

### Triage labels

The default triage vocabulary (`bug`, `enhancement`, `needs-triage`, `needs-info`, `ready-for-agent`, `ready-for-human`, `wontfix`). Before applying triage roles, use `docs/agents/triage-labels.md`.

### Domain docs

Single-context: one root `CONTEXT.md` plus `docs/adr/`. Before exploring domain behavior or naming domain concepts, use `docs/agents/domain.md`.

## Branch naming

Every branch must follow this format:

    feature/<issue-number>-<short-description>

Rules:
- `<issue-number>`: the GitHub issue number, digits only, no `#`.
- `<short-description>`: 2–5 words summarizing the issue, in kebab-case:

  lowercase, words separated by `-`, only a–z, 0–9 and `-`.
  No spaces, underscores, umlauts or special characters.
- Derive the description from the issue title; shorten it, don't copy it verbatim.
- If you don't know the issue number, ask before creating the branch. Never invent one.

Examples:
- Issue #42 "Login button doesn't work on Safari" → `feature/42-fix-safari-login-button`
- Issue #117 "Add dark mode to settings page" → `feature/117-settings-dark-mode`

Wrong:
- `feature/#42-fix-login` (contains `#`)
- `feature/42_Fix_Login` (underscores, uppercase)
- `fix-login` (missing prefix and number)
