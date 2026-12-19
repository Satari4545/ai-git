# How ai-git works

ai-git is a thin layer over Git. It stores context in Git objects you already
have and never runs a service.

```text
agent ──record_context (MCP)──▶ .agit/state/current.json      (local, git-excluded)
                                         │
   git commit + hooks (trailer + note) │  or  agit commit (trailer + note)
                                         ▼
                         note on the commit in refs/notes/agit
                                         │
                      agit push / agit fetch (notes travel with the repo)
                                         ▼
  agit why / get_context_for_files ◀── notes ──▶ agit checkout ──▶ .agit/state/checkout.json
                                                         │                 │
                                             feed to the agent      MCP get_context
```

## Local state: `.agit/state/`

These files are transient and local to each clone. `agit init` and
`SaveAgentContext` add `.agit/` to `.git/info/exclude` so `git add .` never
stages them.

| File | Written by | Purpose |
| --- | --- | --- |
| `current.json` | `record_context`, `agit mcp record-context`, provider refresh | The active agent context (`agit.agent-context.v0`). It's already redacted and size-capped. |
| `consumed.json` | `agit commit`, post-commit hook | Records which commit used the active context. It's keyed on a SHA-256 of `current.json`'s bytes, so any new recording is unused again. |
| `pending-note.json` | commit-msg hook | The note whose ID the commit-msg hook just put in the trailer, with the tree it describes. The post-commit hook attaches it to the new commit and deletes it. |
| `checkout.json` | `agit checkout` | The note restored from `HEAD` (`agit.checkout-context.v0`). MCP `get_context` returns it, redacted. |
| `claude-code-feed.md` | the checkout feed with the `claude-code` bridge, `agit bridge claude-code feed` | The compact Markdown summary the Claude Code `SessionStart` hook injects, for manual paste. |

## The note: `refs/notes/agit`

Context is stored as a [Git note](https://git-scm.com/docs/git-notes) on the
commit, in the ref `refs/notes/agit`. Notes are separate Git objects. You can
add them after the commit, and they don't change the commit's SHA. Notes
travel only when that ref is pushed and fetched. GitHub doesn't show custom
notes in its UI.

A note is one JSON object:

| Key | Present | Meaning |
| --- | --- | --- |
| `contextID` | always | `ctx_sha256:<hex>`. See [Context ID](#context-id). |
| `logicState` | always | A snapshot of the Git state that agit captured itself (`agit.logic-delta.v0`). |
| `agentContext` | when context was attached | What the agent recorded (`agit.agent-context.v0`). |
| `attachedBy` | notes written since hooks were added | `agit-commit` or `post-commit-hook`. |
| `carriedFrom` | combined notes only | The source contexts folded into this note. See [carriedFrom](#concatenated-notes-and-carriedfrom). |

New fields are only ever added. Readers ignore keys they don't know, so older
agit versions keep reading newer notes.

### `agentContext` (`agit.agent-context.v0`)

| Field | Type | Source |
| --- | --- | --- |
| `schemaVersion` | string | `agit.agent-context.v0` |
| `provider` | string | The agent name (`claude`, `codex`, ...). Defaults to `manual-cli` from the CLI. |
| `taskID` | string, optional | Ticket or task ID. |
| `repo`, `branch`, `baseCommit` | string | Default to `remote.origin.url`, the current branch, and `HEAD` when the context was recorded. |
| `intentSummary` | string | Required. What the agent was trying to do. |
| `commitMessageSuggestion` | string | Defaults to the intent. |
| `activeFiles` | string[] | Files the agent worked on. |
| `plannedDelta`, `actualDelta` | string | What it planned versus what it did. |
| `decisions`, `risks`, `nextSteps` | string[], optional | Choices made, known caveats, and suggested follow-ups. |
| `createdAt` | RFC 3339 | When the context was recorded. |

### `logicState` (`agit.logic-delta.v0`)

agit captures this itself at commit time. It doesn't depend on what the agent
sends.

| Field | Content |
| --- | --- |
| `agentThinking.intentSummary` | The intent from `--intent`, then `AGIT_INTENT`, then the agent context, then the commit message. The name is historical. It holds no reasoning. |
| `codeReality.activeFiles` | The file names the commit changes, compared with its first parent. `agit commit` works them out before it runs `git commit`, including what `-a`, `-i`, `-o` and pathspecs stage: it replays that staging in a temporary copy of the index, never in yours. An `--amend` is compared with the parent of the commit it replaces. `-p`/`--interactive` record the files staged beforehand. The hooks compare with `HEAD` before the commit, so for `git commit --amend` they list what the amend changed. |
| `codeReality.gitStatus` | `git status --short` (file names and status letters). |
| `codeReality.diffStat` | `git diff --stat` (file names and line counts). This is never diff content. |
| `mcp.resources` | The same file list as `file://` URIs. |
| `mcp.systemPrompt` | `AGIT_SYSTEM_PROMPT` if set, otherwise `"unknown"`. |
| `createdAt` | Capture time. |

## Context ID

`contextID` is `ctx_sha256:` plus the SHA-256 of the compact JSON of
`logicState`. A carried note is different: there, the ID is recomputed over
the whole combined note, excluding `contextID` itself.

`agit commit`, and the commit-msg hook for plain `git commit`, also append
the ID to the commit message as a trailer:

```text
auth: note refresh follow-up

Agit-Context-ID: ctx_sha256:5077d59e48819a413e92db9be213e66e60d4f29cf8b88c99bf6938a123123477
```

The trailer has two uses:

- **It binds the commit to the note.** The commit hash covers the ID.
- **It reveals missing notes.** A commit with a trailer but no note usually
  means the author never ran `agit push`. `agit context carry` and
  `agit context summary` report these commits as `missing-note`.

`agit commit` adds the trailer only when the message comes from `-m`. The
hooks add it to any plain `git commit` that gets context, except with
`--no-verify` (git skips `commit-msg`) and for merges. Those commits get their
note without a trailer; if such a note was never pushed, the commit looks like
it has no context, not like a missing note.

The context ID hashes `logicState`, so it must be known before the commit
exists. The commit-msg hook computes the whole note from the index git is
about to commit, saves it as `.agit/state/pending-note.json`, and appends its
ID. The post-commit hook attaches exactly that note, but only to a commit whose
message carries that trailer and whose tree is the one the note describes.

## One context, one commit

Recorded context describes one unit of work. After a commit uses it,
`consumed.json` marks it as used. The next commit needs a new
`record_context`, or `agit commit --allow-missing-context`. The hook does
nothing in that case. Context is fresh for 10 minutes. After that,
`agit commit` asks for `--allow-stale-context`, and the hook skips it and
prints a one-line hint.

## Concatenated notes and `carriedFrom`

`agit init` adds `refs/notes/agit` to `notes.rewriteRef`. After that,
`git commit --amend` and `git rebase` copy each note to the rewritten commit.
When an interactive rebase squashes or fixes up commits, git concatenates the
notes of the folded commits (`notes.rewriteMode=concatenate`, the default).
`git notes merge -s union` does the same.

Every agit reader parses such a note as one logical note:

- **Keys:** the newest source (by `createdAt`) keeps its top-level keys
  unchanged. Readers that only know the single-object schema still work.
- **`carriedFrom`:** lists every folded context, in source order, with
  duplicates removed. Each entry looks like this:

  ```json
  { "commit": "<sha>", "subject": "<subject>", "contextID": "ctx_sha256:...", "agentContext": { ... } }
  ```

  For sources without `agentContext`, `intent`, `files`, and `createdAt` come
  from `logicState` instead. `commit` and `subject` are present when known.
  They're known for `agit context carry`, but not for notes split out of a
  concatenated blob.

`agit debug` shows how many contexts a note holds.

## Squash and rebase merges

GitHub's squash and rebase merges create new commits on the server, and notes
never follow them. `agit context carry <base>..<head> --onto <commit>` writes
one combined note on the merge commit:

- **Primary keys** come from the newest source note.
- **`carriedFrom`** lists every source commit.
- **`contextID`** is recomputed.

The output is deterministic, so carrying twice changes nothing. An existing
note on the target is merged in. A rebase merge is carried onto its last
rebased commit, not mapped commit by commit.

The GitHub Action in `.github/actions/agit-context` (example workflow:
`examples/github-actions/agit-context.yml`) runs on `pull_request` events:

- **On `opened`, `synchronize`, and `reopened`:** it runs
  `agit context summary` and creates or updates one PR comment, found through
  the `<!-- agit-context -->` marker.
- **On `closed` with a merge:** it runs `agit context carry ... --push`, which
  fetches the remote notes, merges, pushes, and retries on a concurrent
  update. Plain merge commits need no carry.
- **On fork PRs:** it only writes the job summary. The token is read-only, and
  the notes live in the fork.

The workflow needs `contents: write`, `pull-requests: write`, and
`actions/checkout` with `fetch-depth: 0`.

## Sync

`refs/notes/agit` is your local, writable notes ref. No fetch ever
overwrites it. Each remote's notes land in a remote-tracking notes ref,
`refs/notes/remotes/<remote>/agit`, the way branches land in
`refs/remotes/<remote>/*`:

- `agit init` adds the fetch refspec
  `+refs/notes/agit*:refs/notes/remotes/<remote>/agit*`, so plain
  `git fetch`/`git pull` update the tracking ref only. It is a glob so that
  `git fetch` doesn't fail on a remote that has no notes yet. `agit init`
  migrates the old `+refs/notes/agit:refs/notes/agit` refspec, which
  replaced local notes and dropped unpushed context.
- Readers (`agit checkout`, `agit why`, `agit context log`, MCP
  `get_history` and `get_context_for_files`) fall back to the tracking refs
  for commits with no local note, so a teammate's context is visible right
  after a plain `git fetch`.
- `agit fetch` and `agit pull` merge the remote's notes into
  `refs/notes/agit`, from the same remotes git fetched from (with `--all`,
  every remote that has the notes refspec): a fast-forward when possible,
  otherwise
  `git notes merge -s union`, which concatenates the two notes of a commit
  annotated on both sides (read as one note, see
  [carriedFrom](#concatenated-notes-and-carriedfrom)).
- `agit push` runs your `git push`, then pushes `refs/notes/agit` to the
  same remote without forcing. If a teammate pushed notes first, it merges theirs and retries.
  Plain `git push` never pushes notes.

## Provider JSON

A provider (`agit.contextCommand`, or `agit bridge <agent> provider`) must
print one JSON object to stdout. agit accepts these keys and aliases:

```jsonc
{
  "provider": "codex",
  "intent": "Restore context on checkout",              // or intentSummary (required)
  "message": "Restore agit context on checkout",        // or commitMessageSuggestion
  "files": ["internal/agit/checkout.go"],               // or activeFiles
  "planned": "Restore saved context after checkout.",   // or plannedDelta
  "actual": "Added checkout restore and get_context.",  // or actualDelta
  "decisions": ["..."],
  "risks": ["..."],
  "nextSteps": ["..."],
  "taskID": "", "repo": "", "branch": "", "baseCommit": ""
}
```

Bridge prompts ask the agent for exactly this shape and tell it not to include
hidden chain-of-thought. The output goes through the same redaction and size
limits as `record_context`.

## MCP tools

`agit mcp serve` speaks MCP over stdio (protocol `2025-06-18`, `2025-03-26`, or
`2024-11-05`, whichever the client asks for) and exposes six tools. A failure
while running a tool is a result with `isError` that the model can read.
Protocol errors are JSON-RPC errors: -32700 for invalid JSON, -32600 for a
message that isn't a request object, -32601 for an unknown method, and
-32602 for an unknown tool or malformed arguments.

| Tool | Arguments | Returns |
| --- | --- | --- |
| `record_context` | `intent` (required), `provider`, `message`, `files`, `decisions`, `risks`, `nextSteps`, `planned`, `actual`, `taskID`, `repo`, `branch`, `baseCommit` | Saves `.agit/state/current.json`. List arguments are comma-separated strings. |
| `get_context_for_files` | `paths` (required, up to 20; `path`, `path:line`, or `path:start-end`), `maxCommits` (default 10, max 50) | The same JSON as `agit why --json` (`agit.why.v0`). The tool description tells agents to call it before modifying files. |
| `get_context` | none | `.agit/state/checkout.json`, the context restored by the last `agit checkout`. Every string is redacted, whatever `agit.redact` says, because the note may be a teammate's. |
| `get_history` | `n` (default 10, max 50), `branch`, `since` | Context on a branch, newest first: commit, subject, intent, files, decisions, and next steps. |
| `get_context_status` | none | Whether active context is present, fresh, and consumed, plus Git state. The same data as `agit context status`. |
| `get_git_state` | none | Repo, branch, `HEAD`, staged, unstaged, and untracked files, and the remote head. |
