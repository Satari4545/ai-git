---
description: Read and record why code changed, with the agit MCP tools. Use before editing existing files you haven't checked this session (get_context_for_files), and before every git commit (record_context).
---

# ai-git context

agit attaches a short, structured record of each change (intent, decisions,
risks, next steps) to its commit as a Git note, and serves it through the
agit MCP server. Its tools are named `mcp__plugin_agit_agit__<tool>`, or
`mcp__agit__<tool>` when the server was added with `claude mcp add`. If they
are missing or the server failed to connect, the agit CLI is not installed or
not on PATH: tell the user once to run `npm install -g agentic-git`, then work
normally.

When the user invokes this skill directly, record context for the current
work now (see "Before you commit"), then keep following these rules.

## Before you edit existing files

- Call `get_context_for_files` with the files you are about to change (up to
  20 paths per call; `path:10-40` narrows to lines). It returns the decisions,
  risks, intent and next steps earlier agents recorded on the commits that
  shaped them.
- Respect recorded risks and decisions. If you deliberately go against one,
  say so, and record the new decision when you commit.
- An empty result means nothing was recorded. Skip the call for files you
  created in this session.

## Before you commit

1. Call `record_context`:
   - `provider`: `claude-code`
   - `intent`: one sentence on what the change does and why (500 characters max)
   - `message`: the commit message you will use
   - `files`: the changed files, comma-separated
   - `decisions`, `risks`, `nextSteps`: short items, comma-separated, with no
     comma inside an item (at most 20 items of 200 characters each)
2. Commit right after. A plain `git commit` attaches the context when the
   agit post-commit hook is installed (`agit hooks install`); `agit commit -m
   "<message>"` attaches it without the hook.
3. Context attaches to one commit only, and only within 10 minutes of
   recording, so record again before the next commit. `get_context_status`
   shows whether the current context is fresh and unused.

## What to record

Record what you decided and why, so the next agent can continue. Don't record
a transcript, your step-by-step reasoning, code, secrets, credentials, or
tokens.
