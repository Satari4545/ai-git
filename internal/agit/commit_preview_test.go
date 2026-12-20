package agit

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Satari4545/ai-git/internal/state"
	"github.com/Satari4545/ai-git/internal/testutil"
)

func TestParseCommitArgsStaging(t *testing.T) {
	tests := []struct {
		args      []string
		all       bool
		include   bool
		only      bool
		amend     bool
		pathspecs []string
		separator int
	}{
		{args: []string{"-a", "-m", "x"}, all: true, separator: -1},
		{args: []string{"-am", "x"}, all: true, separator: -1},
		{args: []string{"-sam", "x"}, all: true, separator: -1},
		{args: []string{"--all", "-m", "x"}, all: true, separator: -1},
		{args: []string{"-a", "--no-all", "-m", "x"}, separator: -1},
		{args: []string{"-m", "x", "--", "a.go", "-b"}, pathspecs: []string{"a.go", "-b"}, separator: 2},
		{args: []string{"-m", "x", "a.go"}, pathspecs: []string{"a.go"}, separator: -1},
		{args: []string{"a.go", "-m", "x"}, pathspecs: []string{"a.go"}, separator: -1},
		{args: []string{"-i", "-m", "x", "a.go"}, include: true, pathspecs: []string{"a.go"}, separator: -1},
		{args: []string{"--include", "-m", "x", "a.go"}, include: true, pathspecs: []string{"a.go"}, separator: -1},
		{args: []string{"-om", "x", "a.go"}, only: true, pathspecs: []string{"a.go"}, separator: -1},
		{args: []string{"--amend", "--only", "-m", "x"}, amend: true, only: true, separator: -1},
		{args: []string{"--amend", "--no-edit"}, amend: true, separator: -1},
		// Values of options are not pathspecs.
		{args: []string{"--author", "A <a@x>", "-m", "x", "-U", "3", "--date=now"}, separator: -1},
		{args: []string{"-t", "tmpl", "-C", "HEAD", "-uno", "-Skey"}, separator: -1},
		{args: []string{"--end-of-options", "-a"}, pathspecs: []string{"-a"}, separator: 0},
		{args: []string{"-m", "x", "-"}, pathspecs: []string{"-"}, separator: -1},
	}
	for _, tt := range tests {
		p := parseCommitArgs(tt.args)
		if p.all != tt.all || p.include != tt.include || p.only != tt.only || p.amend != tt.amend ||
			!slices.Equal(p.pathspecs, tt.pathspecs) || p.separator != tt.separator {
			t.Errorf("parseCommitArgs(%q) = all %v include %v only %v amend %v pathspecs %q separator %d; want %v %v %v %v %q %d",
				tt.args, p.all, p.include, p.only, p.amend, p.pathspecs, p.separator,
				tt.all, tt.include, tt.only, tt.amend, tt.pathspecs, tt.separator)
		}
	}
}

func TestWithCommitOptionsStaysBeforeSeparator(t *testing.T) {
	got := withCommitOptions([]string{"-m", "msg", "--", "a.go"}, "-m", "Agit-Context-ID: x")
	want := []string{"-m", "msg", "-m", "Agit-Context-ID: x", "--", "a.go"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("withCommitOptions = %q, want %q", got, want)
	}
	got = withCommitOptions([]string{"-am", "msg"}, "-m", "t")
	if want := []string{"-am", "msg", "-m", "t"}; !reflect.DeepEqual(got, want) {
		t.Errorf("withCommitOptions without -- = %q, want %q", got, want)
	}
	// A "--" that is an option's value is not the separator.
	got = withCommitOptions([]string{"-m", "--"}, "-m", "t")
	if want := []string{"-m", "--", "-m", "t"}; !reflect.DeepEqual(got, want) {
		t.Errorf("withCommitOptions with -m -- = %q, want %q", got, want)
	}
}

// committedFiles lists the files HEAD changes relative to its first
// parent (everything, for a root commit): what the commit contains.
func committedFiles(t *testing.T, dir string) []string {
	t.Helper()
	out := testutil.RunGit(t, dir, "-c", "core.quotePath=false", "diff-tree", "--no-commit-id", "-r", "--root", "--name-only", "HEAD")
	files := strings.Fields(out)
	slices.Sort(files)
	return files
}

func seedPreviewRepo(t *testing.T, dir string) {
	t.Helper()
	for path, content := range map[string]string{
		"a.go":           "package a\n",
		"b.go":           "package b\n",
		"sub/s.go":       "package sub\n",
		"docs/readme.md": "# docs\n",
	} {
		testutil.StageFile(t, dir, path, content)
	}
	testutil.RunGit(t, dir, "commit", "-qm", "seed")
}

// TestCommitRecordsWhatTheCommitContains: whatever git commit stages on
// its own (-a, -i, --only, pathspecs) or replaces (--amend), the note's
// file list and diffstat are the commit's, and the trailer still matches.
func TestCommitRecordsWhatTheCommitContains(t *testing.T) {
	t.Setenv("AGIT_CONTEXT_COMMAND", "")

	write := func(t *testing.T, dir, path, content string) {
		t.Helper()
		testutil.WriteFile(t, filepath.Join(dir, filepath.FromSlash(path)), content)
	}
	// mixedChanges leaves a modified tracked file, a staged new file, an
	// unstaged deletion and an untracked file.
	mixedChanges := func(t *testing.T, dir string) {
		t.Helper()
		write(t, dir, "a.go", "package a // changed\n")
		testutil.StageFile(t, dir, "c.go", "package c\n")
		if err := os.Remove(filepath.Join(dir, "b.go")); err != nil {
			t.Fatal(err)
		}
		write(t, dir, "untracked.go", "package u\n")
	}

	tests := []struct {
		name  string
		seed  bool
		setup func(t *testing.T, dir string)
		args  []string
		want  []string
	}{
		{
			name: "staged only (unchanged behavior)", seed: true,
			setup: mixedChanges,
			args:  []string{"-m", "x"},
			want:  []string{"c.go"},
		},
		{
			name: "-a", seed: true,
			setup: mixedChanges,
			args:  []string{"-a", "-m", "x"},
			want:  []string{"a.go", "b.go", "c.go"},
		},
		{
			name: "-am cluster", seed: true,
			setup: mixedChanges,
			args:  []string{"-am", "x"},
			want:  []string{"a.go", "b.go", "c.go"},
		},
		{
			name: "pathspec after --", seed: true,
			setup: mixedChanges,
			args:  []string{"-m", "x", "--", "a.go"},
			want:  []string{"a.go"},
		},
		{
			name: "pathspec without --", seed: true,
			setup: mixedChanges,
			args:  []string{"-m", "x", "a.go"},
			want:  []string{"a.go"},
		},
		{
			name: "--only", seed: true,
			setup: mixedChanges,
			args:  []string{"-o", "-m", "x", "a.go"},
			want:  []string{"a.go"},
		},
		{
			name: "--include", seed: true,
			setup: mixedChanges,
			args:  []string{"-i", "-m", "x", "a.go"},
			want:  []string{"a.go", "c.go"},
		},
		{
			name: "pathspec naming a deleted file", seed: true,
			setup: mixedChanges,
			args:  []string{"-m", "x", "--", "b.go"},
			want:  []string{"b.go"},
		},
		{
			name: "pathspec naming a newly staged file", seed: true,
			setup: func(t *testing.T, dir string) {
				mixedChanges(t, dir)
				testutil.StageFile(t, dir, "n.go", "package n\n")
			},
			args: []string{"-m", "x", "n.go"},
			want: []string{"n.go"},
		},
		{
			name: "glob pathspec", seed: true,
			setup: func(t *testing.T, dir string) {
				mixedChanges(t, dir)
				write(t, dir, "docs/readme.md", "# docs, changed\n")
				write(t, dir, "sub/s.go", "package sub // changed\n")
			},
			args: []string{"-m", "x", "--", "*.md"},
			want: []string{"docs/readme.md"},
		},
		{
			name: "pathspec relative to a subdirectory", seed: true,
			setup: func(t *testing.T, dir string) {
				mixedChanges(t, dir)
				write(t, dir, "sub/s.go", "package sub // changed\n")
				chdirTo(t, filepath.Join(dir, "sub"))
			},
			args: []string{"-m", "x", "s.go"},
			want: []string{"sub/s.go"},
		},
		{
			name: "--pathspec-from-file",
			seed: true,
			setup: func(t *testing.T, dir string) {
				mixedChanges(t, dir)
				write(t, dir, "sub/s.go", "package sub // changed\n")
				list := filepath.Join(t.TempDir(), "paths.txt")
				testutil.WriteFile(t, list, "a.go\n\"sub/s.go\"\n")
				t.Setenv("AGIT_TEST_PATHSPEC_FILE", list)
			},
			args: []string{"-m", "x", "--pathspec-from-file=$AGIT_TEST_PATHSPEC_FILE"},
			want: []string{"a.go", "sub/s.go"},
		},
		{
			name: "first commit with a pathspec",
			setup: func(t *testing.T, dir string) {
				testutil.StageFile(t, dir, "a.go", "package a\n")
				testutil.StageFile(t, dir, "b.go", "package b\n")
			},
			args: []string{"-m", "x", "a.go"},
			want: []string{"a.go"},
		},
		{
			name: "first commit with -a",
			setup: func(t *testing.T, dir string) {
				testutil.StageFile(t, dir, "a.go", "package a\n")
				write(t, dir, "a.go", "package a // after staging\n")
				write(t, dir, "untracked.go", "package u\n")
			},
			args: []string{"-a", "-m", "x"},
			want: []string{"a.go"},
		},
		{
			name: "--amend", seed: true,
			setup: func(t *testing.T, dir string) {
				testutil.CommitFile(t, dir, "b.go", "package b // second\n", "second")
				testutil.StageFile(t, dir, "c.go", "package c\n")
			},
			args: []string{"--amend", "-m", "x"},
			want: []string{"b.go", "c.go"},
		},
		{
			name: "--amend --only without paths", seed: true,
			setup: func(t *testing.T, dir string) {
				testutil.CommitFile(t, dir, "b.go", "package b // second\n", "second")
				testutil.StageFile(t, dir, "c.go", "package c\n")
			},
			args: []string{"--amend", "--only", "-m", "x"},
			want: []string{"b.go"},
		},
		{
			name: "--amend -a", seed: true,
			setup: func(t *testing.T, dir string) {
				testutil.CommitFile(t, dir, "b.go", "package b // second\n", "second")
				write(t, dir, "a.go", "package a // changed\n")
			},
			args: []string{"--amend", "-a", "-m", "x"},
			want: []string{"a.go", "b.go"},
		},
		{
			name: "--amend of the root commit",
			setup: func(t *testing.T, dir string) {
				testutil.CommitFile(t, dir, "a.go", "package a\n", "root")
				testutil.StageFile(t, dir, "b.go", "package b\n")
			},
			args: []string{"--amend", "-m", "x"},
			want: []string{"a.go", "b.go"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := testutil.InitRepo(t)
			if tt.seed {
				seedPreviewRepo(t, dir)
			}
			tt.setup(t, dir)
			args := []string{"--quiet", "--allow-missing-context"}
			for _, a := range tt.args {
				args = append(args, os.ExpandEnv(a))
			}

			stderr := captureStderr(t, func() {
				captureStdout(t, func() {
					if err := Commit(args); err != nil {
						t.Fatalf("Commit(%q): %v", args, err)
					}
				})
			})
			if strings.Contains(stderr, "warning") {
				t.Errorf("unexpected warning: %s", stderr)
			}

			got := committedFiles(t, dir)
			if !slices.Equal(got, tt.want) {
				t.Fatalf("the commit contains %q, want %q (test setup is off)", got, tt.want)
			}
			note, ok := readNote(t, dir, "HEAD")
			if !ok {
				t.Fatal("no note on HEAD")
			}
			delta := assertLogicStateMatchesID(t, note)
			recorded := append([]string{}, delta.CodeReality.ActiveFiles...)
			slices.Sort(recorded)
			if !slices.Equal(recorded, got) {
				t.Errorf("note records files %q, the commit contains %q", recorded, got)
			}
			for _, f := range got {
				if !strings.Contains(delta.CodeReality.DiffStat, f) {
					t.Errorf("diffstat lacks %s:\n%s", f, delta.CodeReality.DiffStat)
				}
			}
			msg := testutil.RunGit(t, dir, "log", "-1", "--format=%B")
			if !strings.Contains(msg, "Agit-Context-ID: "+note.ContextID) {
				t.Errorf("trailer does not name the note's context ID %s:\n%s", note.ContextID, msg)
			}
		})
	}
}

// TestPreviewCommitLeavesIndexAlone: replaying -a or a partial commit
// happens in a copy; the user's index file is byte-for-byte unchanged and
// the temporary index is removed.
func TestPreviewCommitLeavesIndexAlone(t *testing.T) {
	dir := testutil.InitRepo(t)
	seedPreviewRepo(t, dir)
	testutil.WriteFile(t, filepath.Join(dir, "a.go"), "package a // changed\n")
	testutil.StageFile(t, dir, "c.go", "package c\n")
	indexPath := filepath.Join(dir, ".git", "index")

	for _, args := range [][]string{{"-a"}, {"--", "a.go"}, {"-i", "a.go"}, {"--amend", "--only"}} {
		before, err := os.ReadFile(indexPath)
		if err != nil {
			t.Fatal(err)
		}
		snap, cleanup, err := previewCommit(parseCommitArgs(args))
		if err != nil {
			t.Fatalf("previewCommit(%q): %v", args, err)
		}
		if _, _, _, err := state.CaptureSnapshot("intent", snap); err != nil {
			t.Fatal(err)
		}
		cleanup()
		after, err := os.ReadFile(indexPath)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(before, after) {
			t.Errorf("previewCommit(%q) changed .git/index", args)
		}
		if snap.IndexFile == "" {
			t.Errorf("previewCommit(%q) used no temporary index", args)
		} else if _, err := os.Stat(snap.IndexFile); !os.IsNotExist(err) {
			t.Errorf("temporary index %s left behind: %v", snap.IndexFile, err)
		}
	}
	if staged := strings.Fields(testutil.RunGit(t, dir, "diff", "--cached", "--name-only")); !slices.Equal(staged, []string{"c.go"}) {
		t.Errorf("staged files = %q, want only c.go", staged)
	}
}

// TestCaptureSnapshotDefaultMatchesCapture keeps the zero snapshot equal
// to the staged capture agit always recorded.
func TestCaptureSnapshotDefaultMatchesCapture(t *testing.T) {
	dir := testutil.InitRepo(t)
	seedPreviewRepo(t, dir)
	testutil.StageFile(t, dir, "c.go", "package c\n")

	_, _, raw, err := state.Capture("intent")
	if err != nil {
		t.Fatal(err)
	}
	var delta state.LogicDelta
	if err := json.Unmarshal(raw, &delta); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(delta.CodeReality.ActiveFiles, []string{"c.go"}) || !strings.Contains(delta.CodeReality.GitStatus, "A  c.go") {
		t.Errorf("Capture = files %q status %q", delta.CodeReality.ActiveFiles, delta.CodeReality.GitStatus)
	}
}
