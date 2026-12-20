---
description: Show the recorded rationale (intent, decisions, risks, next steps) behind a file or line range, using agit why.
argument-hint: "[path[:line|:start-end]] [-n N]"
disable-model-invocation: true
allowed-tools:
  - "Bash(agit why *)"
  - "PowerShell(agit why *)"
---

Run `agit why` in the current repository with these arguments: $ARGUMENTS

- If no path was given, ask which file to explain (optionally `path:line` or `path:start-end`) and stop.
- Quote a path that contains spaces. Show the command's output as it is, without rewording it.
- If `agit` is not found, reply with one line: the agit CLI is not installed or not on PATH; install it with `npm install -g agentic-git`. Don't retry or work around it.
- If no commit with AGIT context touched the path, say so in one line. Context exists only for commits made after an agent recorded it.

Answer follow-up questions from that output. Don't run other commands unless the user asks.
