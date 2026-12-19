# Privacy and data handling

ai-git records why code changed, not the conversation that produced it.
Context stays small and structured, and it lives in your own Git repository.
No ai-git server exists, and the `agit` binary makes no network calls of its
own. It runs `git`, plus the agent CLIs you configure.

Treat pushed context notes the way you treat commit messages. Anyone who can
read the remote can read them. On a public repository, they're public.

## What is stored

### In the Git note (shared when you push `refs/notes/agit`)

**`agentContext`** holds what the agent (or you) chose to record. Every field
is redacted and size-capped (see below).

- `provider`, `taskID`
- `repo` (from `remote.origin.url` by default), `branch`, `baseCommit`
- `intentSummary`, `commitMessageSuggestion`
- `activeFiles`
- `plannedDelta`, `actualDelta`
- `decisions`, `risks`, `nextSteps`
- `createdAt`

**`logicState`** is captured by agit from Git at commit time:

- **Changed file names:** `activeFiles` and `mcp.resources`.
- **`gitStatus`:** the output of `git status --short`. This includes the names
  of untracked files that aren't ignored, but never their contents.
- **`diffStat`:** the output of `git diff --stat`, which is file names and
  line counts.
- **The intent**, as described in
  [how-it-works.md](how-it-works.md#logicstate-agitlogic-deltav0).
- **`mcp.systemPrompt`:** the value of the `AGIT_SYSTEM_PROMPT` environment
  variable if set, otherwise `"unknown"`.

The note also holds `contextID`, `attachedBy`, and for combined notes,
`carriedFrom` (copies of the source notes' `agentContext`).

### Locally only (`.agit/state/`, never committed)

- `current.json`: the active context, already redacted.
- `consumed.json`: which commit used it.
- `checkout.json`: the note restored by the last `agit checkout`.
- `claude-code-feed.md`: a compact, redacted Markdown summary of the
  restored note, the same text the Claude Code hook injects.

`agit init` and the first recording in a repo add `.agit/` to
`.git/info/exclude`. That rule is local to your clone. agit never edits your
tracked `.gitignore`.

## What is not stored

- Diff content or file contents.
- Prompts, chat transcripts, tool calls, or model output, except the text an
  agent deliberately puts into the fields above.
- Hidden reasoning or chain-of-thought. Bridge prompts explicitly ask agents
  not to include it.
- Telemetry. agit sends nothing anywhere.

## Secret redaction

Redaction runs on every `agentContext` field before it's written to
`current.json`. The note is built from that file, so the note is redacted too.
At commit time, `logicState`'s intent, `mcp.systemPrompt`, `gitStatus`, and
`diffStat` get the same treatment. Matches become `[REDACTED]`:

| Pattern | Example shape |
| --- | --- |
| PEM private key blocks | `-----BEGIN ... PRIVATE KEY----- ... -----END ... PRIVATE KEY-----` |
| OpenAI-style keys | `sk-` followed by 20 or more characters |
| GitHub tokens | `ghp_`, `gho_`, `ghu_`, `ghs_`, `ghr_`, `github_pat_` followed by 20 or more characters |
| AWS access key IDs | `AKIA` followed by 16 characters |
| Stripe live keys | `sk_live_`, `rk_live_` |
| Slack tokens | `xoxb-`, `xoxa-`, `xoxp-`, `xoxr-`, `xoxs-` |
| Credentials in URLs | `https://user:secret@host`. Only the password is replaced. |
| Credential assignments | `password`, `passwd`, `pwd`, `secret`, `token`, `api_key`, `api-key`, or `apikey` followed by `=` or `:`. The key name stays and the value is replaced. |

This is from a real run in a sandbox:

```console
$ agit mcp record-context --intent "Rotate key; old value token=abc123def456 and ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" --files x.go
Agent context written to .agit/state/current.json
Suggested commit message: Rotate key; old value token=[REDACTED] and [REDACTED]
```

Limits to be aware of:

- **Redaction is pattern-based and best effort.** A secret in an unfamiliar
  format won't be caught.
- **File names are never rewritten** in `activeFiles` and `mcp.resources`,
  because they're how `agit why` finds context. Don't put secrets in file
  names.
- **You can turn it off** per repository with `agit config redact off`
  (`agit.redact=false`). This isn't recommended.
- **`agit context summary` always redacts,** whatever `agit.redact` says,
  because PR comments are a new place for the text to appear. So does
  `agit context export`, which exports only the provider, context ID, and
  intent, plus file paths and line numbers from Git, never diff content.
- **Context handed to an agent is redacted again,** whatever `agit.redact`
  says: MCP `get_context`, `agit mcp get-context`, the checkout feed, and
  the Claude Code session summary. The note on `HEAD` may be a teammate's,
  written with redaction off or by an older agit. The stored note isn't
  changed.

## Size limits

Enforced on `agentContext` before it's written. Truncated text ends in `...`.

| Field | Limit |
| --- | --- |
| `intentSummary`, `commitMessageSuggestion` | 500 characters |
| `plannedDelta`, `actualDelta` | 2,000 characters |
| `provider`, `taskID`, `repo`, `branch`, `baseCommit` | 200 characters |
| Each list (`activeFiles`, `decisions`, `risks`, `nextSteps`) | 20 items, each up to 200 characters. Any overflow becomes a `+N more` item. |
| Whole `agentContext` | 32 KB. The largest text fields shrink until it fits. The record is never dropped. |

Read paths are capped too:

- `agit why` and `get_context_for_files` return at most 50 commits per path
  and accept at most 20 paths per call.
- `get_history` returns at most 50 entries.
- `agit context summary` is capped at 10 items per list and 50 table rows, and
  stays under 60,000 bytes.

## Where context goes

| Action | Data leaves your machine? |
| --- | --- |
| `record_context`, `git commit` with the hook, `agit commit` | No. Local files and local Git objects only. |
| `agit push` | Yes, `refs/notes/agit` goes to the remote you push to. Plain `git push` doesn't push notes. |
| `agit checkout` with the feed on | The restored note is sent to your configured agent CLI. That CLI may send it to its model provider, like any prompt you type. |
| `agit commit` with a provider configured | Runs your agent CLI with a prompt that asks for context JSON. That CLI may call its model provider. |
| `agit mcp serve` | Talks only over stdio to the agent that started it. |
| GitHub Action | Posts a redacted summary as a PR comment, and pushes carried notes to `refs/notes/agit`. |

## Opting out

| Goal | How |
| --- | --- |
| Stop plain `git commit` from attaching notes | `agit hooks uninstall` |
| Commit through agit without agent context | `agit commit --allow-missing-context`. A note with `logicState` is still attached. For no note at all, use plain `git commit` without the hook. |
| Keep context local | Push with `git push` instead of `agit push`, and don't push `refs/notes/agit`. |
| Stop fetching others' notes with plain `git fetch` | `git config --unset remote.origin.fetch refs/notes/agit` |
| Stop handing context to an agent on checkout | `agit config checkout-feed disable`, or `--no-feed-context` for one checkout |
| Remove the Claude Code session hook | Delete the `agit bridge claude-code hook` entry under `SessionStart` in `~/.claude/settings.json`. |
| Remove the Claude Code plugin | `/plugin uninstall agit@ai-git` in Claude Code, or `claude plugin uninstall agit@ai-git`. |
| Remove the note from one commit | `git notes --ref=agit remove <commit>`, then `agit push` (or `git push <remote> refs/notes/agit`) |
| Remove all local notes | `git update-ref -d refs/notes/agit` |
| Remove the notes from a remote | `git push <remote> --delete refs/notes/agit` |

Deleting a remote ref doesn't remove copies that others have already fetched.
Rewriting shared history has the same limitation.
