# Quickstart: 5 minutes to your first handoff

In this walkthrough, one agent records why it made a change, you commit with
plain `git`, and a second session (or a teammate) asks why. You can
copy-paste each step. Every "Expect" line is real `agit` output.

Prerequisites:

- `agit` is installed. See [README](README.md#quickstart-60-seconds): npm
  currently lags, so `agit why` and the hook need a source build until the
  next release.
- You have a git repo with an `origin` remote.

## 1. Set up the repo

```sh
agit init
```

Expect:

```text
agit: configured 'origin' to fetch agit notes on plain git fetch
agit: configured notes.rewriteRef so amend/rebase keep agit notes
agit: added .agit/ to .git/info/exclude so local agent state is never committed
```

agit then prints a short quickstart. `agit init` runs `git init` first if
needed. It's safe to run again.

## 2. Connect your agent

```sh
agit mcp install codex
```

Expect `Installed agit MCP server for Codex.` and the config path. Restart
Codex, then run `/mcp` to verify.

For other agents, the targets are `cursor`, `gemini`, `opencode`, and `pi`,
which write the agent's config. The `claude` target prints the
`claude mcp add ...` command for you to run.

## 3. Let plain `git commit` attach context

```sh
agit hooks install
```

Expect:

```text
agit: installed post-commit hook: <repo>/.git/hooks/post-commit
agit: plain `git commit` now attaches fresh, unused agent context as a note
```

## 4. The agent records what it's doing

The agent calls the `record_context` MCP tool. From the CLI, this does the
same thing:

```sh
agit mcp record-context --provider codex \
  --intent "Fix login redirect loop on expired refresh tokens" \
  --message "Fix login redirect loop" \
  --files "src/auth/session.go,src/auth/middleware.go" \
  --decisions "Clear the session cookie before redirecting to /login" \
  --risks "Token refresh race under concurrent requests" \
  --next-steps "Add regression test for expired refresh tokens,Verify against staging"
```

Expect: `Agent context written to .agit/state/current.json`.

List fields (`--files`, `--decisions`, `--risks`, `--next-steps`) are
comma-separated. Secrets matching common patterns are replaced with
`[REDACTED]` before anything is written.

## 5. Commit normally

```sh
git add -A
git commit -m "Fix login redirect loop"
```

Expect: `agit: attached context note to <sha>`, followed by git's usual
output. The hook attaches context that is fresh (recorded in the last 10
minutes) and that no other commit has used. Each recording goes with exactly
one commit.

`agit commit -m "..."` works too. It also adds an `Agit-Context-ID` trailer to
the message, and it refuses to commit without fresh context.

## 6. Ask why

```sh
agit why src/auth/session.go        # every commit with context that touched the file
agit why src/auth/session.go:42     # only the commits behind line 42 (git blame)
```

Expect one entry per commit with context, showing the provider, intent,
decisions, risks, next steps, and files. Agents get the same JSON from the MCP
tool `get_context_for_files`.

## 7. Share it

```sh
agit push
```

Expect: git's push output, then `agit: pushed code and logic notes`.

Plain `git push` doesn't push notes. Use `agit push`, or
`git push origin refs/notes/agit`.

## 8. Pick it up in another session or on another machine

```sh
agit fetch
agit checkout <branch>
```

Expect `agit: fetched logic notes`, then
`agit: restored checkout context from HEAD`. (`agit pull` also fetches notes
after pulling.)

The restored context is saved to `.agit/state/checkout.json`. By default,
agit also feeds it to the agent selected by `agit bridge <agent> install`, and
to Codex if you haven't selected one. A failed feed only prints a warning.
Control the feed:

- `agit config checkout-feed enable|disable|prompt`
- `--feed-context` or `--no-feed-context` for one checkout

## 9. The next agent reads it

The next agent calls `get_context` for the restored context. Before it edits a
file, it can call `get_context_for_files` with the file's path. From the CLI:

```sh
agit mcp get-context
agit why src/auth/session.go
```

That's the handoff: the next agent now has what the first agent knew.

## What just happened

Context travels with the repo as Git notes (`refs/notes/agit`) bound to real
commits. Nothing leaves your machine except through the refs you push. See
[docs/privacy.md](docs/privacy.md) for exactly what is stored.

## Next steps

- `agit doctor` checks the whole setup.
- `agit context log` browses past context.
- `agit bridge <agent> install` makes `agit commit` ask the agent for fresh
  context, and selects that agent for the checkout feed.
- The [GitHub Action](examples/github-actions/agit-context.yml) keeps context
  through squash merges and posts a PR summary.
- [docs/commands.md](docs/commands.md) is the full command reference.
