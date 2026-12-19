package agit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// agentCommand returns the command that runs the agent CLI name with args.
//
// On Windows, npm installs agent CLIs as .cmd shims, and Windows runs a
// batch file through cmd.exe. cmd.exe cuts the command line at the first
// newline and interprets & | < > ^ ( ) % and quotes in the arguments, so
// a prompt reaches the agent truncated, and text in it can run as
// commands. Feed prompts carry context from Git notes, which teammates
// write. So when name resolves to an npm shim, agentCommand runs the
// program behind it directly, without cmd.exe. A batch file it cannot
// resolve runs only when no argument holds a character cmd.exe would
// interpret; otherwise agentCommand returns an error and runs nothing.
//
// On other platforms it is exec.CommandContext.
func agentCommand(ctx context.Context, name string, args ...string) (*exec.Cmd, error) {
	if runtime.GOOS != "windows" {
		return exec.CommandContext(ctx, name, args...), nil
	}
	path, err := exec.LookPath(name)
	if err != nil || !isBatchFile(path) {
		// Not found, or a real executable: exec reports or runs it as
		// it always has.
		return exec.CommandContext(ctx, name, args...), nil
	}

	argv, shimErr := resolveCmdShim(path)
	if shimErr == nil {
		return exec.CommandContext(ctx, argv[0], append(argv[1:], args...)...), nil
	}
	for _, arg := range args {
		if !cmdSafeArg(arg) {
			return nil, fmt.Errorf("refusing to run %s: it is a batch file agit could not resolve to the program it wraps (%v), and cmd.exe would cut its arguments at the first newline and could run commands embedded in them", path, shimErr)
		}
	}
	return exec.CommandContext(ctx, path, args...), nil
}

func isBatchFile(path string) bool {
	ext := filepath.Ext(path)
	return strings.EqualFold(ext, ".cmd") || strings.EqualFold(ext, ".bat")
}

// cmdSafeArg reports whether arg passes through a batch file's %*
// unchanged once exec has quoted it: it holds no control characters, which
// include the newlines cmd.exe stops at, and none of the characters cmd.exe
// interprets.
func cmdSafeArg(arg string) bool {
	for _, r := range arg {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`"%!^&|<>()`, r) {
			return false
		}
	}
	return true
}

// maxShimSize caps how much of a batch file resolveCmdShim reads. npm's
// shims are under 1 KiB.
const maxShimSize = 64 << 10

// resolveCmdShim reads the npm shim at path and returns the command it
// runs before the arguments it forwards: an executable and its fixed
// arguments, such as
// [C:\nodejs\node.exe C:\nodejs\node_modules\@openai\codex\bin\codex.js].
func resolveCmdShim(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxShimSize+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxShimSize {
		return nil, errors.New("too large to be an npm shim")
	}
	return parseCmdShim(filepath.Dir(path), string(raw))
}

// parseCmdShim resolves the text of a shim in dir to the command it runs.
// It understands the two layouts npm's cmd-shim has written; yarn and
// pnpm write the older one. Current npm sets _prog to node.exe beside the shim if
// there is one, else to node on PATH, then runs
//
//	endLocal & goto #_undefined_# 2>NUL || title %COMSPEC% & "%_prog%"  "%dp0%\<script>" %*
//
// or, for a package bin that is itself an executable, "%dp0%\<bin>" %*.
// Older shims spell out both branches:
//
//	@IF EXIST "%~dp0\node.exe" (
//	  "%~dp0\node.exe"  "%~dp0\<script>" %*
//	) ELSE (
//	  node  "%~dp0\<script>" %*
//	)
//
// Anything else is an error, so an unfamiliar batch file is never guessed
// at.
func parseCmdShim(dir, text string) ([]string, error) {
	var progs []string // the values the shim may SET _prog to, in order
	var runs [][]string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimLeft(strings.TrimSpace(line), "@")
		if prog, ok := cmdShimProgAssignment(line); ok {
			progs = append(progs, prog)
			continue
		}
		if !strings.Contains(line, "%*") {
			continue
		}
		tokens, err := cmdShimRunTokens(line)
		if err != nil {
			return nil, err
		}
		runs = append(runs, tokens)
	}
	if len(runs) == 0 {
		return nil, errors.New("no line forwards its arguments with %*")
	}

	// In the older layout the first run line is guarded by IF EXIST on
	// its node.exe, so the first run whose program exists is the one the
	// shim takes.
	for _, tokens := range runs {
		candidates := []string{tokens[0]}
		if strings.EqualFold(tokens[0], "%_prog%") {
			candidates = progs
		}
		prog, err := resolveCmdShimProgram(dir, candidates)
		if err != nil {
			return nil, err
		}
		if prog == "" {
			continue
		}

		argv := []string{prog}
		for _, tok := range tokens[1:] {
			arg, err := expandCmdShimToken(dir, tok)
			if err != nil {
				return nil, err
			}
			// A path beside the shim is the package's script: if it is
			// missing, the line was not understood.
			if cmdShimDirVar.MatchString(tok) {
				if info, err := os.Stat(arg); err != nil || info.IsDir() {
					return nil, fmt.Errorf("the script it runs, %s, does not exist", arg)
				}
			}
			argv = append(argv, arg)
		}
		return argv, nil
	}
	return nil, errors.New("the program it runs was not found")
}

// cmdShimProgAssignment matches the shim's SET "_prog=<value>" lines.
func cmdShimProgAssignment(line string) (string, bool) {
	const prefix = `set "_prog=`
	if len(line) <= len(prefix) || !strings.EqualFold(line[:len(prefix)], prefix) || !strings.HasSuffix(line, `"`) {
		return "", false
	}
	return line[len(prefix) : len(line)-1], true
}

// cmdShimRunPrefix is what current npm shims run before the program, to
// end SETLOCAL without cmd.exe's "Terminate batch job (Y/N)?" prompt.
const cmdShimRunPrefix = "endlocal & goto #_undefined_# 2>nul || title %comspec% &"

// cmdShimRunTokens splits a shim line that forwards %* into the program
// and its fixed arguments, without quotes and without the final %*.
func cmdShimRunTokens(line string) ([]string, error) {
	unrecognized := fmt.Errorf("unrecognized command line %q", line)

	// Anything before the last unquoted & must be npm's exact prefix.
	inQuote, cut := false, -1
	for i := 0; i < len(line); i++ {
		switch line[i] {
		case '"':
			inQuote = !inQuote
		case '&':
			if !inQuote {
				cut = i
			}
		}
	}
	command := line
	if cut >= 0 {
		if strings.ToLower(strings.Join(strings.Fields(line[:cut+1]), " ")) != cmdShimRunPrefix {
			return nil, unrecognized
		}
		command = line[cut+1:]
	}

	var tokens []string
	var tok strings.Builder
	inQuote, inToken := false, false
	for i := 0; i < len(command); i++ {
		c := command[i]
		switch {
		case c == '"':
			inQuote, inToken = !inQuote, true
		case inQuote:
			tok.WriteByte(c)
		case c == ' ' || c == '\t' || c == '\r':
			if inToken {
				tokens = append(tokens, tok.String())
				tok.Reset()
				inToken = false
			}
		case strings.IndexByte("&|<>^()", c) >= 0:
			return nil, unrecognized
		default:
			tok.WriteByte(c)
			inToken = true
		}
	}
	if inQuote {
		return nil, unrecognized
	}
	if inToken {
		tokens = append(tokens, tok.String())
	}
	if len(tokens) < 2 || tokens[len(tokens)-1] != "%*" {
		return nil, unrecognized
	}
	return tokens[:len(tokens)-1], nil
}

// cmdShimDirVar matches the ways a shim names its own directory: %~dp0,
// and the dp0 variable current npm shims copy it into. Both end in a
// backslash.
var cmdShimDirVar = regexp.MustCompile(`(?i)%~dp0|%dp0%`)

// expandCmdShimToken substitutes the shim's directory into tok. Any other
// variable is an error: agit cannot know its value at the time cmd.exe
// would have expanded it.
func expandCmdShimToken(dir, tok string) (string, error) {
	expanded := cmdShimDirVar.ReplaceAllLiteralString(tok, dir+`\`)
	if strings.Contains(expanded, "%") {
		return "", fmt.Errorf("unrecognized variable in %q", tok)
	}
	if filepath.IsAbs(expanded) {
		expanded = filepath.Clean(expanded)
	}
	return expanded, nil
}

// resolveCmdShimProgram returns the first candidate program that exists: a
// path, or a bare name looked up on PATH as an .exe, as the shim does by
// dropping .JS from PATHEXT. It returns "" when none exists, and an error
// when the one found is not an executable cmd.exe would run directly.
func resolveCmdShimProgram(dir string, candidates []string) (string, error) {
	for _, candidate := range candidates {
		name, err := expandCmdShimToken(dir, candidate)
		if err != nil {
			return "", err
		}
		var prog string
		if strings.ContainsAny(name, `\/:`) {
			if info, err := os.Stat(name); err != nil || info.IsDir() {
				continue
			}
			prog = name
		} else {
			if filepath.Ext(name) == "" {
				name += ".exe"
			}
			if prog, err = exec.LookPath(name); err != nil {
				continue
			}
		}
		ext := filepath.Ext(prog)
		if !strings.EqualFold(ext, ".exe") && !strings.EqualFold(ext, ".com") {
			return "", fmt.Errorf("it runs %s, which is not an executable", prog)
		}
		return prog, nil
	}
	return "", nil
}
