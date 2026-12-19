# Contributing to ai-git

Thanks for helping. ai-git has a narrow scope: it preserves AI coding-agent
context in real Git workflows. Changes that strengthen context capture or
retrieval, privacy, or Git-native behavior are the most welcome. Before you
start a large change, open an issue to discuss it.

ai-git is dual-licensed under AGPL-3.0 ([LICENSE](LICENSE)) and a commercial
license ([COMMERCIAL-LICENSE.md](COMMERCIAL-LICENSE.md)). So that contributions
can ship under both, first-time contributors sign the
[Contributor License Agreement](CLA.md) (CLA). You keep the copyright in your
work; the CLA lets the maintainer license it under the AGPL-3.0 and
commercially. When you open your first pull request, a bot posts the one-line
comment to sign with. A sign-off (DCO) alone isn't enough, because it doesn't
cover the commercial license.

## Development setup

You need Go 1.25 or later (see `go.mod`) and Git. Node.js is needed only to
check the npm installer script.

```sh
git clone https://github.com/Satari4545/ai-git.git
cd ai-git
go build -o agit ./cmd/agit     # or: go run ./cmd/agit --help
go test ./...
```

Layout:

| Path | What lives there |
| --- | --- |
| `cmd/agit/main.go` | CLI entrypoint, command dispatch, `--help` text |
| `internal/agit/` | All commands: commit, checkout, hooks, why, carry, summary, MCP server and installers, bridges, privacy |
| `internal/state/` | The `logicState` capture (file list, status, diffstat, context ID) |
| `internal/git/` | Thin `git` exec wrapper |
| `internal/testutil/` | Test sandbox, `SetHome`, fake agent CLIs, repo helpers |
| `scripts/` | npm `postinstall` downloader, local release builder |
| `.github/actions/agit-context/` | Composite GitHub Action (PR summary and squash carry) |
| `plugins/agit/`, `.claude-plugin/` | Claude Code plugin and the marketplace file that lists it |
| `docs/` | Command reference, internals, privacy |

## Test safety: read this before writing tests

agit edits files in your home directory (`~/.codex/config.toml`,
`~/.cursor/mcp.json`, `~/.claude/settings.json`, ...). It also runs agent
CLIs (`codex`, `claude`, `cursor-agent`, `gemini`, `opencode`, `pi`), which
make paid model calls. Tests must never reach the real versions of either.
The repo enforces this. Keep it that way:

- **Use `TestMain` with `testutil.Main(m)`.** Every package whose code can
  touch the home directory or run an agent CLI needs it, as `internal/agit`
  already does. Before any test runs, `testutil.Main` moves `HOME`,
  `USERPROFILE`, the XDG and AppData variables, `CODEX_HOME`, and the Pi
  overrides into a temporary sandbox. It also removes from `PATH` every
  directory that contains an agent CLI or `agit`. If either guarantee fails,
  it refuses to run.
- **Use `testutil.SetHome(t, dir)` and never `t.Setenv("HOME", ...)`.** On
  Windows, `os.UserHomeDir` reads `USERPROFILE`, so setting `HOME` alone
  leaves agit pointed at the real home.
- **Fake every agent CLI.** Use `testutil.FakeCLIOnPath(t, "codex",
  testutil.FakeCLI{Stdout: ...})` or `testutil.InstallFakeCLI`. A fake CLI is
  the test binary itself, installed under the CLI's name. It records its
  arguments (read them with `testutil.ReadFakeCLIArgs`) and can print output,
  write an output file, exit non-zero, or sleep. Don't use shell or `.cmd`
  stubs: Windows can't run `#!/bin/sh` files, and `.cmd` files can't receive
  agit's multi-line prompts.
- **Simulate a missing agent with `testutil.GitOnlyPATH(t)`.** It gives a
  `PATH` with only `git` on it.
- **Register new bridge executables in `testutil.AgentCLIs`.**
  `TestSandboxGuardsEveryBridgeCLI` fails until you do.
- **Use real temporary repos.** Create them with `testutil.InitRepo`,
  `testutil.CommitFile`, and the other helpers, not with mocked Git.

When you try the built binary by hand, do it in a throwaway repo with a
throwaway `HOME`/`USERPROFILE`. Don't run `agit mcp install`,
`agit bridge <agent> install`, or the provider and feed verbs against your
real agent configs unless you mean to.

## Validation

Run these before you open a PR. CI runs the first four on Ubuntu and
Windows.

```sh
gofmt -l .                       # must print nothing
go vet ./...
go build ./...
go test ./... -count=1
go run ./cmd/agit --help
go run ./cmd/agit --version
node --check scripts/install.js
npm pack --ignore-scripts --dry-run
```

On Windows, set `git config core.autocrlf false` in your clone, or `gofmt`
flags every file.

## The README demo GIF

`docs/demo/demo.gif` is rendered with [VHS](https://github.com/charmbracelet/vhs)
from `docs/demo/demo.tape`. The tape runs `docs/demo/setup.sh` off camera to
build a throwaway repo, so the GIF shows only real `agit` output. Re-render it
when you change the tape, or when the output of `agit commit` or `agit why`
changes:

1. Push a branch that changes `docs/demo/` (any file except the GIF). The
   `demo` workflow builds `agit` and renders the tape.
2. Download the result: `gh run download <run-id> -n demo-gif -D docs/demo`.
3. Look at it, keep it under about 2 MB, and commit it.

To render locally instead, install VHS v2 and ffmpeg, put a freshly built
`agit` on `PATH`, and run `vhs docs/demo/demo.tape` from the repo root.

## Pull requests

The [PR template](.github/PULL_REQUEST_TEMPLATE.md) asks for:

- **What this changes** and **why**.
- **Verification:** the checklist above (`gofmt`, `go build`, `go vet`,
  `go test -count=1`). Also describe what you ran against the built binary.
  For behavior changes, the reviewer wants the actual command and its actual
  output.

Engineering conventions (see [AGENTS.md](AGENTS.md) for the full list):

- Keep changes narrowly scoped, one concern per PR.
- Note and context schemas are additive. Add fields; never rename or remove
  them. Old notes must keep parsing (see `internal/agit/notes.go`).
- Never store transcripts, hidden reasoning, diff content, secrets, or
  credentials. New free-text fields go through `SanitizeAgentContext`.
- Use Git notes for commit-bound context and `.agit/state/` for local
  transient state.
- Don't commit binaries, `dist/`, `vendor/`, `node_modules/`, `*.tgz`, or
  `.agit/`.
- Add a `CHANGELOG.md` entry under "Unreleased" for user-visible changes.
- Update [docs/commands.md](docs/commands.md) when you add or change a
  command or flag.

Releases are covered in [RELEASING.md](RELEASING.md). Report security issues
privately as described in [SECURITY.md](SECURITY.md).
