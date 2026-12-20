package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/Satari4545/ai-git/internal/agit"
	gitwrap "github.com/Satari4545/ai-git/internal/git"
)

var version = "dev"

func main() {
	agit.SetVersion(version)

	if len(os.Args) < 2 {
		printHelp()
		os.Exit(0)
	}

	cmd := os.Args[1]
	args := os.Args[2:]

	switch cmd {
	case "-h", "--help", "help":
		printHelp()
	case "-v", "--version", "version":
		fmt.Println("agit", version)
	case "commit":
		if err := agit.Commit(args); err != nil {
			fmt.Fprintln(os.Stderr, "agit commit error:", err)
			os.Exit(1)
		}
	case "checkout":
		if err := agit.Checkout(args); err != nil {
			fmt.Fprintln(os.Stderr, "agit checkout error:", err)
			os.Exit(1)
		}
	case "init":
		if err := agit.Init(args...); err != nil {
			fmt.Fprintln(os.Stderr, "agit init error:", err)
			os.Exit(1)
		}
	case "debug":
		if err := agit.DebugHEAD(); err != nil {
			fmt.Fprintln(os.Stderr, "agit debug error:", err)
			os.Exit(1)
		}
	case "doctor":
		if err := agit.Doctor(); err != nil {
			fmt.Fprintln(os.Stderr, "agit doctor error:", err)
			os.Exit(1)
		}
	case "agent":
		if len(args) > 0 && args[0] == "write" {
			if err := agit.AgentWrite(args[1:]); err != nil {
				fmt.Fprintln(os.Stderr, "agit agent write error:", err)
				os.Exit(1)
			}
		} else {
			fmt.Println("usage: agit agent write --intent ... --message ...")
		}
	case "context":
		if len(args) > 0 && args[0] == "status" {
			if err := agit.PrintContextStatus(); err != nil {
				fmt.Fprintln(os.Stderr, "agit context status error:", err)
				os.Exit(1)
			}
		} else if len(args) > 0 && args[0] == "log" {
			if err := agit.ContextLog(args[1:]); err != nil {
				fmt.Fprintln(os.Stderr, "agit context log error:", err)
				os.Exit(1)
			}
		} else if len(args) > 0 && args[0] == "carry" {
			if err := agit.ContextCarry(args[1:]); err != nil {
				fmt.Fprintln(os.Stderr, "agit context carry error:", err)
				os.Exit(1)
			}
		} else if len(args) > 0 && args[0] == "summary" {
			if err := agit.ContextSummary(args[1:]); err != nil {
				fmt.Fprintln(os.Stderr, "agit context summary error:", err)
				os.Exit(1)
			}
		} else if len(args) > 0 && args[0] == "export" {
			if err := agit.ContextExport(args[1:]); err != nil {
				fmt.Fprintln(os.Stderr, "agit context export error:", err)
				os.Exit(1)
			}
		} else {
			fmt.Println("usage: agit context status|log|carry|summary|export (see agit --help)")
		}
	case "why":
		if err := agit.Why(args); err != nil {
			fmt.Fprintln(os.Stderr, "agit why error:", err)
			os.Exit(1)
		}
	case "bridge":
		if err := agit.Bridge(args); err != nil {
			fmt.Fprintln(os.Stderr, "agit bridge error:", err)
			os.Exit(1)
		}
	case "hooks":
		if err := agit.Hooks(args); err != nil {
			fmt.Fprintln(os.Stderr, "agit hooks error:", err)
			os.Exit(1)
		}
	case "hook":
		// `agit hook post-commit` and `agit hook commit-msg <file>` are
		// run by the installed hooks and always exit 0 so they can never
		// fail a commit. Anything else is git's own `git hook` command.
		if len(args) > 0 && args[0] == "post-commit" {
			agit.HookPostCommit()
		} else if len(args) > 0 && args[0] == "commit-msg" {
			agit.HookCommitMsg(args[1:])
		} else if err := gitwrap.RunPassthrough(os.Args[1:]...); err != nil {
			os.Exit(1)
		}
	case "config":
		if err := agit.Config(args); err != nil {
			fmt.Fprintln(os.Stderr, "agit config error:", err)
			os.Exit(1)
		}
	case "push":
		if err := agit.Push(args); err != nil {
			fmt.Fprintln(os.Stderr, "agit push error:", err)
			os.Exit(1)
		}
	case "fetch":
		if err := agit.Fetch(args); err != nil {
			fmt.Fprintln(os.Stderr, "agit fetch error:", err)
			os.Exit(1)
		}
	case "pull":
		if err := agit.Pull(args); err != nil {
			fmt.Fprintln(os.Stderr, "agit pull error:", err)
			os.Exit(1)
		}
	case "mcp":
		if len(args) > 0 && args[0] == "record-context" {
			if err := agit.AgentWrite(args[1:]); err != nil {
				fmt.Fprintln(os.Stderr, "agit mcp record-context error:", err)
				os.Exit(1)
			}
		} else if len(args) > 0 && args[0] == "get-context" {
			if err := agit.PrintCheckoutContext(); err != nil {
				fmt.Fprintln(os.Stderr, "agit mcp get-context error:", err)
				os.Exit(1)
			}
		} else if len(args) > 0 && args[0] == "serve" {
			if err := agit.MCPServe(); err != nil {
				fmt.Fprintln(os.Stderr, "agit mcp serve error:", err)
				os.Exit(1)
			}
		} else if len(args) > 1 && args[0] == "install" {
			if err := agit.MCPInstall(args[1]); err != nil {
				fmt.Fprintln(os.Stderr, "agit mcp install error:", err)
				os.Exit(1)
			}
		} else {
			fmt.Println("usage: agit mcp record-context|get-context|serve|install <" + strings.Join(agit.MCPInstallTargets(), "|") + ">")
		}
	default:
		if err := gitwrap.RunPassthrough(os.Args[1:]...); err != nil {
			os.Exit(1)
		}
	}
}

func printHelp() {
	fmt.Println(`agit - Git with AI coding-agent context

Git shows what changed; agit records why, and hands it to the next agent.

Get started:
  agit init [--remote <name>]   Set up this repo for agit and show the quickstart.
  agit mcp install <` + strings.Join(agit.MCPInstallTargets(), "|") + `>
                                Register the agit MCP server with your agent.
  agit hooks install            Let plain git commit attach recorded context.
  agit doctor                   Check the setup and print PASS/WARN/FAIL per item.

Record context and commit:
  agit mcp record-context --intent <summary> [--message <msg>] [--files <a,b>]
       [--decisions <a,b>] [--risks <a,b>] [--next-steps <a,b>] [--provider <name>]
                                Record coding-agent context for the next commit.
  agit commit [git commit args...]
                                Commit and attach the context (trailer + note).
  agit context status           Show active agent context, freshness, and Git state.

Read context:
  agit why <path>[:<line>|:<start>-<end>]... [-n N] [--json]
                                Show the decisions and risks behind a file or lines.
  agit context log [-n N] [--json] [-- <path>...]
                                Show context notes on recent commits.
  agit checkout [--feed-context|--no-feed-context] [git checkout args...]
                                Checkout, restore context from HEAD, feed the agent.
  agit mcp get-context          Print context restored by the last agit checkout.
  agit debug                    Show the agit note attached to HEAD.

Share and merge:
  agit push [git push args...]  Push commits, then push agit notes.
  agit fetch [git fetch args...]
                                Fetch refs, then agit notes from the same remotes.
  agit pull [git pull args...]  Pull, then fetch agit notes from the same remotes.
  agit context carry <base>..<head> --onto <commit> [--dry-run] [--push <remote>]
                                Copy a range's notes onto a squash merge commit.
  agit context carry <base>..<head> --onto-range <newbase>..<newhead> [--dry-run] [--push <remote>]
                                Give each rebased commit its original commit's note.
  agit context carry <base>..<head> --merged <commit> [--dry-run] [--push <remote>]
                                Detect merge, squash, or rebase merge and carry accordingly.
  agit context summary <base>..<head> [--markdown|--json]
                                Summarize a range's context (e.g. a PR).
  agit context export [<base>..<head>|<commit>] [--output <file>]
                                Export context as Agent Trace records (JSONL).

Agents and config:
  agit bridge list              List agent bridges.
  agit bridge <agent> install   Use the agent as context provider and checkout feed.
  agit bridge <agent> session set <id>|get|unset|list
                                Pin or list the agent session bridges target.
  agit hooks uninstall|status   Remove or inspect the commit hooks.
  agit config checkout-feed enable|disable|prompt|status
  agit config context-provider set <command>|get|unset
  agit config context-timeout <seconds>
  agit config redact on|off|status
  agit mcp serve                Run the agit MCP stdio server (agents start it).
  agit hook post-commit|commit-msg
                                Run by the installed hooks; never fail the commit.
  agit version                  Print the agit version.

Any other command is passed through to git (agit status, agit log, ...).`)
}
