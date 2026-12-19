# ai-git

[![CI](https://github.com/Satari4545/ai-git/actions/workflows/ci.yml/badge.svg)](https://github.com/Satari4545/ai-git/actions/workflows/ci.yml)
[![npm](https://img.shields.io/npm/v/agentic-git)](https://www.npmjs.com/package/agentic-git)

**Git shows what changed. ai-git records why, and hands it to the next agent.**

Entire saves the conversation. ai-git saves the decisions, and hands them to
whichever agent touches the code next.

- **Record.** Your coding agent calls the `record_context` MCP tool with its
  intent, decisions, risks, and next steps: a few hundred bytes of structured
  JSON, not a transcript.
- **Attach.** On `git commit`, that context becomes a Git note on the commit
  (`refs/notes/agit`). It's plain Git, with no server and no extra service.
- **Retrieve.** `agit why <file>:<line>` works like `git blame`, but it shows
  the recorded rationale. Agents can ask the same question through MCP
  `get_context_for_files` before they edit, and `agit checkout` hands the
  latest context to your agent.

![Terminal demo: the agent's record_context call, agit commit attaching it to the commit as a Git note and trailer, then agit why showing the intent, decisions, risks and next steps behind auth/session.go](docs/demo/demo.gif)

## See it work

Two agents worked on one file. Codex added sessions, then Claude Code fixed a
redirect loop. The agent normally records context through MCP. The CLI form
below does the same thing, so you can reproduce it. This output is real. It
was captured from a throwaway repo, so your SHAs and dates will differ.

```console
$ agit mcp record-context --provider claude \
    --intent "Stop the login redirect loop when the refresh token has expired" \
    --message "auth: stop redirect loop on expired refresh token" \
    --files "auth/session.go" \
    --decisions "Clear the session cookie before redirecting to /login so the next request starts clean,Refresh at most once per request instead of retrying" \
    --risks "Users with an expired refresh token are logged out instead of silently refreshed" \
    --next-steps "Add a regression test for expired refresh tokens,Check the mobile client handles the 302"
Agent context written to .agit/state/current.json
Suggested commit message: auth: stop redirect loop on expired refresh token

$ git commit -am "auth: stop redirect loop on expired refresh token"
agit: attached context note to db10dd7
[main db10dd7] auth: stop redirect loop on expired refresh token
 1 file changed, 5 insertions(+)

$ agit why auth/session.go
auth/session.go (2 commits with AGIT context, checked 3 commits)

* db10dd7 2026-12-18 auth: stop redirect loop on expired refresh token
  provider:  claude
  intent:    Stop the login redirect loop when the refresh token has expired
  decisions: Clear the session cookie before redirecting to /login so the next request starts clean; Refresh at most once per request instead of retrying
  risks:     Users with an expired refresh token are logged out instead of silently refreshed
  next:      Add a regression test for expired refresh tokens; Check the mobile client handles the 302
  files:     auth/session.go
  context:   ctx_sha256:0a8e47b90ed7...

* c9feb10 2026-12-18 auth: signed-cookie sessions
  provider:  codex
  intent:    Add cookie-based sessions to the auth middleware
  decisions: Signed cookie instead of a server-side store: keeps the service stateless
  risks:     Cookie size limit (4 KB) caps what a session can hold
  next:      Rotate the signing key without logging everyone out
  files:     auth/session.go
  context:   ctx_sha256:ca5af3a47bf6...
```

`agit why auth/session.go:14` narrows the output to the commits that last
touched line 14 (found with `git blame`). `--json` prints the same data in a
stable schema (`agit.why.v0`), and MCP `get_context_for_files` returns that
schema to agents.

## Quickstart (60 seconds)

```sh
npm install -g agentic-git   # installs the `agit` command
cd your-repo
agit init                    # notes fetch refspec, notes survive amend/rebase, .agit/ excluded
agit mcp install claude      # or: codex, cursor, gemini, opencode, pi
agit hooks install           # plain `git commit` now attaches recorded context
```

After that, keep working as usual. The agent records context through MCP, and
you or the agent commit with plain `git commit`. Share the notes with
`agit push`. Plain `git push` does not push notes. A teammate or a later
session runs `agit fetch && agit checkout <branch>`.

- `agit mcp install claude` prints the `claude mcp add ...` command for you to
  run. The other targets write the agent's MCP config directly (see the
  [agents table](#supported-agents)).
- Run `agit doctor` to check the setup. It prints PASS/WARN/FAIL per item.
- Requires agentic-git 0.3.0 or later (`agit --version`). Setting up an
  existing repo from an older version? Run `agit init` once to migrate the
  notes refspec.

A longer walkthrough with a second machine is in [QUICKSTART.md](QUICKSTART.md).

## Supported agents

Every agent below can use the MCP server (`record_context`,
`get_context_for_files`, `get_context`, and more). `agit bridge <agent>
install` adds two optional features:

- **Provider:** `agit commit` asks the agent for fresh context JSON before it
  commits.
- **Checkout feed:** `agit checkout` delivers the restored context to the
  agent.

Checkout never runs an agent unless you picked one: run
`agit bridge <agent> install` to enable the checkout feed. Without a bridge,
context is still restored and readable via MCP `get_context`.

| Agent | `agit mcp install <target>` | Provider command (`agit commit`) | Checkout feed |
| --- | --- | --- | --- |
| Claude Code | `claude`: prints the `claude mcp add` command to run, or use the [plugin](#claude-code-plugin) | `claude -p --output-format json` | `SessionStart` hook in `~/.claude/settings.json` injects a compact summary at the next session start; also written to `.agit/state/claude-code-feed.md` |
| Codex | `codex`: writes `~/.codex/config.toml` | `codex exec resume <session>\|--last` | `codex exec resume` into the pinned, the only live, or the most recent session |
| Cursor | `cursor`: writes `~/.cursor/mcp.json` | `cursor-agent -p --trust` | `cursor-agent --resume <id>`, else `--continue` |
| Gemini CLI | `gemini`: writes `~/.gemini/settings.json` | `gemini -p` | `gemini --resume <id>`, else `--resume latest` |
| OpenCode | `opencode`: writes `~/.config/opencode/opencode.json` (or an existing `.jsonc`) | `opencode run` | `opencode run --session <id>`, else `--continue` |
| Pi | `pi`: runs `pi mcp add`, falls back to `~/.pi/agent/mcp.json` | `pi -p` (pinned session or `--continue`) | appended as a turn to the Pi session |

Pin a session with `agit bridge <agent> session set <id>`. Only Codex and Pi
support `session list`. Any other MCP client can run `agit mcp serve` as a
stdio server. On Windows, agit runs npm-installed agent CLIs through
`node.exe` directly, never through `cmd.exe`.

### Claude Code plugin

The plugin bundles the MCP server, the `SessionStart` hook that injects the
restored checkout context, `/agit:why <file>[:<line>]`, and a skill that has
Claude call `get_context_for_files` before editing and `record_context`
before committing. It runs the `agit` on your `PATH` and doesn't include it.

```text
npm install -g agentic-git                  # in your shell
/plugin marketplace add Satari4545/ai-git   # in Claude Code
/plugin install agit@ai-git
```

From a shell: `claude plugin marketplace add Satari4545/ai-git && claude
plugin install agit@ai-git`. Then run `agit init` and `agit hooks install`
in each repo, as in the [Quickstart](#quickstart-60-seconds).

- **It replaces** `agit mcp install claude` and the hook from
  `agit bridge claude-code install`. If you set those up earlier, remove them:
  `claude mcp remove agit --scope user`, and delete the
  `agit bridge claude-code hook` entry under `SessionStart` in
  `~/.claude/settings.json`. Until then the plugin's hook stays silent, so
  context is injected once, but the MCP tools can appear twice. `agit doctor`
  warns about both. Install the bridge only if you want its `agit commit`
  provider.
- **Without `agit` on `PATH`**, the hook exits silently, `/agit:why` says
  how to install it, and `/mcp` lists the plugin's `agit` server as failed.
- **On Windows**, the plugin starts the server as `agit`. If `/mcp` shows it
  failed, run `agit mcp install claude`, which registers the absolute path of
  `agit.exe`, and turn the plugin's server off in `/mcp`.

## What gets stored

Each note is one JSON object. Here is the real note from the demo
(`git notes --ref=agit show HEAD`):

```json
{
  "agentContext": {
    "schemaVersion": "agit.agent-context.v0",
    "provider": "claude",
    "repo": "https://github.com/acme/shop.git",
    "branch": "main",
    "baseCommit": "c9feb10773455be23ae5b66a23e4d18a61c215bc",
    "intentSummary": "Stop the login redirect loop when the refresh token has expired",
    "commitMessageSuggestion": "auth: stop redirect loop on expired refresh token",
    "activeFiles": ["auth/session.go"],
    "plannedDelta": "",
    "actualDelta": "",
    "decisions": [
      "Clear the session cookie before redirecting to /login so the next request starts clean",
      "Refresh at most once per request instead of retrying"
    ],
    "risks": ["Users with an expired refresh token are logged out instead of silently refreshed"],
    "nextSteps": ["Add a regression test for expired refresh tokens", "Check the mobile client handles the 302"],
    "createdAt": "2026-12-19T03:35:16Z"
  },
  "attachedBy": "post-commit-hook",
  "contextID": "ctx_sha256:0a8e47b90ed7f72e170b8dd253652fd81466424b67b05fca595b7ab43ef50d8a",
  "logicState": {
    "schemaVersion": "agit.logic-delta.v0",
    "kind": "logic_delta",
    "mcp": {
      "systemPrompt": "unknown",
      "resources": [{ "uri": "file://auth/session.go", "name": "auth/session.go", "mimeType": "text/plain" }]
    },
    "agentThinking": { "intentSummary": "Stop the login redirect loop when the refresh token has expired" },
    "codeReality": {
      "activeFiles": ["auth/session.go"],
      "gitStatus": "",
      "diffStat": "auth/session.go | 5 +++++\n 1 file changed, 5 insertions(+)"
    },
    "createdAt": "2026-12-19T03:35:17Z"
  }
}
```

The JSON is reformatted for width. The stored note is pretty-printed with one
item per line.

**Privacy by default:**

- **No transcripts, prompts, or code.** ai-git stores no diff content. The
  note holds what the agent chose to record, plus file names, a `git status
  --short` listing, and a diffstat (line counts).
- **Secrets are redacted** before anything is written: private keys, OpenAI,
  GitHub, AWS, Stripe, and Slack tokens, `password=`/`token=`-style
  assignments, and credentials in URLs. Redaction is on by default, and
  context handed to an agent is redacted again, since it may be a
  teammate's. It's best effort, so treat notes like commit messages.
- **Size-capped:** 500 characters for the intent, 2,000 each for the planned
  and actual delta, at most 20 items of 200 characters per list, and 32 KB per
  context.
- **Local state never gets committed.** `agit init` (and the first
  `record_context`) adds `.agit/` to `.git/info/exclude`.
- **Notes stay where you put them.** No ai-git server exists. Notes leave your
  machine only when you push `refs/notes/agit` (`agit push`).

The full list of what is and isn't stored, the redaction patterns, and how to
opt out are in [docs/privacy.md](docs/privacy.md).

## Feature tour

### `agit why`: blame for rationale

```sh
agit why internal/auth.go             # commits that touched the file (follows renames)
agit why internal/auth.go:42          # git blame for one line
agit why internal/auth.go:10-40 -n 3  # a line range, newest 3 commits with context
agit why internal/auth.go --json      # stable JSON (agit.why.v0)
```

Commits without context are skipped. For each path, `agit why` examines at
most 200 commits and returns at most 50 (10 by default). It also reads the
teammates' notes a plain `git fetch` brought in.

### Handoff on checkout

`agit checkout <branch>` restores the note on `HEAD` into
`.agit/state/checkout.json`, where MCP `get_context` reads it. If you
installed a bridge, it also feeds the note to that agent, unless you turn
that off (`agit config checkout-feed disable|prompt`, or `--no-feed-context`
for one checkout). A failed feed only prints a warning. Without a bridge,
nothing is fed.

### Sharing context with your team

Plain `git fetch`/`git pull` bring teammates' context into
`refs/notes/remotes/<remote>/agit` and never touch your local
`refs/notes/agit`, so unpushed context is safe. agit commands read those
refs right away. `agit fetch`/`agit pull` merge them into your notes, and
`agit push` merges a teammate's notes automatically when theirs landed
first. If you set up agit before this release, run `agit init` once to
migrate (`agit doctor` flags it).

### Survives amend, rebase, and squash merges

- `agit init` sets `notes.rewriteRef`, so `git commit --amend` and
  `git rebase` copy notes to the rewritten commits. When a squash or fixup
  combines notes, ai-git reads them as one merged context.
- GitHub squash and rebase merges create new commits on the server, and notes
  don't follow them. `agit context carry <base>..<head> --merged
  <merge-commit> --push origin` copies the PR's context onto them. A squash
  commit gets one combined note. After a rebase merge, each rebased commit
  gets its own original commit's note.
- The [example workflow](examples/github-actions/agit-context.yml) runs the
  composite action in `.github/actions/agit-context`. On each PR it posts one
  updating context-summary comment (`agit context summary`). After a squash or
  rebase merge it runs the carry for you. PRs from forks use a separate
  [`pull_request_target` workflow](examples/github-actions/agit-context-fork.yml)
  that never runs PR code. See
  [Fork pull requests](docs/how-it-works.md#fork-pull-requests).

### Plain `git commit` with hooks

`agit hooks install` adds `post-commit` and `commit-msg` hooks. After each
commit, they attach the recorded context as a note, named in an
`Agit-Context-ID:` trailer, but only when the context is fresh
(recorded in the last 10 minutes) and not yet used by another commit. It never
blocks or fails a commit and never calls the agent. If you already have a sh
`post-commit` hook, ai-git adds a delimited block to it, and
`agit hooks uninstall` removes only that block.

### `agit commit`

`agit commit` wraps `git commit`. If a provider is configured, it first asks
the agent for fresh context. It refuses to commit when context is missing,
stale (older than 10 minutes), or already used by another commit. Override
with `--allow-missing-context` or `--allow-stale-context`. When the message is
given with `-m` or comes from the agent's suggestion, `agit commit` appends an
`Agit-Context-ID:` trailer, so the commit hash itself commits to the context
ID. Commits made through the hooks get the same trailer (not with
`--no-verify`).

## How is this different?

Several tools now record what AI agents did in Git. They answer different
questions, and some can be used together.

- **[Entire](https://github.com/entireio/cli) (Checkpoints)** captures agent
  sessions: prompts, transcripts, and files touched. It stores them in Git
  alongside your branch, linked from commits, and you browse them on
  entire.io. Choose Entire if you want the full session record. ai-git keeps
  a short, structured record (intent, decisions, risks, next steps) that's
  small enough to push to a shared remote, and it focuses on handing that
  record to the next agent: `get_context_for_files` before an edit, and the
  feed on checkout.
- **[git-ai](https://github.com/git-ai-project/git-ai)** tracks line-level AI
  authorship: which lines an agent wrote, and with which model. It stores that
  in Git notes and offers `git ai blame`. ai-git doesn't track who wrote each
  line. It records why a change was made. `agit why` uses `git blame` only to
  find the commits behind those lines.
- **[Agent Trace](https://agent-trace.dev/)** is an open RFC specification
  (v0.1.0) for a vendor-neutral format that attributes code ranges to human
  or AI contributors and links them to conversations. It's a data format,
  not a tool. ai-git's own schema records rationale, not attribution, but
  `agit context export` writes its notes as Agent Trace records, so tools
  that read the format can read them. See
  [docs/commands.md](docs/commands.md#sharing-and-merging).

## Documentation

- [QUICKSTART.md](QUICKSTART.md): a 5-minute handoff between two machines.
- [docs/commands.md](docs/commands.md): every command and flag.
- [docs/how-it-works.md](docs/how-it-works.md): notes ref, trailer, context
  ID, schema, squash carry, and MCP tools.
- [docs/privacy.md](docs/privacy.md): what is and isn't stored, redaction,
  limits, and opt-out.
- [CONTRIBUTING.md](CONTRIBUTING.md), [RELEASING.md](RELEASING.md),
  [SECURITY.md](SECURITY.md), [CHANGELOG.md](CHANGELOG.md).

## Install options

- **npm:** run `npm install -g agentic-git`. The install script downloads the
  `agit` binary for your platform (linux/darwin/windows, amd64/arm64) from the
  matching GitHub release and verifies its SHA-256 checksum. See the npm note
  in the [Quickstart](#quickstart-60-seconds) first.
- **Binary:** download it from
  [ai-git-releases](https://github.com/Satari4545/ai-git-releases/releases).
  Each asset has a `.sha256` file:

  ```sh
  curl -fsSLo agit https://github.com/Satari4545/ai-git-releases/releases/latest/download/agit-linux-amd64
  chmod +x agit && sudo mv agit /usr/local/bin/agit
  ```

- **Source (Go 1.25+):** run
  `go install github.com/Satari4545/ai-git/cmd/agit@main`, or clone the repo
  and run `go build -o agit ./cmd/agit`.

## License

ai-git is dual-licensed. You can use it for free under the GNU Affero General
Public License v3.0 ([LICENSE](LICENSE)). If you want to use it without the
AGPL-3.0 obligations, for example inside proprietary software or a hosted
service, buy a commercial license ([COMMERCIAL-LICENSE.md](COMMERCIAL-LICENSE.md)).

Contributions are welcome under the [Contributor License Agreement](CLA.md);
see [CONTRIBUTING.md](CONTRIBUTING.md).

Copyright (c) 2026 Satari4545. All rights reserved.
