# Command reference

`agit` is installed by the npm package `agentic-git`. Any command that isn't
listed here goes straight to `git` unchanged, so `agit status` and `agit log`
work as usual. Run `agit --help` for the short version of this page.

- [Setup](#setup): `init`, `mcp install`, `hooks`, `bridge`, `doctor`
- [Recording and committing](#recording-and-committing): `mcp record-context`, `commit`, `context status`, `hook commit-msg`, `hook post-commit`
- [Reading context](#reading-context): `why`, `context log`, `checkout`, `mcp get-context`, `debug`
- [Sharing and merging](#sharing-and-merging): `push`, `fetch`, `pull`, `context carry`, `context summary`, `context export`
- [Configuration](#configuration): `config`, git config keys, environment variables
- [MCP server](#mcp-server): `mcp serve`

---

## Setup

### `agit init [--remote <name>]...`

Sets up the current repository. It's safe to run more than once. If the
directory isn't a git repo yet, `agit init` runs `git init` first.

- For every remote, it adds the fetch refspec
  `+refs/notes/agit*:refs/notes/remotes/<remote>/agit*`, so plain
  `git fetch` also brings teammates' context notes, into a remote-tracking
  notes ref that never overwrites your local `refs/notes/agit`. It migrates
  the old `+refs/notes/agit:refs/notes/agit` refspec, which did overwrite
  local notes, in place. Without any remote, it skips this step.
  `agit fetch` syncs notes either way. With `--remote <name>` (repeatable) it
  configures only the named remotes, for example `upstream` in a fork setup
  where `origin` is your fork. Running `agit init` again after
  `git remote add` works too.
- It adds `refs/notes/agit` to `notes.rewriteRef`. The key is multi-valued, so
  agit appends to it and never replaces existing values. This makes
  `git commit --amend` and `git rebase` keep notes.
- It adds `.agit/` to `.git/info/exclude` unless an ignore rule already covers
  it. Your tracked `.gitignore` is never modified.
- It prints a short quickstart. The quickstart suggests an `agit mcp install`
  target based on the agent CLIs found on `PATH`, and it suggests
  `agit hooks install` when the hook is missing.

`agit init` doesn't install the hook or any MCP config. Those are separate
steps.

### `agit mcp install <target>`

Registers the agit MCP server (`agit mcp serve`) with an agent.

| Target | What it does |
| --- | --- |
| `codex` | Adds `[mcp_servers.agit]` to `~/.codex/config.toml`. |
| `claude` | Prints `claude mcp add --transport stdio --scope user agit -- agit mcp serve` for you to run. It doesn't change any files. |
| `cursor` | Merges an `agit` entry into `mcpServers` in `~/.cursor/mcp.json`. |
| `gemini` | Merges an `agit` entry into `mcpServers` in `~/.gemini/settings.json`. |
| `opencode` | Writes OpenCode's schema (`"mcp"` key, `"type": "local"`, array `command`) to `~/.config/opencode/opencode.json`. If an `opencode.jsonc` already exists there, it writes to that file instead. |
| `pi` | Runs `pi mcp add`. If that fails, it writes `~/.pi/agent/mcp.json` directly. |

On Windows, the server command is the absolute path of the `agit.exe` that ran
the install. MCP hosts start processes without a shell, so a bare `agit`
would not resolve.

### `agit hooks install|uninstall|status`

Manages the two hooks that let plain `git commit` attach recorded context:
`post-commit` attaches the note, and `commit-msg` adds the
`Agit-Context-ID` trailer naming it, as `agit commit` does.

- `install` writes both hooks into the directory git uses for hooks, which
  respects `core.hooksPath` and linked worktrees. The hooks call the absolute
  path of the current `agit` binary and fall back to `agit` on `PATH`.
  - If a sh hook of that name already exists, agit adds a block between
    `# >>> agit >>>` and `# <<< agit <<<` right after its shebang, so your
    script still runs afterwards (a `commit-msg` linter sees the trailer).
  - agit won't edit a hook that isn't a sh script, or one that isn't
    executable. It still installs the other hook and exits non-zero. Call
    `agit hook post-commit` or `agit hook commit-msg "$1"` from your hook or
    hook manager (Husky, lefthook) yourself, and ignore its exit status.
    Without the `commit-msg` hook, commits get the note but no trailer.
- `uninstall` removes only agit's blocks. If agit created a file and nothing
  else remains in it, agit deletes the file.
- `status` shows the hooks directory, whether each hook is installed, and the
  binary it calls.

### `agit bridge`

Bridges connect `agit commit` (provider) and `agit checkout` (feed) to an
agent CLI.

```sh
agit bridge list                              # claude-code, codex, cursor, gemini, opencode, pi
agit bridge <agent> install                   # set agit.contextCommand and agit.bridge
agit bridge <agent> provider                  # ask the agent for context JSON and print it
agit bridge <agent> feed                      # deliver .agit/state/checkout.json to the agent now
agit bridge <agent> session set <id>|get|unset|list
agit bridge claude-code hook [--plugin]       # entry point of the Claude Code SessionStart hook
```

Without a bridge, agit never runs an agent CLI: `agit checkout` restores the
context but feeds nothing.

- `install` sets `agit.contextCommand` to `agit bridge <agent> provider` and
  `agit.bridge` to `<agent>` in the repo's git config. For `claude-code`, it
  also registers a `SessionStart` hook in `~/.claude/settings.json`.
- `claude-code hook` prints a compact Markdown summary of the restored
  context (commit, intent, decisions, risks, next steps, files, folded
  contexts), redacted and capped at 8,000 characters to stay under Claude
  Code's 10,000-character hook limit. It prints nothing when no context was
  restored. `claude-code feed` writes the same summary to
  `.agit/state/claude-code-feed.md`. The [Claude Code plugin](../README.md#claude-code-plugin)
  runs `claude-code hook --plugin`, which prints nothing while the native
  hook is registered in `~/.claude/settings.json`, so a session gets the
  summary once.
- `session` subcommands work for `codex`, `cursor`, `gemini`, `opencode`, and
  `pi`. `session list` is supported for `codex` and `pi` only.
- Feed session choice:
  - A pinned session always wins.
  - For Codex and Pi, the only live session for the repo is used silently. If
    there are several, agit uses the most recent one and prints a notice.
  - Otherwise agit uses the agent's own "latest" flag.

### `agit doctor`

Prints PASS, WARN, FAIL, or SKIP for each of these checks:

- git repository
- notes refspec (FAIL while the old `+refs/notes/agit:refs/notes/agit`
  refspec is configured; `agit init` migrates it)
- `notes.rewriteRef`
- bridge configured (WARN when none, unless the Claude Code plugin is
  enabled; the next two checks then SKIP)
- bridge CLI on `PATH`
- MCP server installed for the active bridge
- Claude Code plugin (SKIP when not enabled; WARN when the native
  `SessionStart` hook or an agit server added with `claude mcp add` is
  also present)
- post-commit hook
- commit-msg hook (WARN when the post-commit hook is installed without it, so
  commits get notes but no trailer; SKIP without the post-commit hook)
- local notes
- restored checkout context

It exits non-zero when any check FAILs.

---

## Recording and committing

### `agit mcp record-context`

Writes the active agent context to `.agit/state/current.json`. Agents do the
same thing through the MCP `record_context` tool. `agit agent write` is an
alias.

| Flag | Field | Notes |
| --- | --- | --- |
| `--intent <text>` | `intentSummary` | Required. |
| `--message <text>` | `commitMessageSuggestion` | Defaults to the intent. |
| `--files <a,b>` | `activeFiles` | Comma-separated. |
| `--decisions <a,b>` | `decisions` | Comma-separated, so items can't contain commas. |
| `--risks <a,b>` | `risks` | Comma-separated. |
| `--next-steps <a,b>` | `nextSteps` | Comma-separated. |
| `--planned <text>` | `plannedDelta` | |
| `--actual <text>` | `actualDelta` | |
| `--provider <name>` | `provider` | Defaults to `manual-cli`. |
| `--task-id <id>` | `taskID` | |
| `--repo <url>` | `repo` | Defaults to `remote.origin.url`. |
| `--branch <name>` | `branch` | Defaults to the current branch. |
| `--base-commit <sha>` | `baseCommit` | Defaults to `HEAD`. |

Every field is redacted and size-capped before it's written (see
[privacy.md](privacy.md)). Writing new context makes it attachable again.

### `agit commit [agit flags] [git commit args...]`

Wraps `git commit` and attaches the context as a note.

1. If `agit.contextCommand` (or `AGIT_CONTEXT_COMMAND`) is set, agit runs it.
   The command must print context JSON to stdout. It times out after 60
   seconds by default. Skip this step with `--no-agent-context`. If the
   provider can't run because its CLI isn't installed (a bridge without its
   agent CLI, or a command the shell can't find), agit warns and uses the
   context recorded through MCP, provided it passes step 2. Any other
   provider failure stops the commit.
2. agit loads `.agit/state/current.json` and refuses to commit when the
   context is:
   - **missing:** override with `--allow-missing-context`.
   - **stale** (older than 10 minutes): override with `--allow-stale-context`.
   - **already used by another commit:** record new context, or pass
     `--allow-missing-context` to commit without it. `--amend` of the commit
     that used the context may reuse it.
3. If you gave no message (`-m`, `-F`, `-C`, or `-c`), agit uses the agent's
   suggested message.
4. When the message comes from `-m` (yours, or the suggestion from step 3),
   agit appends an `Agit-Context-ID: ctx_sha256:...` trailer. With `-F`, `-C`,
   or `-c` it doesn't.
5. After `git commit` succeeds, agit writes the note to `refs/notes/agit`.
   Even with `--allow-missing-context`, a note with `logicState` (file list and
   diffstat) is still attached.

The file list and diffstat in `logicState` are what the commit contains.
With `-a`, `-i`, `-o`, pathspecs, or `--pathspec-from-file`, agit replays the
staging `git commit` will do in a temporary copy of the index before it
captures, so your index is only changed by `git commit` itself. An
`--amend` is compared with the parent of the commit it replaces. With
`-p`/`--interactive`, agit records the files staged beforehand.

Additional agit flags:

- `--intent <text>`: overrides the intent stored in `logicState`.
- `--quiet`: suppresses the progress lines.

All other arguments, including clustered short options such as `-am "msg"`,
go to `git commit`.

### `agit context status`

Shows the repo, branch, `HEAD`, whether active context is present, its age,
and whether it's fresh (10 minutes or less) or consumed (already attached to a
commit). It also shows whether a restored checkout context exists, plus
`git status --short`.

### `agit hook commit-msg <message-file>` / `agit hook post-commit`

Run by the installed hooks; you don't normally call them yourself. They
always exit 0, never call the provider, and never amend. Both skip commits
made by `agit commit` (`AGIT_COMMIT_IN_PROGRESS=1`), which adds its own
trailer and note.

`commit-msg` runs before git creates the commit. It appends an
`Agit-Context-ID: ctx_sha256:...` trailer when all of these are true, and
otherwise leaves the message alone:

- The context is fresh and unused.
- The message isn't empty (an empty message still aborts the commit) and has
  no `Agit-Context-ID` trailer yet.
- No rebase, multi-commit cherry-pick or revert, or merge is in progress.
  `git merge` runs `commit-msg` but not `post-commit`, so a trailer there
  would name a note nobody attaches.

It computes the whole note from the index git is about to commit and saves it
as `.agit/state/pending-note.json`; the context ID in the trailer is that
note's.

`post-commit` runs after the commit. If `HEAD` has no agit note yet and no
rebase or multi-commit pick is in progress:

- When `HEAD`'s message carries the pending note's trailer and `HEAD` has the
  tree the note was computed for, it attaches that note byte for byte. If the
  trailer is there but the tree differs, it attaches nothing and warns, since
  a note under another ID would contradict the trailer.
- Otherwise (no `commit-msg` hook, `--no-verify`, a merge, a message that
  already had a trailer), it attaches the active context without a trailer
  if the context is fresh and unused.

A pending note is used by the next `post-commit` or discarded, so one left by
an aborted commit never lands on a later, unrelated commit. For `--amend`, the
note lists what the amend changed relative to the commit it replaces;
`notes.rewriteRef` (set by `agit init`) then folds the replaced commit's note
into it.

---

## Reading context

### `agit why <path>[:<line>|:<start>-<end>]... [-n N] [--json]`

Shows the context recorded on the commits that shaped a file, directory, or
line range, newest first.

- **Paths** use `git log --follow`, so renames are tracked. Directories use
  `git log`.
- **Line ranges** use `git blame` on the working-tree file, so line numbers
  match what you see in your editor. Lines that aren't committed yet are
  skipped.
- `-n N` / `--max-count N`: the number of commits with context to show per
  path. The default is 10 and the maximum is 50. agit examines at most 200
  commits per path.
- `--json`: prints the stable `agit.why.v0` schema (`results[]`, each with
  `commits[]` holding `commit`, `subject`, `contextID`, `provider`, `intent`,
  `decisions`, `risks`, `nextSteps`, and `activeFiles`).
- Use `--` before paths that start with `-`.
- If a path can't be resolved, that path gets an `error` field and the others
  still print. The command exits non-zero in that case.

`agit why` reads your local notes and, for commits without one, the
teammates' notes a plain `git fetch` brought into
`refs/notes/remotes/<remote>/agit`.

### `agit context log [-n N] [--json] [-- <path>...]`

Lists recent commits (20 by default) with their context. Commits without a
note print `no agit context`. Paths after `--` filter the log the way
`git log -- <path>` does.

### `agit checkout [--feed-context|--no-feed-context] [git checkout args...]`

Runs `git checkout`, then restores the note on `HEAD` into
`.agit/state/checkout.json`. If `HEAD` has no note, agit deletes any old
`checkout.json`.

Then it feeds the restored context to the agent:

- The feed is on by default. Change it with
  `agit config checkout-feed enable|disable|prompt`. The per-checkout flags
  override the config.
- The feed goes to the bridge in `agit.bridge` (or the one inferred from an
  `agit.contextCommand` a bridge install wrote). Without a bridge there is
  no feed; `--feed-context` then prints how to install one.
- A failed feed prints a warning, and the checkout still succeeds.
- `prompt` asks only when stdin is a terminal.

### `agit mcp get-context`

Prints `.agit/state/checkout.json`, the same data the MCP `get_context` tool
returns. Every string in it is redacted on the way out, even when
`agit.redact` is off, because the note may be a teammate's.

### `agit debug`

Prints the agit note on `HEAD`. When the note holds several concatenated
contexts, it says so and shows the merged view.

---

## Sharing and merging

### `agit push [git push args...]`

Runs `git push` with your arguments, then pushes `refs/notes/agit` to the
same remote: the repository argument, else `--repo`, else the remote
`git push` uses by default (`branch.<name>.pushRemote`, `remote.pushDefault`,
`branch.<name>.remote`, the only remote, else `origin`). The notes push is
never forced: if a teammate pushed notes first, agit merges theirs into
yours and retries.

### `agit fetch [git fetch args...]` / `agit pull [git pull args...]`

Runs `git fetch` or `git pull`, then merges the remote's `refs/notes/agit`
into yours (a fast-forward when possible, otherwise
`git notes merge -s union`), if the remote has that ref. Local notes are
never replaced.

The notes come from the remotes git fetched from:

- the remote you name (`agit fetch upstream`, `agit pull upstream main`), or
  each remote of a `remotes.<group>`, or with `agit fetch --multiple` each
  name;
- without one, the remote git uses by default (`branch.<name>.remote`, the
  only remote, else `origin`);
- with `--all`, every remote whose fetch refspecs bring agit notes (the one
  `agit init` configures, or an older one). agit prints each remote it skips
  and why: no notes refspec (add it with `agit init --remote <name>`), or
  `remote.<name>.skipFetchAll`.

### `agit context carry <base>..<head> (--onto <commit> | --onto-range <newbase>..<newhead> | --merged <commit>) [--dry-run] [--push <remote>]`

Copies the notes of the commits in `<base>..<head>` onto the commits a squash
or rebase merge created. (An empty side of a range means `HEAD`.) Give
exactly one target:

- **`--onto <commit>`** writes one combined note on `<commit>`, typically a
  squash commit. The newest source note's top-level keys stay primary, and
  `carriedFrom` lists every source. With several contexts, `contextID` is
  recomputed over the combined payload. A single context keeps its ID.
- **`--onto-range <newbase>..<newhead>`** gives each rebased commit its
  original commit's note. The target range must be a linear chain of
  single-parent commits on `<newbase>`. Commits are paired by
  `git patch-id --stable`, then by author, author date, and subject, which
  catches commits whose patch changed during the rebase. A `fixup!`,
  `squash!`, or `amend!` commit without a counterpart joins the commit it
  names. Any other unmatched commit, such as one the rebase dropped, folds
  onto the last rebased commit. carry prints the pairing of each commit
  that has a note, and every fold. It refuses a multi-commit target range
  where nothing matches.
- **`--merged <commit>`** works out how the range was merged into `<commit>`
  (GitHub's `merge_commit_sha`) and acts on it. For a merge commit or
  fast-forward, it does nothing. For a rebase, it uses `--onto-range` over the
  verified chain of rebased commits ending at `<commit>`. For a squash, or
  anything it can't verify, it uses `--onto <commit>`. The GitHub Action uses
  this mode.

All modes share these behaviors:

- **Idempotent.** A target that already holds the source contexts, matched
  by context ID, is left alone. An existing note on a target is merged in,
  not dropped. If the range is already in the target's history (a normal
  merge), carry does nothing. An unreadable note on a target stops the carry
  before anything is written.
- **Missing notes:** carry reports commits whose message names an
  `Agit-Context-ID` but have no local note. `--onto` also checks the
  target's own trailers.
- `--dry-run` (`-n`) prints the notes without writing them. It can't be
  combined with `--push`.
- `--push <remote>` fetches the remote notes, merges them with the local ones,
  and pushes. If a concurrent update rejects the push, carry retries.

### `agit context summary <base>..<head> [--markdown|--json]`

Summarizes a range of commits, such as a PR:

- the providers involved
- intents, decisions, and risks, with duplicates removed
- the next steps from the latest context
- a per-commit table

It counts commits without context and commits with a trailer but no note.
Every string is redacted, even when `agit.redact` is off, and capped in size.
The Markdown output starts with `<!-- agit-context -->` and stays under GitHub
comment limits. Note text and commit subjects are treated as hostile and
escaped: they can't @mention anyone, reference issues, add links, images, or
HTML, or break the table or `<details>` block. `--json` uses the schema
`agit.pr-context-summary.v0`. Its strings are redacted but not
Markdown-escaped, so escape them yourself before you render them.

### `agit context export [<base>..<head>|<commit>] [--format agent-trace] [--output <file>]`

Exports context as [Agent Trace](https://agent-trace.dev/) records, so any
tool that reads that vendor-neutral format can read agit's notes. agit
implements Agent Trace v0.1.0 (RFC) and validates against its published
schema, <https://agent-trace.dev/schemas/v1/trace-record.json>.

- **Range.** `<base>..<head>` exports the commits in the range (at most 500).
  A single revision exports that one commit, not its history. With no
  argument, agit exports the commits on `HEAD` that its upstream doesn't have
  (`@{upstream}..HEAD`), or `HEAD` alone when the branch has no upstream.
- **Output.** One JSON record per line (JSONL) on stdout, or in the file given
  to `--output` (`-o`). A count of records and skipped commits goes to stderr.
  An empty range prints nothing. `agent-trace` is the only format.
- **Records.** agit writes one record for each non-merge commit that has an
  AGIT note, including notes that fold several contexts (`carriedFrom`).
  Commits without a note are skipped. Merge commits are skipped too, because
  their own lines can't be told apart from the lines they merge in.

Fields:

| Agent Trace field | Comes from |
| --- | --- |
| `version` | `"0.1"`. The schema requires major.minor; the spec's examples write `0.1.0`. |
| `id` | A UUIDv5 of the commit and its note. Exporting the same note twice gives the same ID. |
| `timestamp` | The commit's committer date, in UTC. |
| `vcs` | `{"type": "git", "revision": <commit SHA>}` |
| `tool` | `{"name": "agit", "version": <agit version>}`: the tool that generated the record. |
| `files[].path` | Each file the commit added or changed, relative to the repository root. |
| `files[].conversations[].ranges` | The commit's diff hunks: the added or changed lines, 1-indexed and inclusive, numbered as in that commit. |
| `files[].conversations[].contributor.type` | `mixed` or `unknown`. See the attribution rule below. |
| `metadata["com.github.satari4545.ai-git"]` | `contextID`, `provider`, and the redacted `intent`, plus `contexts` (commit, context ID, provider, intent) for each folded context. |

Not set: `model_id` (agit doesn't record the model), conversation `url` and
`related` (agit has no conversation URL), and `content_hash` (optional in the
spec, and agit doesn't read file content). Deleted files, binary files,
submodules, and pure renames have no lines at the commit and aren't listed. A
renamed file with edits lists only its changed lines, under the new path.

**Attribution rule.** agit knows that an agent recorded context for a commit.
It doesn't know who typed each line. So it never claims `ai` or `human`:

- `mixed`: the file is named in the `activeFiles` of context an agent
  recorded for the commit (an exact path, a directory, or a glob pattern),
  from the note or any context it folds. agit can show an agent worked on the
  file, not that it wrote every changed line.
- `unknown`: every other changed file. This includes files in context
  recorded with the CLI's default provider `manual-cli` (a person may have
  written it), files only in `logicState` (that's what `git status` showed,
  not an agent's claim), and notes without `agentContext`.

**Privacy.** Every text field from the note goes through secret redaction,
whatever `agit.redact` says, and the same size caps as the note (provider and
context ID 200 characters, intent 500). Decisions, risks, next steps, and
deltas aren't exported. No diff content is exported: agit keeps only the
line numbers from the diff's hunk headers. File paths come from Git and
aren't rewritten.

---

## Configuration

### `agit config`

```sh
agit config context-provider set <command>|get|unset   # agit.contextCommand
agit config context-timeout <seconds>                  # agit.contextTimeoutSec (default 60)
agit config checkout-feed enable|disable|prompt|status # agit.checkoutFeed (default enabled)
agit config redact on|off|status                       # agit.redact (default on)
```

### Git config keys

All keys are set per repository with `git config`.

| Key | Meaning |
| --- | --- |
| `agit.contextCommand` | Provider command `agit commit` runs (`sh -c` on Unix, PowerShell on Windows). |
| `agit.contextTimeoutSec` | Provider timeout in seconds. |
| `agit.bridge` | Active bridge for the checkout feed. No default: unset means no feed, unless `agit.contextCommand` is a bridge's `agit bridge <agent> provider`. |
| `agit.checkoutFeed` | `true`, `false`, or `prompt`. |
| `agit.redact` | `false`, `off`, `0`, or `no` disables redaction of recorded context. |
| `agit.codexSession`, `agit.cursorSession`, `agit.geminiSession`, `agit.opencodeSession`, `agit.piSession` | Pinned sessions. |
| `notes.rewriteRef` | Set by `agit init` to include `refs/notes/agit`. |
| `remote.<name>.fetch` | `agit init` adds `+refs/notes/agit*:refs/notes/remotes/<name>/agit*`. |

### Environment variables

| Variable | Effect |
| --- | --- |
| `AGIT_CONTEXT_COMMAND` | Overrides `agit.contextCommand`. |
| `AGIT_CONTEXT_TIMEOUT_SEC` | Overrides `agit.contextTimeoutSec`. |
| `AGIT_INTENT` | Intent stored in `logicState` by `agit commit` when `--intent` isn't given. |
| `AGIT_SYSTEM_PROMPT` | Stored verbatim as `logicState.mcp.systemPrompt` (default `"unknown"`). See [privacy.md](privacy.md). |
| `AGIT_CODEX_SESSION_ID`, `AGIT_CURSOR_SESSION_ID`, `AGIT_GEMINI_SESSION_ID`, `AGIT_OPENCODE_SESSION_ID`, `AGIT_PI_SESSION_ID` | Override the pinned session. |

The provider command receives `AGIT_REPO`, `AGIT_BRANCH`, and `AGIT_HEAD` in
its environment.

---

## MCP server

### `agit mcp serve`

Runs the MCP server over stdio. It uses JSON-RPC, one message per line, with
a 16 MB message limit, and speaks MCP 2025-06-18, 2025-03-26 and 2024-11-05
(it answers with the client's version when it supports it). Agents start it
themselves after `agit mcp install`.
For the tool list, see
[how-it-works.md](how-it-works.md#mcp-tools).

## Other

- `agit version` (`-v`, `--version`) prints the version.
- `agit help` (`-h`, `--help`) prints the help text.
