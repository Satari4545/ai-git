# Changelog

## v0.3.0 (2026-12-19)

### Context retrieval

- `agit why <path>[:<line>|:<start>-<end>] [-n N] [--json]` shows the
  intent, decisions, risks, and next steps recorded on the commits that
  shaped a file (via `git log --follow`) or a line range (via `git blame`),
  newest first. Commits without AGIT context are skipped; `--json` emits a
  stable `agit.why.v0` schema.
- MCP tool `get_context_for_files` returns the same JSON for a list of paths
  so agents can check recorded rationale before modifying code.
- New `agit context export [<base>..<head>|<commit>] [--output <file>]`
  writes context as [Agent Trace](https://agent-trace.dev/) v0.1.0 records
  (JSONL, one per commit with a note), validated against the published
  schema. Line ranges come from the commit's diff hunks. Files named in an
  agent's `activeFiles` are attributed `mixed`, all others `unknown`; agit
  never claims `ai` or `human`. Text is redacted whatever `agit.redact`
  says, and no diff content is exported.

### Context survives rebases and squash merges

- `agit init` adds `refs/notes/agit` to `notes.rewriteRef` (additive and
  idempotent), so `git commit --amend` and `git rebase` keep context notes.
  `agit doctor` warns when it is missing.
- Every note reader (checkout restore, `agit context log`, `agit debug`, MCP
  `get_history`) now accepts notes holding several concatenated JSON objects,
  which is what a squash/fixup rebase or a union notes merge produces. The
  newest context stays primary under the existing keys, and all folded
  contexts are listed in a new additive `carriedFrom` field. Single-object
  notes read exactly as before.
- New `agit context carry <base>..<head> --onto <commit> [--dry-run]
  [--push <remote>]` copies a range's notes onto a squash or rebase merge
  commit as one combined note. It is idempotent and merges with an existing
  note. It reports commits whose `Agit-Context-ID` trailer has no note, and
  `--push` syncs and pushes the notes, retrying on concurrent updates.
- Rebase merges get one note per commit. GitHub's "Rebase and merge"
  creates one new commit per PR commit. Before, carry folded every note onto
  the last of them. `agit context carry <base>..<head> --onto-range
  <newbase>..<newhead>` pairs each original commit with its rebased commit:
  first by `git patch-id --stable`, then by author, author date, and subject,
  for commits whose patch changed while rebasing. A `fixup!`/`squash!`
  commit joins the commit it names. Other unmatched commits, such as dropped
  ones, fold onto the last rebased commit, with a message. The target range
  must be a linear chain of single-parent commits.
- `agit context carry <base>..<head> --merged <commit>` reads the commit
  graph to tell a merge commit (nothing to carry), a squash (one combined
  note), and a rebase merge (one note per rebased commit) apart. When it
  can't verify a rebased range, it falls back to one note on `<commit>`. The
  Action now uses it with `merge_commit_sha`.
- A carried note with a single context keeps that context's `contextID`, so
  it still matches the `Agit-Context-ID` trailer a rebase keeps. Carrying
  skips targets that already hold the source contexts by context ID,
  including notes git copied during a local rebase. It plans every note
  before writing any.
- New `agit context summary <base>..<head> [--markdown|--json]` renders a
  redacted, size-capped PR context summary. The Markdown starts with
  `<!-- agit-context -->` so a bot can update one comment in place. Note
  text and commit subjects are escaped as hostile input. They can't
  @mention anyone, reference issues (`#123`, `GH-123`), add links, images,
  autolinked URLs, HTML, or math, or break out of the table, code spans, or
  `<details>` block. Backslash and HTML-entity tricks are escaped too, and
  bidirectional-override characters are removed.
- New composite GitHub Action (`.github/actions/agit-context`) and an example
  workflow (`examples/github-actions/agit-context.yml`). The action comments
  the PR summary and carries notes onto squash/rebase merge commits. It
  updates only a marker comment its own token wrote, so a user can't hijack
  it by posting the marker.
- Fork PRs: a new example workflow
  (`examples/github-actions/agit-context-fork.yml`) runs on
  `pull_request_target` and never checks out or runs PR code. It checks out
  the base repository, installs a pinned agit, and fetches the fork's
  `refs/notes/agit` as data. That fetch is https-only, fsck-checked, sends no
  token, and lands in a tracking ref that is never pushed. The workflow then
  posts the summary comment with least-privilege job permissions. Carrying a
  fork's notes on merge is opt-in (`AGIT_CARRY_FORKS=true`, action input
  `carry-forks`), because the fork owner can rewrite notes after review. The
  same-repo workflow now skips fork PRs.

### Plain `git commit` capture

- `agit hooks install|uninstall|status` manages a `post-commit` and a
  `commit-msg` hook (honors `core.hooksPath` and worktrees). An existing sh
  hook gets a delimited `# >>> agit >>>` block. agit refuses to edit hooks in
  other languages, and still installs the other hook. Uninstall removes only
  what agit added.
- The `post-commit` hook runs `agit hook post-commit`. After a plain
  `git commit`, it attaches fresh, unused agent context to `HEAD` as an AGIT
  note (no amend, no provider call). The hooks never fail the commit. Commits
  made by `agit commit` are skipped (`AGIT_COMMIT_IN_PROGRESS`).
- The `commit-msg` hook (`agit hook commit-msg`) gives those commits the
  `Agit-Context-ID` trailer `agit commit` adds, so an unpushed note shows up
  as missing instead of the commit looking context-free. It computes the note
  before the commit exists and saves it to `.agit/state/pending-note.json`;
  `post-commit` attaches exactly that note, and only to a commit carrying its
  trailer and tree, so the trailer always names the attached note. It adds no
  trailer when there is no fresh, unused context, when the message is empty
  (the commit still aborts) or already has a trailer, or during a merge or
  rebase. A note left by an aborted commit is discarded. With `--no-verify`
  git skips `commit-msg`, and `post-commit` attaches the note without a
  trailer.
- Notes record `attachedBy` (`agit-commit` or `post-commit-hook`).
- `agit init` suggests installing the hooks. `agit doctor` warns when the
  `post-commit` hook is missing, and when it is installed without the
  `commit-msg` hook.

### Context consumption

- Agent context is attached to one commit only. A second commit in the
  freshness window no longer reuses the previous commit's intent.
  `agit commit` treats used context as missing, except after a provider
  refresh or for `--amend` of the commit that consumed it.
- Consumption is tracked in `.agit/state/consumed.json`, keyed on a digest of
  `current.json`. Recording new context makes it attachable again.
- `agit context status` and MCP `get_context_status` report
  `activeContextConsumed`, `consumedBy`, and `consumedAt`.

### Claude Code plugin

- This repo is now a Claude Code plugin marketplace:
  `/plugin marketplace add Satari4545/ai-git`, then
  `/plugin install agit@ai-git`. The plugin (`plugins/agit`) bundles the agit
  MCP server, the checkout-context `SessionStart` hook, `/agit:why`, and a
  skill that has Claude call `get_context_for_files` before editing and
  `record_context` before committing. It needs `agit` on `PATH`; without it
  the hook exits 0 with no output.
- `agit bridge claude-code hook --plugin` is the plugin's hook. It prints
  nothing while the native hook from `agit bridge claude-code install` is
  registered, so a session gets the summary once.
- `agit doctor` has a "Claude Code plugin" check that warns when the plugin
  is enabled alongside the native hook or an agit server added with
  `claude mcp add`. "bridge configured" passes without a bridge when the
  plugin is enabled.

### Fixes

- Notes sync no longer loses context. `agit init` used to configure
  `+refs/notes/agit:refs/notes/agit`, so a plain `git fetch`/`git pull`
  replaced local notes with the remote's and silently dropped unpushed
  context. It now configures `+refs/notes/agit*:refs/notes/remotes/<remote>/agit*`
  (a glob, so plain `git fetch` also stops failing with "couldn't find remote
  ref" before the first notes push) and migrates the old refspec in place.
  `agit doctor` fails while the old refspec is configured.
- `agit fetch`/`agit pull` merge remote notes into `refs/notes/agit`
  (fast-forward, else `git notes merge -s union`) instead of force- or
  non-fast-forward-fetching, and merge back local notes a forced refspec
  overwrote. `agit push` no longer fails when a teammate pushed notes first:
  it merges theirs and retries (shared with `agit context carry --push`).
- Readers (checkout restore, `agit why`, `agit context log`, `agit debug`,
  MCP `get_history`/`get_context_for_files`, `agit context summary`) fall
  back to `refs/notes/remotes/*/agit` for commits with no local note, so a
  teammate's context is visible right after a plain `git fetch`. The restored
  checkout context gains an additive `noteRef` field when it came from there.
- `agit init` (and the first `record_context` in a repo) adds `.agit/` to
  `.git/info/exclude`, so `git add .` can no longer commit agit's local agent
  state. A `.gitignore` rule that already covers it is respected, and the
  tracked `.gitignore` is never modified.
- `agit commit` parses clustered short options as git does (`-am "msg"`,
  `-sm msg`, `-amsg`, `-sF file`). It no longer appends the agent's suggested
  message as a second paragraph to a message given that way. It also no
  longer adds `-m` next to `-F`/`-C`/`-c`, which git rejects.
- Windows: agent CLIs installed by npm (`codex.cmd`, `claude.cmd`,
  `gemini.cmd`, `opencode.cmd`, `pi.cmd`) now receive commit-time provider
  prompts and checkout feed prompts intact. Before, Windows ran these
  batch-file shims through `cmd.exe`, which cut every prompt at its first
  newline. The feed then sent only its one-line preamble with none of the
  restored context, and still reported success. agit now reads the npm shim
  and runs the `node.exe` script behind it directly. It understands the
  current npm layout and the older npm, yarn and pnpm layout. A batch file it
  cannot resolve is still run for plain arguments, but never for a prompt or
  any argument `cmd.exe` would interpret. In that case the feed fails with a
  warning and the checkout still succeeds.
- **Security (Windows):** passing arguments through `cmd.exe` let `&`, `|`,
  `<`, `>`, `^`, `%VAR%` and quotes in them run as commands. Feed prompts
  carry context from Git notes, which teammates can write and push. A
  single-line argument such as `"&echo PWNED>marker&"` ran its embedded
  command in tests. Released feed prompts were not exploitable through note
  text only by accident: the note sits after the first newline, where
  `cmd.exe` stopped reading, and Go's JSON encoder escapes `&`, `<` and `>`.
  `%`, `^` and `|` were not escaped. Agent arguments no longer pass through
  `cmd.exe` at all, except plain ones as described above.

- No implicit agent bridge. With `agit.bridge` unset, agit no longer falls
  back to Codex, so `agit checkout` never runs `codex exec resume` (a model
  call) for a user who has Codex installed but never configured agit. The
  checkout feed only runs after `agit bridge <agent> install`. Repos whose
  `agit.contextCommand` was written by a bridge install
  (`agit bridge <agent> provider`) keep working: the bridge is inferred from
  it. `agit checkout --feed-context` without a bridge prints the install
  hint; `agit doctor` reports no bridge as WARN (not FAIL) and SKIPs the
  per-bridge checks.
- The note's `logicState` now gets the same secret redaction as
  `agentContext` (respecting `agit config redact on|off`) and size caps:
  intent 500 runes, `AGIT_SYSTEM_PROMPT` 2000, `git status --short` and the
  diffstat 4000 each. This covers `agit commit` and the post-commit hook. It
  runs before the context ID is hashed, so the `Agit-Context-ID` trailer
  still matches the stored note. The JSON shape is unchanged, and file paths
  are never rewritten.
- The MCP server's `serverInfo.version` reports the build version (the same
  value as `agit --version`) instead of a hardcoded `0.1.0`.
- `scripts/build-release.ps1` builds `agit-windows-arm64.exe` (and its
  `.sha256`), so a local release has every asset the npm installer can ask
  for, the same set the release workflow builds. It also fails on a broken
  `go build` and restores `GOOS`/`GOARCH` even on failure. New `-OutputDir`
  and opt-in `-Sign` options; `-Sign` adds the cosign `.sig`/`.pem` files the
  workflow publishes. Both builders now write `.sha256` files that name the
  bare asset, so `sha256sum -c` works on downloaded assets.
- The Homebrew formula template declares `license "AGPL-3.0-only"` and the
  real homepage (https://github.com/Satari4545/ai-git). Its `brew test` now
  expects `agit vX.Y.Z`, which is what release builds print. A test keeps
  the installer, both release builders, and the formula on the same asset
  names.
- File names with non-ASCII characters were stored as git's C-quoted
  escapes (`"src/\303\274.go"`, quotes included) in `logicState` and the
  MCP resources, so `agit why`, `agit context log` and `get_history`
  showed agents names that don't exist. agit now records the real names.
- `.agit/state/` was resolved against the working directory, so an MCP
  client started in a subdirectory (Claude Code or Codex launched in
  `web/app`) recorded context where the post-commit hook never looked, and
  plain `git commit` silently dropped it. All local state now lives at the
  work tree root.
- The MCP server follows the spec it advertises (2024-11-05 through
  2025-06-18): it answers `ping`, echoes the client's `protocolVersion`
  when supported, reports an unknown tool as -32602 naming the tool, and
  reports failures while running a tool as a result with `isError`, which
  the model can read, instead of a JSON-RPC error.
- The MCP server answers valid JSON that isn't a request object (an array,
  a scalar, `null`, no `method`, a null or non-scalar `id`) with -32600
  (invalid request) instead of -32700, which now means invalid JSON only.
  Blank lines get no answer, and request ids round-trip exactly.
- `get_git_state` reported `head: "HEAD"` in a repo with no commits and a
  `remoteHead` for branches never pushed, and `record_context` stored
  `baseCommit: "HEAD"` before the first commit. Unresolved revisions are
  now empty. `get_git_state` and `agit context status` also printed the
  origin URL verbatim, leaking credentials embedded in it
  (`https://user:token@host`); it is now redacted.
- The Claude Code `SessionStart` hook printed the whole restored note,
  `logicState` included, as JSON: about 22,600 characters for a context
  at agit's own limits, over Claude Code's 10,000-character hook cap,
  past which Claude sees only a file path and a short preview. The hook
  and `.agit/state/claude-code-feed.md` now carry a compact Markdown
  summary (commit, branch, subject, agent, intent, decisions, risks, next
  steps, files, folded contexts), capped at 8,000 characters with a
  pointer to MCP `get_context` for the rest.
- `agit commit` with a provider whose CLI isn't installed (a bridge
  without its agent CLI, or a command the shell can't find) now commits
  with fresh, unused context the agent recorded through MCP, with a
  one-line warning. With no such context it fails as before. Other
  provider failures (errors, timeouts, bad output) still fail the commit.
- MCP `get_context`, `agit mcp get-context`, the checkout feed, `agit why`,
  `agit context log`, and MCP `get_history` / `get_context_for_files`
  redact notes on the way out, whatever `agit.redact` says, because
  the note may be a teammate's written without redaction or by an older
  agit. The JSON shape is unchanged, and the stored note is untouched.
- `package.json` declares the license as the SPDX id `AGPL-3.0-only`
  instead of the deprecated `AGPL-3.0`.
- `agit commit -a`, `agit commit <path>` (also `-i`, `-o` and
  `--pathspec-from-file`) and `agit commit --amend` recorded the wrong file
  list, status and diffstat in `logicState`. agit read the index before git
  staged anything, so `-a` recorded only what was already staged (often
  nothing) and a pathspec commit recorded unrelated staged files. agit now
  replays the staging `git commit` will do in a temporary copy of the index
  (your index is never written) and records what the commit contains. An
  `--amend` is compared with the parent of the commit it replaces.
- `agit commit -m <msg> -- <path>` failed: agit appended its trailer (and
  the suggested message) after `--`, where git reads them as pathspecs.
  agit's options now go before `--`.
- `agit fetch --all` and `agit pull --all` synced notes from `origin` only.
  They now sync every remote whose fetch refspecs bring agit notes and print
  each remote they skip (no notes refspec, or `remote.<name>.skipFetchAll`).
  `agit fetch --multiple` and remote groups sync each of their remotes.
  Without a remote argument, `agit fetch`/`agit pull` use the remote git
  fetched from (`branch.<name>.remote`, the only remote, else `origin`) and
  `agit push` the one git pushed to (`branch.<name>.pushRemote`,
  `remote.pushDefault`, then the same), instead of always `origin`.
  `agit push --repo=<remote>` is honored, and value-taking flags such as
  `-j 4` or `-o <option>` are no longer mistaken for the remote name.
- New `agit init --remote <name>` adds the notes refspec to the named
  remotes only, for fork setups where `upstream` is added after
  `agit init`.

### Docs and help

- `agit --help` groups commands by task (get started, record, read, share,
  configure). The `agit init` quickstart now mentions `agit hooks install`
  and `agit why`.
- New `docs/` (command reference, internals, privacy), plus
  `CONTRIBUTING.md` and `RELEASING.md`.
- The README opens with a short demo GIF (record context, `agit commit`,
  `agit why`). A new `demo` workflow renders it from a VHS tape in
  `docs/demo/`.
- Outside contributions are accepted under a Contributor License Agreement
  (`CLA.md`), so contributed code can ship under both the AGPL-3.0 and the
  commercial license. A CLA workflow asks first-time contributors to sign on
  their pull request.

### Tests

- New end-to-end suite (`e2e/`) that builds `agit` once and drives it as
  users and MCP clients do, over argv and stdio, with local bare remotes,
  sandboxed homes and fake agent CLIs (no real agents, no network). It
  covers onboarding, an MCP client session against every tool, a
  two-user handoff through push/fetch/checkout, squash and rebase carry,
  edge cases (empty repo, detached HEAD, unicode paths, size caps,
  redaction, subdirectories), and the Claude Code hook.

## v0.2.0 (2026-10-02)

First release with the full bridge lineup and handoff UX.

### Agent bridges

- Six bridges: Codex, Claude Code, Pi, Cursor, Gemini CLI, OpenCode.
- `agit bridge <agent> install` wires the agent for context capture
  (`agit commit` asks the agent for fresh context JSON) and checkout feed.
- `agit mcp install <codex|claude|pi|cursor|gemini|opencode>` registers the
  ai-git MCP server with the agent's config.
- Claude Code gets a SessionStart hook that pulls context inside the active
  session; the other bridges feed context through their CLI on checkout.

### Checkout handoff

- `agit checkout` restores the HEAD note into `.agit/state/checkout.json`
  and feeds it to the configured bridge automatically (no prompts, ever).
- Feed behavior is configurable: `agit config checkout-feed
  enable|disable|prompt|status`, with `--feed-context`/`--no-feed-context`
  per-checkout overrides. A failed feed warns and the checkout still exits 0.
- Smart session targeting for Codex and Pi: a pinned session wins, a single
  live session is fed silently, otherwise the most recent session is fed
  with a one-line notice naming it.
- `agit bridge <agent> session list` shows live sessions for the repo with
  recency and a preview; `session set|get|unset` pins one.

### Context capture

- `agit mcp record-context` records structured context (intent, files,
  risks, next steps, decisions, deltas) with secret redaction and size
  limits before it is written.
- MCP tools: `record_context`, `get_context`, `get_git_state`,
  `get_context_status`, `get_history`.
- `agit context log` browses context notes on recent commits, with
  `--json` and path filtering.
- `agit commit` attaches an `Agit-Context-ID` trailer and stores the full
  payload as a git note under `refs/notes/agit`.

### Sync

- `agit push` pushes commits, then pushes ai-git notes.
- `agit fetch` / `agit pull` fetch refs, then fetch ai-git notes.
- `agit init` wires a notes refspec on `origin` so plain `git fetch` also
  carries context notes, and prints the 5-minute handoff loop.

### Operations

- `agit doctor` checks repo setup, notes refspec, bridge, bridge CLI, and
  MCP install, printing PASS/WARN/FAIL per item.
- `agit init` auto-detects installed agent CLIs and suggests the matching
  `agit mcp install` target.
- MCP server hardened: 16 MB message limit, correct JSON-RPC
  notification/error handling; Windows uses `agit.cmd`.
- The npm installer verifies the SHA-256 checksum of every downloaded
  binary and refuses to install on mismatch.

## v0.1.0 (2026-05-10)

Initial release.
