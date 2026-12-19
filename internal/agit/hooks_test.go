package agit

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Satari4545/ai-git/internal/state"
	"github.com/Satari4545/ai-git/internal/testutil"
)

// installTestHooks installs the hooks with a stand-in binary path.
// Tests must never let a hook run the test binary itself (it would rerun
// the whole suite), so in-process installs always pass an explicit path.
func installTestHooks(t *testing.T) string {
	t.Helper()

	bin := filepath.Join(t.TempDir(), "agit-stand-in")
	testutil.WriteFile(t, bin, "")
	for _, h := range managedHooks {
		if _, _, err := installHook(h, bin); err != nil {
			t.Fatalf("installHook(%s): %v", h.name, err)
		}
	}
	return bin
}

func readHook(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read hook: %v", err)
	}
	return string(raw)
}

func defaultHookPath(dir string) string {
	return filepath.Join(dir, ".git", "hooks", "post-commit")
}

func TestShSingleQuote(t *testing.T) {
	if got := shSingleQuote("/opt/agit bin/agit"); got != "'/opt/agit bin/agit'" {
		t.Errorf("spaces: got %s", got)
	}
	if got := shSingleQuote("/opt/it's/agit"); got != `'/opt/it'\''s/agit'` {
		t.Errorf("quote: got %s", got)
	}
	for _, p := range []string{"/opt/it's/agit", "/a b/c"} {
		if got := shSingleUnquote(shSingleQuote(p)); got != filepath.ToSlash(p) {
			t.Errorf("round trip %q: got %q", p, got)
		}
	}
	if runtime.GOOS == "windows" {
		if got := shSingleQuote(`C:\Users\Jane Doe\agit.exe`); got != "'C:/Users/Jane Doe/agit.exe'" {
			t.Errorf("windows path: got %s", got)
		}
	}
}

func TestHookShellInterpreter(t *testing.T) {
	tests := []struct {
		content string
		want    bool
	}{
		{"#!/bin/sh\necho hi\n", true},
		{"#!/bin/bash -e\n", true},
		{"#!/usr/bin/env sh\n", true},
		{"#!/usr/bin/env -S bash -eu\n", true},
		{"#! /bin/dash\r\n", true},
		{"#!/usr/bin/env zsh\n", true},
		{"#!/usr/bin/env python3\nprint(1)\n", false},
		{"#!/usr/bin/env node\n", false},
		{"#!/usr/bin/perl\n", false},
		{"echo no shebang\n", false},
		{"", false},
	}
	for _, tt := range tests {
		if _, got := hookShellInterpreter(tt.content); got != tt.want {
			t.Errorf("hookShellInterpreter(%q) = %v, want %v", tt.content, got, tt.want)
		}
	}
}

func TestHooksInstallCreatesIdempotentAndUninstalls(t *testing.T) {
	dir := testutil.InitRepo(t)
	hookPath := defaultHookPath(dir)

	result, gotPath, err := installPostCommitHook("/opt/agit/agit")
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if result != hookCreated {
		t.Errorf("first install result = %v, want created", result)
	}
	if !sameFile(t, gotPath, hookPath) {
		t.Errorf("hook path = %q, want %q", gotPath, hookPath)
	}
	content := readHook(t, hookPath)
	if !strings.HasPrefix(content, "#!/bin/sh\n"+hookBlockBegin+"\n") || !strings.HasSuffix(content, hookBlockEnd+"\n") {
		t.Errorf("created hook is not shebang + agit block:\n%s", content)
	}
	if !strings.Contains(content, "agit_hook_bin='/opt/agit/agit'") {
		t.Errorf("hook does not invoke the install-time binary path:\n%s", content)
	}
	if !strings.Contains(content, "command -v agit") {
		t.Errorf("hook has no PATH fallback:\n%s", content)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(hookPath)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm()&0o111 == 0 {
			t.Errorf("created hook is not executable: %v", info.Mode())
		}
	}

	if result, _, err := installPostCommitHook("/opt/agit/agit"); err != nil || result != hookUnchanged {
		t.Errorf("second install = %v, %v; want unchanged", result, err)
	}
	if got := readHook(t, hookPath); got != content {
		t.Errorf("idempotent install changed the hook:\n%s", got)
	}

	if result, _, err := installPostCommitHook("/usr/local/bin/agit"); err != nil || result != hookUpdated {
		t.Errorf("install with a new binary = %v, %v; want updated", result, err)
	}
	updated := readHook(t, hookPath)
	if strings.Count(updated, hookBlockBegin) != 1 || !strings.Contains(updated, "'/usr/local/bin/agit'") {
		t.Errorf("update did not replace the block in place:\n%s", updated)
	}

	st, err := postCommitHookState()
	if err != nil {
		t.Fatal(err)
	}
	if !st.Installed || st.BinPath != "/usr/local/bin/agit" || st.BinExists {
		t.Errorf("status = %+v; want installed with missing binary /usr/local/bin/agit", st)
	}

	if result, _, err := uninstallPostCommitHook(); err != nil || result != hookRemovedFile {
		t.Errorf("uninstall = %v, %v; want removed file", result, err)
	}
	if _, err := os.Stat(hookPath); !os.IsNotExist(err) {
		t.Errorf("hook file still exists after uninstall: %v", err)
	}
	if result, _, err := uninstallPostCommitHook(); err != nil || result != hookNotInstalled {
		t.Errorf("second uninstall = %v, %v; want not installed", result, err)
	}
}

func TestHooksInstallCoexistsWithUserHook(t *testing.T) {
	dir := testutil.InitRepo(t)
	hookPath := defaultHookPath(dir)
	userHook := "#!/bin/sh\nset -e\necho user hook ran\nexit 0\n"
	if err := os.WriteFile(hookPath, []byte(userHook), 0o755); err != nil {
		t.Fatal(err)
	}

	result, _, err := installPostCommitHook("/opt/agit/agit")
	if err != nil || result != hookInserted {
		t.Fatalf("install = %v, %v; want inserted", result, err)
	}
	content := readHook(t, hookPath)
	if !strings.HasPrefix(content, "#!/bin/sh\n"+hookBlockBegin) {
		t.Errorf("block must sit right after the shebang, before any exit:\n%s", content)
	}
	if !strings.HasSuffix(content, "set -e\necho user hook ran\nexit 0\n") {
		t.Errorf("user hook body not preserved:\n%s", content)
	}
	if strings.Contains(content, hookCreatedMarker) {
		t.Errorf("block in a user's hook must not claim agit created the file:\n%s", content)
	}

	if result, _, err := installPostCommitHook("/opt/agit/agit"); err != nil || result != hookUnchanged {
		t.Errorf("reinstall = %v, %v; want unchanged", result, err)
	}

	if result, _, err := uninstallPostCommitHook(); err != nil || result != hookRemovedBlock {
		t.Fatalf("uninstall = %v, %v; want removed block", result, err)
	}
	if got := readHook(t, hookPath); got != userHook {
		t.Errorf("uninstall did not restore the user hook byte for byte:\ngot:\n%s\nwant:\n%s", got, userHook)
	}
}

func TestHooksUninstallKeepsUserAdditionsToCreatedHook(t *testing.T) {
	dir := testutil.InitRepo(t)
	hookPath := defaultHookPath(dir)

	if _, _, err := installPostCommitHook("/opt/agit/agit"); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(hookPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("echo added later\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()

	if result, _, err := uninstallPostCommitHook(); err != nil || result != hookRemovedBlock {
		t.Fatalf("uninstall = %v, %v; want removed block (file has user content)", result, err)
	}
	if got := readHook(t, hookPath); got != "#!/bin/sh\necho added later\n" {
		t.Errorf("remaining hook = %q", got)
	}
}

func TestHooksInstallRefusesNonShellHook(t *testing.T) {
	for name, content := range map[string]string{
		"python":      "#!/usr/bin/env python3\nprint('user hook')\n",
		"no shebang":  "echo user hook\n",
		"binary-ish":  "\x7fELF\x02\x01",
		"node script": "#!/usr/bin/env node\nconsole.log(1)\n",
	} {
		t.Run(name, func(t *testing.T) {
			dir := testutil.InitRepo(t)
			hookPath := defaultHookPath(dir)
			if err := os.WriteFile(hookPath, []byte(content), 0o755); err != nil {
				t.Fatal(err)
			}

			_, _, err := installPostCommitHook("/opt/agit/agit")
			if err == nil || !strings.Contains(err.Error(), "not a sh script") {
				t.Fatalf("install err = %v; want a not-a-sh-script refusal", err)
			}
			if !strings.Contains(err.Error(), "agit hook post-commit") {
				t.Errorf("refusal should tell the user how to call agit themselves: %v", err)
			}
			if got := readHook(t, hookPath); got != content {
				t.Errorf("refused install modified the hook: %q", got)
			}
			st, err := postCommitHookState()
			if err != nil {
				t.Fatal(err)
			}
			if st.Installed || st.ShellScript || !st.Exists {
				t.Errorf("status = %+v; want existing, non-shell, not installed", st)
			}
		})
	}
}

func TestHooksInstallRefusesNonExecutableUserHook(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no executable bit on Windows")
	}
	dir := testutil.InitRepo(t)
	hookPath := defaultHookPath(dir)
	if err := os.WriteFile(hookPath, []byte("#!/bin/sh\necho disabled\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := installPostCommitHook("/opt/agit/agit"); err == nil || !strings.Contains(err.Error(), "not executable") {
		t.Fatalf("install err = %v; want a not-executable refusal", err)
	}
}

func TestHooksRefuseCorruptBlock(t *testing.T) {
	dir := testutil.InitRepo(t)
	hookPath := defaultHookPath(dir)
	corrupt := "#!/bin/sh\n" + hookBlockBegin + "\necho half a block\n"
	if err := os.WriteFile(hookPath, []byte(corrupt), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, _, err := installPostCommitHook("/opt/agit/agit"); err == nil {
		t.Error("install over an unterminated agit block must fail")
	}
	if _, _, err := uninstallPostCommitHook(); err == nil {
		t.Error("uninstall of an unterminated agit block must fail")
	}
	if got := readHook(t, hookPath); got != corrupt {
		t.Errorf("hook modified: %q", got)
	}
}

func TestHooksInstallRespectsCoreHooksPath(t *testing.T) {
	t.Run("relative to the work tree, from a subdirectory", func(t *testing.T) {
		dir := testutil.InitRepo(t)
		testutil.RunGit(t, dir, "config", "core.hooksPath", "custom-hooks")
		sub := filepath.Join(dir, "nested", "deeper")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatal(err)
		}
		chdirTo(t, sub)

		_, hookPath, err := installPostCommitHook("/opt/agit/agit")
		if err != nil {
			t.Fatal(err)
		}
		want := filepath.Join(dir, "custom-hooks", "post-commit")
		if !sameFile(t, hookPath, want) {
			t.Errorf("hook path = %q, want %q", hookPath, want)
		}
		if _, err := os.Stat(defaultHookPath(dir)); !os.IsNotExist(err) {
			t.Errorf(".git/hooks/post-commit must not be written when core.hooksPath is set: %v", err)
		}
		// custom-hooks is inside the work tree and likely committed: the
		// machine-specific binary path must not be written into it.
		if content := readHook(t, hookPath); !strings.Contains(content, "agit_hook_bin=''") || strings.Contains(content, "/opt/agit/agit") {
			t.Errorf("versioned hooks dir got a local binary path:\n%s", content)
		}
	})

	t.Run("absolute", func(t *testing.T) {
		dir := testutil.InitRepo(t)
		shared := filepath.Join(t.TempDir(), "shared-hooks")
		testutil.RunGit(t, dir, "config", "core.hooksPath", filepath.ToSlash(shared))

		_, hookPath, err := installPostCommitHook("/opt/agit/agit")
		if err != nil {
			t.Fatal(err)
		}
		if !sameFile(t, hookPath, filepath.Join(shared, "post-commit")) {
			t.Errorf("hook path = %q, want under %q", hookPath, shared)
		}
		if content := readHook(t, hookPath); !strings.Contains(content, "'/opt/agit/agit'") {
			t.Errorf("hooks dir outside the work tree should call the install-time binary:\n%s", content)
		}
		st, err := postCommitHookState()
		if err != nil {
			t.Fatal(err)
		}
		if !st.Installed || st.HooksPathConfig == "" {
			t.Errorf("status = %+v; want installed with core.hooksPath reported", st)
		}
	})
}

func TestDoctorPostCommitHookCheck(t *testing.T) {
	testutil.InitRepo(t)

	if status, detail := checkDoctorPostCommitHook(); status != doctorWarn || !strings.Contains(detail, "agit hooks install") {
		t.Errorf("without hook: %s %q; want WARN suggesting agit hooks install", status, detail)
	}
	if hint := postCommitHookHint(); !strings.Contains(hint, "agit hooks install") {
		t.Errorf("init hint without hook = %q", hint)
	}

	if status, _ := checkDoctorCommitMsgHook(); status != doctorSkip {
		t.Errorf("commit-msg check without any hook: %s; want SKIP", status)
	}

	// post-commit alone: notes, but no trailer.
	bin := filepath.Join(t.TempDir(), "agit-stand-in")
	testutil.WriteFile(t, bin, "")
	if _, _, err := installPostCommitHook(bin); err != nil {
		t.Fatal(err)
	}
	if status, _ := checkDoctorPostCommitHook(); status != doctorPass {
		t.Errorf("with post-commit: %s; want PASS", status)
	}
	if status, detail := checkDoctorCommitMsgHook(); status != doctorWarn || !strings.Contains(detail, "Agit-Context-ID") {
		t.Errorf("commit-msg check with post-commit only: %s %q; want WARN about the trailer", status, detail)
	}
	if hint := postCommitHookHint(); !strings.Contains(hint, "agit hooks install") {
		t.Errorf("init hint with post-commit only = %q", hint)
	}

	installTestHooks(t)

	if status, _ := checkDoctorPostCommitHook(); status != doctorPass {
		t.Errorf("with hooks: %s; want PASS", status)
	}
	if status, _ := checkDoctorCommitMsgHook(); status != doctorPass {
		t.Errorf("commit-msg check with hooks: %s; want PASS", status)
	}
	if hint := postCommitHookHint(); hint != "" {
		t.Errorf("init hint with hooks installed = %q; want none", hint)
	}
}

func TestHooksInstallBothAndUninstallBoth(t *testing.T) {
	dir := testutil.InitRepo(t)
	bin := filepath.Join(t.TempDir(), "agit-stand-in")
	testutil.WriteFile(t, bin, "")

	// A user's commit-msg hook (say, a message linter) keeps running after
	// agit's block, which passes the message file on.
	msgHookPath := filepath.Join(dir, ".git", "hooks", "commit-msg")
	userHook := "#!/bin/sh\ngrep -q . \"$1\" || exit 1\n"
	if err := os.WriteFile(msgHookPath, []byte(userHook), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, h := range managedHooks {
		if _, _, err := installHook(h, bin); err != nil {
			t.Fatalf("installHook(%s): %v", h.name, err)
		}
	}
	content := readHook(t, msgHookPath)
	if !strings.HasPrefix(content, "#!/bin/sh\n"+hookBlockBegin) || !strings.HasSuffix(content, userHook[len("#!/bin/sh\n"):]) {
		t.Errorf("commit-msg block not inserted after the shebang ahead of the user's script:\n%s", content)
	}
	if !strings.Contains(content, `hook commit-msg "$1" || true`) {
		t.Errorf("commit-msg block does not pass the message file:\n%s", content)
	}
	if st, err := hookState(commitMsgHook); err != nil || !st.Installed || filepath.ToSlash(st.BinPath) != filepath.ToSlash(bin) {
		t.Errorf("commit-msg status = %+v, %v", st, err)
	}

	out := captureStdout(t, func() {
		if err := HooksUninstall(); err != nil {
			t.Fatal(err)
		}
	})
	if !strings.Contains(out, "removed post-commit hook") || !strings.Contains(out, "removed agit block, kept the rest of your commit-msg hook") {
		t.Errorf("uninstall output:\n%s", out)
	}
	if got := readHook(t, msgHookPath); got != userHook {
		t.Errorf("uninstall did not restore the user's commit-msg hook:\n%s", got)
	}
	if _, err := os.Stat(defaultHookPath(dir)); !os.IsNotExist(err) {
		t.Errorf("post-commit hook left after uninstall: %v", err)
	}
}

func TestHooksInstallRefusedCommitMsgStillInstallsPostCommit(t *testing.T) {
	dir := testutil.InitRepo(t)
	msgHookPath := filepath.Join(dir, ".git", "hooks", "commit-msg")
	if err := os.WriteFile(msgHookPath, []byte("#!/usr/bin/env python3\nprint(1)\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	// HooksInstall writes os.Executable() (the test binary) into the
	// hook; nothing here runs a commit, so the hook never fires.
	var err error
	out := captureStdout(t, func() { err = HooksInstall() })
	if err == nil || !strings.Contains(err.Error(), "not a sh script") || !strings.Contains(err.Error(), `agit hook commit-msg "$1"`) {
		t.Errorf("HooksInstall err = %v; want a commit-msg refusal naming the command to call", err)
	}
	if !strings.Contains(out, "installed post-commit hook") || !strings.Contains(out, "without an Agit-Context-ID trailer") {
		t.Errorf("HooksInstall output:\n%s", out)
	}
	if st, _ := postCommitHookState(); !st.Installed {
		t.Error("a refused commit-msg hook must not stop the post-commit install")
	}
}

// --- agit hook post-commit, in process ---

func commitPlain(t *testing.T, dir, path, content, message string) string {
	t.Helper()
	return testutil.CommitFile(t, dir, path, content, message)
}

func recordTestContext(t *testing.T, intent string) {
	t.Helper()
	ctx := &AgentContext{Provider: "test-agent", IntentSummary: intent, ActiveFiles: []string{"feat.go"}}
	if err := SaveAgentContext(ctx); err != nil {
		t.Fatalf("SaveAgentContext: %v", err)
	}
}

type testNote struct {
	ContextID    string          `json:"contextID"`
	LogicState   json.RawMessage `json:"logicState"`
	AgentContext *AgentContext   `json:"agentContext"`
	AttachedBy   string          `json:"attachedBy"`
}

func readNote(t *testing.T, dir, rev string) (testNote, bool) {
	t.Helper()
	cmd := exec.Command("git", "notes", "--ref=agit", "show", rev)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return testNote{}, false
	}
	var note testNote
	if err := json.Unmarshal(out, &note); err != nil {
		t.Fatalf("note on %s is not valid JSON: %v\n%s", rev, err, out)
	}
	return note, true
}

func assertLogicStateMatchesID(t *testing.T, note testNote) state.LogicDelta {
	t.Helper()
	var delta state.LogicDelta
	if err := json.Unmarshal(note.LogicState, &delta); err != nil {
		t.Fatalf("logicState is not a logic delta: %v", err)
	}
	raw, err := json.Marshal(&delta)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if want := "ctx_sha256:" + hex.EncodeToString(sum[:]); note.ContextID != want {
		t.Errorf("contextID %q != sha256 of logicState (%q)", note.ContextID, want)
	}
	return delta
}

func TestPostCommitHookAttachesFreshContextOnce(t *testing.T) {
	dir := testutil.InitRepo(t)
	recordTestContext(t, "hook intent")
	head := commitPlain(t, dir, "feat.go", "package feat\n", "plain commit")

	out := captureStdout(t, HookPostCommit)
	if !strings.Contains(out, "agit: attached context note to ") {
		t.Errorf("hook output = %q; want the attached line", out)
	}

	note, ok := readNote(t, dir, head)
	if !ok {
		t.Fatal("no note attached to HEAD")
	}
	if note.AttachedBy != attachedByHook {
		t.Errorf("attachedBy = %q", note.AttachedBy)
	}
	if note.AgentContext == nil || note.AgentContext.IntentSummary != "hook intent" {
		t.Errorf("agentContext = %+v", note.AgentContext)
	}
	delta := assertLogicStateMatchesID(t, note)
	if strings.Join(delta.CodeReality.ActiveFiles, ",") != "feat.go" {
		t.Errorf("logicState files = %v; want the committed files", delta.CodeReality.ActiveFiles)
	}
	if !strings.Contains(delta.CodeReality.DiffStat, "feat.go") {
		t.Errorf("logicState diffstat = %q", delta.CodeReality.DiffStat)
	}

	status, err := BuildContextStatus()
	if err != nil {
		t.Fatal(err)
	}
	if !status.ActiveContextConsumed || status.ConsumedBy != head || status.ConsumedAt == "" {
		t.Errorf("status after attach = consumed %v by %q at %q; want consumed by %s", status.ActiveContextConsumed, status.ConsumedBy, status.ConsumedAt, head)
	}

	// A second commit inside the freshness window must not reuse it.
	second := commitPlain(t, dir, "other.go", "package feat\n", "second commit")
	out = captureStdout(t, HookPostCommit)
	if out != "" {
		t.Errorf("hook output for consumed context = %q; want silence", out)
	}
	if _, ok := readNote(t, dir, second); ok {
		t.Error("second commit got a note from already-consumed context")
	}

	// Recording new context makes it attachable again.
	recordTestContext(t, "next task")
	third := commitPlain(t, dir, "third.go", "package feat\n", "third commit")
	captureStdout(t, HookPostCommit)
	if note, ok := readNote(t, dir, third); !ok || note.AgentContext.IntentSummary != "next task" {
		t.Errorf("third commit note = %+v, %v; want the new context", note, ok)
	}
}

func TestPostCommitHookRedactsLogicState(t *testing.T) {
	secret := "ghp_abcdefghijklmnopqrstuvwxyz0123456789"
	t.Setenv("AGIT_SYSTEM_PROMPT", "token "+secret)
	dir := testutil.InitRepo(t)
	recordTestContext(t, "hook intent")
	head := commitPlain(t, dir, "feat.go", "package feat\n", "plain commit")

	captureStdout(t, HookPostCommit)

	note, ok := readNote(t, dir, head)
	if !ok {
		t.Fatal("no note attached to HEAD")
	}
	if strings.Contains(string(note.LogicState), secret) {
		t.Errorf("hook logicState leaks the system prompt secret:\n%s", note.LogicState)
	}
	delta := assertLogicStateMatchesID(t, note)
	if !strings.Contains(delta.MCP.SystemPrompt, redactToken) {
		t.Errorf("systemPrompt = %q, want it redacted", delta.MCP.SystemPrompt)
	}
}

func TestPostCommitHookSkips(t *testing.T) {
	t.Run("no context", func(t *testing.T) {
		dir := testutil.InitRepo(t)
		head := commitPlain(t, dir, "feat.go", "x", "commit")
		stderr := captureStderr(t, func() {
			if out := captureStdout(t, HookPostCommit); out != "" {
				t.Errorf("stdout = %q", out)
			}
		})
		if stderr != "" {
			t.Errorf("stderr = %q; want silence", stderr)
		}
		if _, ok := readNote(t, dir, head); ok {
			t.Error("note attached without context")
		}
	})

	t.Run("agit commit in progress", func(t *testing.T) {
		dir := testutil.InitRepo(t)
		recordTestContext(t, "intent")
		head := commitPlain(t, dir, "feat.go", "x", "commit")
		t.Setenv(commitInProgressEnv, "1")
		HookPostCommit()
		if _, ok := readNote(t, dir, head); ok {
			t.Error("hook attached a note while agit commit was in progress")
		}
		if status, _ := BuildContextStatus(); status.ActiveContextConsumed {
			t.Error("skipped hook must not consume context")
		}
	})

	t.Run("stale context hints once on stderr", func(t *testing.T) {
		dir := testutil.InitRepo(t)
		ctx := &AgentContext{Provider: "test-agent", IntentSummary: "old", CreatedAt: time.Now().Add(-30 * time.Minute).UTC().Format(time.RFC3339)}
		if err := SaveAgentContext(ctx); err != nil {
			t.Fatal(err)
		}
		head := commitPlain(t, dir, "feat.go", "x", "commit")
		stderr := captureStderr(t, func() { captureStdout(t, HookPostCommit) })
		if !strings.Contains(stderr, "not attached") || strings.Count(strings.TrimSpace(stderr), "\n") != 0 {
			t.Errorf("stderr = %q; want one not-attached hint line", stderr)
		}
		if _, ok := readNote(t, dir, head); ok {
			t.Error("stale context attached")
		}
	})

	t.Run("existing note is never overwritten", func(t *testing.T) {
		dir := testutil.InitRepo(t)
		recordTestContext(t, "intent")
		head := commitPlain(t, dir, "feat.go", "x", "commit")
		addAgitNote(t, dir, head, `{"contextID":"ctx_sha256:existing"}`)
		captureStdout(t, HookPostCommit)
		if note, _ := readNote(t, dir, head); note.ContextID != "ctx_sha256:existing" {
			t.Errorf("existing note replaced: %+v", note)
		}
		if status, _ := BuildContextStatus(); status.ActiveContextConsumed {
			t.Error("skipped hook must not consume context")
		}
	})

	t.Run("rebase in progress", func(t *testing.T) {
		dir := testutil.InitRepo(t)
		recordTestContext(t, "intent")
		head := commitPlain(t, dir, "feat.go", "x", "commit")
		if err := os.MkdirAll(filepath.Join(dir, ".git", "rebase-merge"), 0o755); err != nil {
			t.Fatal(err)
		}
		captureStdout(t, HookPostCommit)
		if _, ok := readNote(t, dir, head); ok {
			t.Error("hook attached context to a commit replayed by rebase")
		}
	})

	t.Run("corrupt context warns but does not fail", func(t *testing.T) {
		dir := testutil.InitRepo(t)
		head := commitPlain(t, dir, "feat.go", "x", "commit")
		testutil.WriteFile(t, filepath.Join(dir, ".agit", "state", "current.json"), "{corrupt")
		stderr := captureStderr(t, func() { captureStdout(t, HookPostCommit) })
		if !strings.Contains(stderr, "agit: warning: post-commit hook") {
			t.Errorf("stderr = %q; want a single warning", stderr)
		}
		if _, ok := readNote(t, dir, head); ok {
			t.Error("note attached from corrupt context")
		}
	})
}

func TestCaptureCommitMergeAndRoot(t *testing.T) {
	dir := testutil.InitRepo(t)
	root := commitPlain(t, dir, "root.go", "package x\n", "root")

	_, _, raw, err := state.CaptureCommit("intent", root)
	if err != nil {
		t.Fatal(err)
	}
	var delta state.LogicDelta
	if err := json.Unmarshal(raw, &delta); err != nil {
		t.Fatal(err)
	}
	if strings.Join(delta.CodeReality.ActiveFiles, ",") != "root.go" {
		t.Errorf("root commit files = %v", delta.CodeReality.ActiveFiles)
	}

	base := strings.TrimSpace(testutil.RunGit(t, dir, "branch", "--show-current"))
	testutil.RunGit(t, dir, "checkout", "-qb", "side")
	commitPlain(t, dir, "side.go", "package x\n", "side")
	testutil.RunGit(t, dir, "checkout", "-q", base)
	commitPlain(t, dir, "main.go", "package x\n", "main")
	testutil.RunGit(t, dir, "merge", "-q", "--no-ff", "-m", "merge side", "side")
	merge := strings.TrimSpace(testutil.RunGit(t, dir, "rev-parse", "HEAD"))

	_, _, raw, err = state.CaptureCommit("intent", merge)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &delta); err != nil {
		t.Fatal(err)
	}
	if strings.Join(delta.CodeReality.ActiveFiles, ",") != "side.go" {
		t.Errorf("merge files = %v; want what the merge brought in vs its first parent", delta.CodeReality.ActiveFiles)
	}
}

// --- end to end: real binary, real hook, plain git commit ---

func buildHookTestBinary(t *testing.T) string {
	t.Helper()

	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the test source file")
	}
	root := filepath.Join(filepath.Dir(file), "..", "..")
	name := "agit"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	// A space and a quote in the path exercise the hook's sh quoting.
	outDir := filepath.Join(t.TempDir(), "agit's bin dir")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(outDir, name)
	cmd := exec.Command("go", "build", "-o", out, "./cmd/agit")
	cmd.Dir = root
	if combined, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build ./cmd/agit failed: %v\n%s", err, combined)
	}
	return out
}

func runIn(t *testing.T, dir string, name string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader("")
	var combined bytes.Buffer
	cmd.Stdout = &combined
	cmd.Stderr = &combined
	err := cmd.Run()
	return combined.String(), err
}

func mustRunIn(t *testing.T, dir string, name string, args ...string) string {
	t.Helper()
	out, err := runIn(t, dir, name, args...)
	if err != nil {
		t.Fatalf("%s %v failed: %v\n%s", name, args, err, out)
	}
	return out
}

func TestPostCommitHookEndToEnd(t *testing.T) {
	if testing.Short() {
		t.Skip("builds the agit binary")
	}
	bin := buildHookTestBinary(t)

	dir := t.TempDir()
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	// Never ask a real agent provider during agit commit.
	t.Setenv("AGIT_CONTEXT_COMMAND", "")
	t.Setenv(commitInProgressEnv, "")
	mustRunIn(t, dir, "git", "init", "-q")
	mustRunIn(t, dir, "git", "config", "user.email", "agit-test@example.com")
	mustRunIn(t, dir, "git", "config", "user.name", "agit-test")
	commitFile := func(path, message string) (string, string) {
		t.Helper()
		testutil.WriteFile(t, filepath.Join(dir, path), "package x // "+message+"\n")
		mustRunIn(t, dir, "git", "add", path)
		out := mustRunIn(t, dir, "git", "commit", "-m", message)
		return strings.TrimSpace(mustRunIn(t, dir, "git", "rev-parse", "HEAD")), out
	}

	out := mustRunIn(t, dir, bin, "hooks", "install")
	if !strings.Contains(out, "installed post-commit hook") || !strings.Contains(out, "installed commit-msg hook") {
		t.Fatalf("hooks install output: %s", out)
	}
	if out := mustRunIn(t, dir, bin, "hooks", "status"); !strings.Contains(out, "post-commit: installed") || !strings.Contains(out, "commit-msg: installed") {
		t.Errorf("hooks status output: %s", out)
	}

	// 1. Plain git commit with fresh context: note attached, context consumed.
	mustRunIn(t, dir, bin, "mcp", "record-context", "--provider", "e2e-agent", "--intent", "e2e intent", "--message", "agent suggestion", "--files", "a.go")
	head, out := commitFile("a.go", "plain commit")
	if !strings.Contains(out, "agit: attached context note to ") {
		t.Errorf("git commit output lacks the hook line:\n%s", out)
	}
	note, ok := readNote(t, dir, head)
	if !ok {
		t.Fatalf("plain git commit got no note; commit output:\n%s", out)
	}
	if note.AttachedBy != attachedByHook || note.AgentContext == nil || note.AgentContext.IntentSummary != "e2e intent" {
		t.Errorf("note = %+v", note)
	}
	if delta := assertLogicStateMatchesID(t, note); strings.Join(delta.CodeReality.ActiveFiles, ",") != "a.go" {
		t.Errorf("note files = %v", delta.CodeReality.ActiveFiles)
	}
	if msg := mustRunIn(t, dir, "git", "log", "-1", "--format=%B"); !strings.Contains(msg, "Agit-Context-ID: "+note.ContextID) {
		t.Errorf("plain commit lacks the trailer naming its note %s:\n%s", note.ContextID, msg)
	}
	if _, err := os.Stat(filepath.Join(dir, ".agit", "state", "pending-note.json")); !os.IsNotExist(err) {
		t.Errorf("pending note left after the commit: %v", err)
	}
	if out := mustRunIn(t, dir, bin, "context", "status"); !strings.Contains(out, "Consumed: true") {
		t.Errorf("context status does not report consumed context:\n%s", out)
	}

	// 2. A second plain commit inside the freshness window gets nothing.
	second, out := commitFile("b.go", "second plain commit")
	if strings.Contains(out, "attached context note") {
		t.Errorf("second commit output mentions an attach:\n%s", out)
	}
	if _, ok := readNote(t, dir, second); ok {
		t.Error("second plain commit reused consumed context")
	}
	if msg := mustRunIn(t, dir, "git", "log", "-1", "--format=%B"); strings.Contains(msg, "Agit-Context-ID") {
		t.Errorf("a commit without context must get no trailer:\n%s", msg)
	}

	// 3. agit commit attaches its own note; the hook stays out of it.
	mustRunIn(t, dir, bin, "mcp", "record-context", "--provider", "e2e-agent", "--intent", "agit commit intent")
	testutil.WriteFile(t, filepath.Join(dir, "c.go"), "package x\n")
	mustRunIn(t, dir, "git", "add", "c.go")
	out = mustRunIn(t, dir, bin, "commit", "--quiet", "-m", "via agit commit")
	if strings.Contains(out, "attached context note to ") {
		t.Errorf("hook ran during agit commit (double attach):\n%s", out)
	}
	third := strings.TrimSpace(mustRunIn(t, dir, "git", "rev-parse", "HEAD"))
	if note, ok := readNote(t, dir, third); !ok || note.AttachedBy != attachedByAgitCommit || note.AgentContext == nil || note.AgentContext.IntentSummary != "agit commit intent" {
		t.Errorf("agit commit note = %+v, %v", note, ok)
	}
	if msg := mustRunIn(t, dir, "git", "log", "-1", "--format=%B"); strings.Count(msg, "Agit-Context-ID: ") != 1 {
		t.Errorf("agit commit must carry exactly its own trailer:\n%s", msg)
	}

	// 4. agit commit consumed it too, so the next plain commit gets nothing.
	fourth, _ := commitFile("d.go", "after agit commit")
	if _, ok := readNote(t, dir, fourth); ok {
		t.Error("plain commit after agit commit reused consumed context")
	}

	// 5. The hook never blocks a commit, even when agit cannot read state.
	testutil.WriteFile(t, filepath.Join(dir, ".agit", "state", "current.json"), "{corrupt")
	_, out = commitFile("e.go", "with corrupt state")
	if !strings.Contains(out, "agit: warning: post-commit hook") {
		t.Errorf("expected a hook warning in commit output:\n%s", out)
	}

	out = mustRunIn(t, dir, bin, "hooks", "uninstall")
	if !strings.Contains(out, "removed post-commit hook") || !strings.Contains(out, "removed commit-msg hook") {
		t.Errorf("hooks uninstall output: %s", out)
	}
	for _, name := range []string{"post-commit", "commit-msg"} {
		if _, err := os.Stat(filepath.Join(dir, ".git", "hooks", name)); !os.IsNotExist(err) {
			t.Errorf("%s hook file remains after uninstall: %v", name, err)
		}
	}
}

func sameFile(t *testing.T, a, b string) bool {
	t.Helper()
	ia, err := os.Stat(a)
	if err != nil {
		return false
	}
	ib, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(ia, ib)
}
