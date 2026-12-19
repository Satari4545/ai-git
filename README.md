# ai-git

[![CI](https://github.com/Satari4545/ai-git/actions/workflows/ci.yml/badge.svg)](https://github.com/Satari4545/ai-git/actions/workflows/ci.yml)

ai-git is an open-source CLI that records AI coding-agent context alongside commits. It is dual-licensed under the GNU Affero General Public License v3.0 (see [LICENSE](LICENSE)) and a commercial license (see [COMMERCIAL-LICENSE.md](COMMERCIAL-LICENSE.md)).

The intended flow is:

1. A coding agent records its current context through ai-git's MCP tool.
2. `agit commit` captures the staged Git state.
3. ai-git commits normally, embeds an `Agit-Context-ID` trailer when a commit message is available, and attaches the full context payload as a Git note under `refs/notes/agit`.

New here? Start with [QUICKSTART.md](QUICKSTART.md): 5 minutes to your first agent-to-agent handoff.

## Why This Exists

Commit messages and PR descriptions are useful for humans, but they usually lose the working context an AI coding agent had while making the change. ai-git adds a machine-readable context layer for agents and tools: intent, active files, planned delta, actual delta, decisions, risks, next steps, and branch context.

This direction is supported by recent work on Git-like context management for agents:

- [Git Context Controller: Manage the Context of LLM-based Agents like Git](https://arxiv.org/abs/2508.00031) explores Git-inspired context management for long-running agents.
- [Emergent Mind summary of Git Context Controller](https://www.emergentmind.com/topics/git-context-controller-gcc) summarizes the benchmark gains and agent-memory design.
- [faugustdev/git-context-controller](https://github.com/faugustdev/git-context-controller) is an open-source GCC implementation and useful reference point.

ai-git is not a GCC clone. GCC is agent memory infrastructure; ai-git is a productized Git workflow layer that binds agent context to real commits, checkouts, pushes, and eventually cloud/team timelines.

## Install

ai-git is installed as a public CLI through npm, Homebrew, or direct binary downloads. Public release artifacts are hosted in the public binary repo.

Install with npm:

```sh
npm install -g agentic-git
```

Install from direct binary download:

```sh
# Linux amd64 example
curl -L https://github.com/Satari4545/ai-git-releases/releases/download/v0.1.0/agit-linux-amd64 -o agit
chmod +x agit
sudo mv agit /usr/local/bin/agit
```

Homebrew support should be added after the first tagged release, once release asset checksums are available. A formula template lives at `packaging/homebrew/agit.rb.template`.

## Usage

Set up a repo (wires the notes refspec, keeps notes through amend/rebase via `notes.rewriteRef`, and prints the handoff loop):

```sh
agit init
```

Build the CLI:

```sh
go build -o agit.exe ./cmd/agit
```

Record context manually:

```sh
agit mcp record-context --provider codex --intent "Add MCP install command" --message "Add MCP install support" --files "cmd/agit/main.go,internal/agit/mcp_installs.go" --risks "MCP client config differs by tool" --next-steps "Test install on a clean machine"
```

Check context freshness before committing:

```sh
agit context status
```

Browse context attached to past commits:

```sh
agit context log
agit context log -n 5 -- src/
agit context log --json
```

Ask why code is the way it is before changing it (`git blame` for rationale):

```sh
agit why internal/auth.go            # commits that touched the file (follows renames)
agit why internal/auth.go:42         # git blame for one line
agit why internal/auth.go:10-40 -n 3 # git blame for a range, newest 3 commits
agit why internal/auth.go --json     # stable JSON (schemaVersion agit.why.v0)
```

`agit why` lists the intent, decisions, risks, and next steps recorded on the
commits that shaped that code. Commits without AGIT context are skipped. It
reads local notes only, so run `agit fetch` first to see teammates' context.

Commit with context:

```sh
git add .
agit commit
```

When a context provider is configured, `agit commit` asks that provider for fresh agent context before creating the commit. The provider must print JSON to stdout. ai-git saves that context, uses the suggested message when no commit message is provided, appends an `Agit-Context-ID` trailer when possible, and stores the full payload as a Git note.

Recorded context is attached to one commit only. After a commit consumes it,
the next commit needs new context (`record_context`), or
`agit commit --allow-missing-context`; `agit context status` shows
`Consumed: true` until then. `agit commit --amend` of the commit that consumed
it may reuse it.

### Plain `git commit`

Agents and people often run plain `git commit`. Install the post-commit hook so
those commits get context too:

```sh
agit hooks install     # also: agit hooks status, agit hooks uninstall
```

After each commit the hook attaches the active context as a note on `HEAD`, but
only when that context is fresh (recorded in the last 10 minutes) and not yet
used by another commit. It writes no trailer, never amends the commit, never
calls the agent provider, and never fails or blocks the commit. Commits made
through `agit commit` are skipped by the hook, because `agit commit` attaches
its own note.

The hook lives in the directory git uses for hooks, so `core.hooksPath` and
linked worktrees work. An existing sh `post-commit` hook keeps its content:
agit adds a block marked `# >>> agit >>>` / `# <<< agit <<<`, and
`agit hooks uninstall` removes only that block. agit will not edit a hook
written in another language. Call `agit hook post-commit` from that hook
yourself, or from your hook manager (Husky, lefthook). Ignore its exit status.

Configure a context provider:

```sh
agit config context-provider set "your-agent-context-command"
agit config context-timeout 60
```

Agent bridges are pluggable. List them and install one:

```sh
agit bridge list
agit bridge codex install
```

Installing a bridge sets `agit.contextCommand` (used by `agit commit` to ask
the agent for fresh context JSON) and selects it via `git config agit.bridge`.
Checkout handoff (`agit checkout --feed-context`) feeds the restored context
through the active bridge. To switch agents, run that agent's install (setting
`agit.bridge` by hand only changes the checkout feed, not the provider
`agit commit` asks):

```sh
agit bridge <agent> install
```

Configure the Codex bridge:

```sh
agit bridge codex install
agit mcp install codex
```

With that setup, `agit commit` calls `agit bridge codex provider`, which asks Codex to summarize the current session/repo as strict JSON context before the commit is created. The MCP install lets Codex also call `get_git_state`, `get_context_status`, `record_context`, and `get_context` directly.

If multiple Codex sessions exist, pin the bridge to the right one:

```sh
agit bridge codex session set <session-id>
```

List live sessions for the current repo to pick one:

```sh
agit bridge codex session list
```

With no session pinned, agit reads the bridge's on-disk session store: a
single live session for the repo is fed silently, otherwise the most recent
one is fed with a one-line notice naming it. (Session listing is currently
supported for Codex and Pi; other bridges fall back to their native
latest-session flag.)

### Claude Code

```sh
agit bridge claude-code install
```

This wires `agit commit` to ask Claude Code for context JSON via
`claude -p --output-format json`, selects the bridge, and registers a
native `SessionStart` hook in `~/.claude/settings.json`. After
`agit checkout` restores context, the hook injects it as additional
context at the start of your next Claude Code session in that repo, and
`agit bridge claude-code feed` also writes it to
`.agit/state/claude-code-feed.md` for manual paste.

### Pi

```sh
agit bridge pi install
agit mcp install pi
```

This wires `agit commit` to ask Pi for context JSON via
`pi [--session <id> | --continue] -p ...`, and selects the bridge. After
`agit checkout` restores context, `agit bridge pi feed` (or the automatic
`--feed-context` flow) appends it as a turn to the Pi session, runs one
model turn, and persists it to the session file. Pin the target session
with `agit bridge pi session set <session-id>`; with no session pinned,
Pi's `--continue` resumes the most recent one.

### Cursor

```sh
agit bridge cursor install
agit mcp install cursor
```

This wires `agit commit` to ask the Cursor agent for context JSON via
`cursor-agent -p --trust --output-format text`, and selects the bridge. After
`agit checkout` restores context, `agit bridge cursor feed` (or the automatic
`--feed-context` flow) injects it into the Cursor session via
`cursor-agent --resume <id>`, falling back to `--continue` for the previous
session. Pin the target session with
`agit bridge cursor session set <session-id>`.

### Gemini CLI

```sh
agit bridge gemini install
agit mcp install gemini
```

This wires `agit commit` to ask the Gemini CLI for context JSON via
`gemini -p --output-format text`, and selects the bridge. After
`agit checkout` restores context, `agit bridge gemini feed` (or the automatic
`--feed-context` flow) injects it into the Gemini session via
`gemini --resume <id>`, falling back to `--resume latest`. Pin the target
session with `agit bridge gemini session set <session-id>`.

### OpenCode

```sh
agit bridge opencode install
agit mcp install opencode
```

This wires `agit commit` to ask OpenCode for context JSON via
`opencode run`, and selects the bridge. After `agit checkout` restores
context, `agit bridge opencode feed` (or the automatic `--feed-context`
flow) injects it into the OpenCode session via
`opencode run --session <id>`, falling back to `--continue` for the most
recent session. Pin the target session with
`agit bridge opencode session set <session-id>`.

The MCP install writes OpenCode's native schema (the `"mcp"` key with
`"type": "local"` and an array `command`) to
`~/.config/opencode/opencode.json`, preferring an existing
`opencode.jsonc` in that directory.

Checkout feed is automatic by default: it feeds the restored context to
the configured agent bridge without prompting. A failed feed only prints a
warning; the checkout still succeeds. To choose a different behavior:

```sh
agit config checkout-feed prompt
agit config checkout-feed enable
agit config checkout-feed disable
```

Then:

```sh
agit checkout feature-branch
```

If the checked-out commit has AGIT context, ai-git restores it and feeds it automatically, prompts, or skips feeding based on config. The restored context always stays in `.agit/state/checkout.json`, so `get_context` works even when the feed is skipped or fails.

Override for one checkout:

```sh
agit checkout feature-branch --feed-context
agit checkout feature-branch --no-feed-context
```

Provider JSON shape:

```json
{
  "provider": "codex",
  "intent": "Add checkout context restore",
  "message": "Restore AGIT context on checkout",
  "files": ["cmd/agit/main.go", "internal/agit/checkout.go"],
  "planned": "Restore saved context after checkout.",
  "actual": "Added checkout restore and MCP get_context.",
  "risks": ["GitHub does not display custom Git notes"],
  "nextSteps": ["Add push delta tracking"]
}
```

If no provider is configured, `agit commit` falls back to context previously recorded through MCP. To commit without context, use `--allow-missing-context`.

During commit, ai-git prints progress so provider calls do not look frozen:

```text
agit: preparing commit context
agit: asking agent provider for context (timeout 60s)
agit: refreshed agent context from provider
agit: capturing staged Git state
agit: creating Git commit
agit: attaching context note
```

Suppress ai-git progress messages with:

```sh
agit commit --quiet
```

Checkout with context:

```sh
agit checkout feature-branch
agit mcp get-context
```

When `agit checkout` lands on a commit with an AGIT note, ai-git restores that note into `.agit/state/checkout.json`. Coding agents can read it through the MCP `get_context` tool.

Inspect the context attached to `HEAD`:

```sh
agit debug
```

Check your whole setup (repo, notes refspec, bridge, bridge CLI, MCP install) with PASS/WARN/FAIL per item:

```sh
agit doctor
```

Push commits and ai-git notes:

```sh
agit push
```

Fetch commits and ai-git notes (plain `git fetch` also carries notes after `agit init`, but `agit fetch` works regardless):

```sh
agit fetch
```

Pull commits, then fetch ai-git notes:

```sh
agit pull
```

## Keeping context through rebases and squash merges

Context notes are keyed by commit SHA, so anything that rewrites commits can
strand them. ai-git covers the three common cases:

**Amend and rebase.** `agit init` adds `refs/notes/agit` to `notes.rewriteRef`
(it appends to existing values and is idempotent), so `git commit --amend` and
`git rebase` copy each note to the rewritten commit. `agit doctor` warns when
it is missing. When an interactive rebase squashes or fixes up commits, git
concatenates their notes. Every agit reader (`agit checkout`, `agit context
log`, `agit debug`, MCP `get_history`) parses that as one logical note. The
newest context stays primary under the original keys, and every folded
context is listed in an additive `carriedFrom` field.

**Squash merge and rebase merge on GitHub.** These create new commits on the
server, and notes never follow them. Carry the PR's context onto the merge
commit:

```sh
agit fetch
agit context carry origin/main..my-feature --onto <squash-commit> --dry-run
agit context carry origin/main..my-feature --onto <squash-commit> --push origin
```

`carry` writes one combined note on the target. Its top-level keys come from
the newest source note, so older agit versions still read it. `contextID` is
recomputed for the combined payload, and `carriedFrom` lists
`{commit, subject, contextID, agentContext}` for every source commit. Carrying
is idempotent. An existing note on the target is merged in, not dropped. If
the range is already in the target's history (for example a plain merge
commit), carry does nothing. It also reports commits whose message names an
`Agit-Context-ID` but whose note is missing, which usually means the author
never ran `agit push`. With `--push`, carry fetches the remote notes and
merges them in without discarding local ones, then pushes. If a concurrent
merge pushes first, carry retries.

A rebase merge is carried onto its last rebased commit, not mapped commit by
commit.

**PR summaries.** `agit context summary <base>..<head>` renders the context of
a range for a PR comment (`--markdown`, the default) or automation (`--json`).
It lists intents, decisions, risks, the latest next steps, and a per-commit
table, and it counts commits without context or with unpushed notes. All text
is redacted for common secret patterns and size-capped. The Markdown starts
with the hidden marker `<!-- agit-context -->`, so a bot can update one
comment in place.

**GitHub Actions.** Copy
[`examples/github-actions/agit-context.yml`](examples/github-actions/agit-context.yml)
to `.github/workflows/` in your repo. It uses the composite action in
`.github/actions/agit-context`, which installs agit from npm (the version can
be pinned with `agit-version`). The action:

- posts and updates one context summary comment on `opened`/`synchronize`/`reopened`;
- after a squash or rebase merge, carries the PR's notes onto the merge commit
  and pushes `refs/notes/agit`, retrying on concurrent merges.

It needs `contents: write` and `pull-requests: write`, plus
`actions/checkout` with `fetch-depth: 0`. Fork PRs get a read-only token, and
their notes live in the fork. For a fork PR the action writes the summary to
the job summary only: it posts no comment and carries nothing.

## MCP Setup

Install the ai-git MCP server for your agent (one of `codex`, `claude`,
`pi`, `cursor`, `gemini`, `opencode`):

```sh
agit mcp install codex
```

Install instructions for Claude Code:

```sh
agit mcp install claude
```

The MCP server exposes:

- `record_context` to save active coding-agent context before `agit commit`.
- `get_context` to read context restored by `agit checkout`.
- `get_git_state` to let agents inspect branch, HEAD, staged files, unstaged files, and untracked files before recording context.
- `get_context_status` to let agents inspect active context freshness before committing.
- `get_history` to browse context attached to past commits on a branch.
- `get_context_for_files` to read the decisions and risks recorded for files or line ranges (`{"paths": ["internal/auth.go", "cmd/main.go:10-40"], "maxCommits": 10}`) before modifying them. Same JSON as `agit why --json`.

## Releasing

Create a tagged release from the private source repository:

```sh
git tag v0.1.0
git push origin v0.1.0
```

Or build release binaries locally:

```powershell
.\scripts\build-release.ps1 -Version v0.1.0
```

The build creates these public binary assets in `dist/`:

- `agit-linux-amd64`
- `agit-linux-arm64`
- `agit-darwin-amd64`
- `agit-darwin-arm64`
- `agit-windows-amd64.exe`
- matching `.sha256` checksum files

Upload those binaries and their `.sha256` files to a matching public release in `Satari4545/ai-git-releases`. For version `0.1.0`, create public release tag `v0.1.0` with these assets:

- `agit-linux-amd64`
- `agit-linux-arm64`
- `agit-darwin-amd64`
- `agit-darwin-arm64`
- `agit-windows-amd64.exe`

Do not push source code to `Satari4545/ai-git-releases`; that repository only needs release assets and optional public-facing release notes.

After public binary assets exist, publish the npm package:

```sh
npm publish
```

The npm package downloads the matching binary during `postinstall`. By default, it expects public binaries in `Satari4545/ai-git-releases` at `https://github.com/Satari4545/ai-git-releases/releases/download/<version>/<asset>`. Set `AIGIT_DOWNLOAD_BASE_URL` when testing a different binary host.

To publish a Homebrew tap, copy `packaging/homebrew/agit.rb.template` into a tap repository as `Formula/agit.rb`, replace `VERSION` and the SHA placeholders with the release values, then install with:

```sh
brew tap Satari4545/ai-git
brew install agit
```

## Notes

Git commit hashes are immutable. ai-git stores the full context as a Git note attached to the commit hash. When a commit message is available, ai-git also embeds the context ID in the commit message so the commit hash commits to that context ID.

## License

ai-git is dual-licensed under the GNU Affero General Public License v3.0
(see [LICENSE](LICENSE)) and a commercial license (see
[COMMERCIAL-LICENSE.md](COMMERCIAL-LICENSE.md)). Use it for free under the
AGPL-3.0, or buy a commercial license if you want to use it without the
AGPL-3.0 obligations (for example, inside proprietary software or a hosted
service without disclosing your source).

Copyright (c) 2026 Satari4545. All rights reserved.
