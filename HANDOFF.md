# ai-git Handoff

## Product Direction

ai-git is an open-source CLI product for making AI-assisted code changes auditable.

The public npm package is `agentic-git`, but the installed command is `agit`.

Core wedge:

> Git shows what changed. ai-git preserves why it changed.

The near-term MVP should prove that coding agents can reliably record structured context, bind it to commits, restore it on checkout, and eventually sync it to a cloud UI.

## Current Architecture

- `cmd/agit/main.go` is the CLI entrypoint and the `--help` text.
- `internal/agit/commit.go` wraps `git commit`, captures local Git state,
  embeds `Agit-Context-ID`, and stores full context as a Git note under
  `refs/notes/agit`. `attachContextNote` is the single note writer.
- `internal/agit/hooks.go` handles `agit hooks install|uninstall|status`. It
  also implements `agit hook post-commit`, which attaches fresh, unused
  context after a plain `git commit`.
- `internal/agit/consumed.go` enforces one context per commit, using
  `.agit/state/consumed.json`.
- `internal/agit/checkout.go` wraps `git checkout`, restores the `HEAD` note
  to `.agit/state/checkout.json`, and feeds it to the active bridge.
- `internal/agit/why.go` implements `agit why` and the MCP tool
  `get_context_for_files`, a `git blame` for rationale.
- `internal/agit/notes.go` reads notes tolerantly: concatenated notes from a
  rebase squash or union merge become one logical note with `carriedFrom`.
- `internal/agit/carry.go`, `carry_rebase.go`, and `summary.go` implement
  `agit context carry` (one note for a squash, one per commit for a rebase
  merge, `--merged` to detect which) and `agit context summary` (PR
  comment). The GitHub Action is in `.github/actions/agit-context`; fork
  PRs use `examples/github-actions/agit-context-fork.yml`.
- `internal/agit/mcp.go` is the MCP stdio server. Its tools are
  `record_context`, `get_context`, `get_git_state`, `get_context_status`,
  `get_history`, and `get_context_for_files`.
- `internal/agit/mcp_installs.go` handles `agit mcp install` for codex,
  claude, pi, cursor, gemini, and opencode.
- `internal/agit/bridge*.go` defines the `AgentBridge` registry and the six
  bridges (codex, claude-code, cursor, gemini, opencode, pi). Each bridge
  implements provider and checkout feed.
- `internal/agit/privacy.go` handles secret redaction and size caps on every
  context write (`SanitizeAgentContext`).
- `internal/agit/init.go`, `ignore.go`, and `doctor.go` cover setup: the
  notes refspec, `notes.rewriteRef`, `.agit/` in `.git/info/exclude`, and the
  doctor checks.
- `internal/agit/agent.go` writes active agent context to
  `.agit/state/current.json`.
- `internal/agit/push.go` and `fetch.go` push and fetch `refs/notes/agit`
  alongside `git push`, `git fetch`, and `git pull`.
- `internal/state/state.go` captures file names, `git status --short`, a
  diffstat, and the intent into the `logicState` delta, and computes the
  context ID.
- `internal/testutil/` holds the test sandbox (`Main`, `SetHome`) and the fake
  agent CLIs.

User-facing docs: `README.md`, `QUICKSTART.md`, and `docs/` (commands,
internals, privacy).

## Distribution Model

Source is public under a dual license: AGPL-3.0 (`LICENSE`) plus a commercial
license (`COMMERCIAL-LICENSE.md`).

Public distribution uses:

- npm package: `agentic-git`
- command: `agit`
- public binary repo: `https://github.com/Satari4545/ai-git-releases`
- dual license: AGPL-3.0 (`LICENSE`) + commercial (`COMMERCIAL-LICENSE.md`)

The npm installer downloads binaries from:

```text
https://github.com/Satari4545/ai-git-releases/releases/download/<version>/<asset>
```

## Release Flow

See `RELEASING.md`. In short: bump `package.json`, then tag `vX.Y.Z` and push
the tag. The `release` workflow builds, signs, and publishes the binaries to
this repo and to `Satari4545/ai-git-releases`. Only then run `npm publish`.

Status: npm `latest` is still 0.1.0. The v0.2.0 binaries are on GitHub, but
0.2.0 was never published to npm.

## Important Git Notes Behavior

Git notes are not part of the commit object and GitHub does not display custom notes in the normal commit UI.

Current note ref:

```text
refs/notes/agit
```

Manual commands:

```powershell
git notes --ref=agit show HEAD
git push origin refs/notes/agit
git fetch origin "+refs/notes/agit*:refs/notes/remotes/origin/agit*"   # what `agit init` configures; agit fetch/pull merge it
```

The visible GitHub-compatible pointer is the commit message trailer:

```text
Agit-Context-ID: ctx_sha256:<hash>
```

Future cloud UI should resolve that ID to a full context page.

## MVP Priorities

Done: the `record_context` schema (`risks`, `nextSteps`, `taskID`, `repo`,
`branch`, `baseCommit`), `agit context status`, `agit init`, `agit doctor`,
six provider bridges, checkout feed, `agit why` plus `get_context_for_files`,
the post-commit hook, and squash and rebase survival (`notes.rewriteRef`,
`agit context carry`, the GitHub Action).

Next:

1. Ship the unreleased work to npm (see Release Flow status).
2. Add push delta capture:
   - before SHA
   - after SHA
   - commit list
   - changed files
   - diff stat
   - context IDs in the pushed range
3. Keep improving automatic agent context capture as integrations mature.
4. Add cloud sync later:
   - `agit login`
   - `agit sync`
   - context upload
   - push delta upload

## Agent Context Capture Principle

Do not try to capture private chain-of-thought.

Capture structured, auditable working context:

```json
{
  "provider": "codex",
  "intent": "Restore context on branch checkout",
  "message": "Restore AGIT context on checkout",
  "files": ["cmd/agit/main.go", "internal/agit/checkout.go"],
  "planned": "Restore saved branch context after checkout.",
  "actual": "Added checkout restore and MCP get_context.",
  "risks": ["GitHub does not display Git notes"],
  "nextSteps": ["Add push delta tracking"]
}
```

MCP is the best first integration path. Editor extensions can come later.

## Cloud Direction

Do not start by replacing GitHub.

Start with a context cloud:

- stores context objects by `Context-ID`
- stores push delta events
- links back to GitHub/GitLab/self-hosted commits
- optionally fetches diffs through provider APIs when the user opens the UI

Avoid storing full code diffs by default. That creates security and trust issues. Start with metadata and make full diff sync opt-in.

Long-term positioning:

> AI-native Git context and audit trail for teams.

## Known Risks

- Git notes are not visible on GitHub commit pages.
- Users must push/fetch `refs/notes/agit` for note portability.
- MCP tool calling is agent-dependent; the CLI cannot read hidden agent reasoning.
- Public npm install requires the binary release assets to exist before publish.
- Package name is `agentic-git` because `agit`, `aigit`, and `ai-git` are unavailable or blocked on npm.
- Commits that get their note from the post-commit hook carry no trailer. If
  that note is never pushed, nothing reveals that context is missing.
- Checkout feed runs only after `agit bridge <agent> install`; with no
  bridge, context is still restored for MCP `get_context`.

Tests: `go test ./...` covers the commands end to end against real temporary
repos, with fake agent CLIs. CI runs on Ubuntu and Windows. Tests must stay
sandboxed (see `CONTRIBUTING.md`).

## Useful Commands

Record context before commit:

```powershell
go run ./cmd/agit mcp record-context --provider codex --intent "..." --message "..." --files "..."
```

Configure a context provider that `agit commit` calls before committing:

```powershell
go run ./cmd/agit config context-provider set "your-agent-context-command"
```

Ask why a file or line is the way it is:

```powershell
go run ./cmd/agit why internal/agit/commit.go:120
```

Pin Codex bridge to a specific session when multiple sessions exist:

```powershell
go run ./cmd/agit bridge codex session set <session-id>
```

Configure the checkout context feed (automatic by default):

```powershell
go run ./cmd/agit config checkout-feed prompt
go run ./cmd/agit config checkout-feed enable
go run ./cmd/agit config checkout-feed disable
```

Commit with context (or install the hook and use plain `git commit`):

```powershell
go run ./cmd/agit hooks install
go run ./cmd/agit commit
```

Checkout and restore context:

```powershell
go run ./cmd/agit checkout main
go run ./cmd/agit mcp get-context
```

Build local release assets:

```powershell
.\scripts\build-release.ps1 -Version v0.1.1
```

Package dry run:

```powershell
npm pack --ignore-scripts --dry-run
```

Install public npm package:

```powershell
npm install -g agentic-git
agit --version
```
