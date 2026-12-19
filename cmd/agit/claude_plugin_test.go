package main

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// The Claude Code marketplace (.claude-plugin/marketplace.json) and the
// plugins it lists (plugins/<name>/) are checked here against the rules in
// https://code.claude.com/docs/en/plugins/marketplace-reference and
// https://code.claude.com/docs/en/plugins/manifest-reference, because CI
// can't run `claude plugin validate`. Each plugin pins its version, so users
// get an update only when it changes; it must track package.json.

const marketplacePath = ".claude-plugin/marketplace.json"

// repoPath is a repo-relative slash path as an OS path from this package.
func repoPath(rel string) string {
	return filepath.Join("..", "..", filepath.FromSlash(rel))
}

// decodeRepoJSON parses a repo JSON file into v, failing the test on
// invalid JSON or trailing data.
func decodeRepoJSON(t *testing.T, rel string, v any) {
	t.Helper()
	raw, err := os.ReadFile(repoPath(rel))
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(v); err != nil {
		t.Fatalf("%s: invalid JSON: %v", rel, err)
	}
	if dec.More() {
		t.Fatalf("%s: trailing data after the JSON value", rel)
	}
}

func unknownKeys(obj map[string]json.RawMessage, known ...string) []string {
	var out []string
	for key := range obj {
		found := false
		for _, k := range known {
			if key == k {
				found = true
				break
			}
		}
		if !found {
			out = append(out, key)
		}
	}
	sort.Strings(out)
	return out
}

// Keys Claude Code reads; anything else is silently ignored (a typo) and
// `claude plugin validate` warns about it. A marketplace entry takes every
// plugin.json key except the directory listing ones, plus its own.
var (
	marketplaceKeys = []string{"$schema", "name", "owner", "plugins", "description", "version",
		"metadata", "forceRemoveDeletedPlugins", "allowCrossMarketplaceDependenciesOn", "renames"}
	sharedManifestKeys = []string{"$schema", "name", "displayName", "version", "description", "author",
		"homepage", "repository", "license", "keywords", "metadata", "defaultEnabled", "engines",
		"dependencies", "network", "userConfig", "types", "channels", "skills", "commands", "agents",
		"hooks", "mcpServers", "lspServers", "outputStyles", "workflows", "experimental"}
	manifestKeys = append([]string{"icon", "documentationUrl", "supportUrl", "privacyPolicyUrl",
		"termsOfServiceUrl"}, sharedManifestKeys...)
	entryKeys = append([]string{"source", "category", "tags", "strict", "relevance", "headers",
		"headersHelper"}, sharedManifestKeys...)
	componentKeys = []string{"skills", "commands", "agents", "hooks", "mcpServers", "lspServers",
		"outputStyles", "workflows"}
)

var (
	marketplaceNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	pluginNameRe      = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	reservedNameRe    = regexp.MustCompile(`(?i)^(claude|anthropic|anthropics|cc-plugin)([-_.]|$)`)
)

type marketplaceEntry struct {
	Name    string          `json:"name"`
	Source  json.RawMessage `json:"source"`
	Version *string         `json:"version"`
}

type marketplaceFile struct {
	Name  string `json:"name"`
	Owner struct {
		Name string `json:"name"`
	} `json:"owner"`
	Plugins []marketplaceEntry `json:"plugins"`
}

func TestClaudeMarketplaceManifest(t *testing.T) {
	var raw map[string]json.RawMessage
	decodeRepoJSON(t, marketplacePath, &raw)
	if extra := unknownKeys(raw, marketplaceKeys...); len(extra) > 0 {
		t.Errorf("%s: unknown top-level keys %v", marketplacePath, extra)
	}

	var m marketplaceFile
	decodeRepoJSON(t, marketplacePath, &m)
	if !marketplaceNameRe.MatchString(m.Name) || strings.Contains(m.Name, "..") || reservedNameRe.MatchString(m.Name) {
		t.Errorf("marketplace name %q: want letters, digits, '.', '_', '-', not a reserved claude/anthropic name", m.Name)
	}
	if m.Owner.Name == "" {
		t.Error("marketplace owner.name is required")
	}
	if len(m.Plugins) == 0 {
		t.Fatal("marketplace lists no plugins")
	}

	var entries []map[string]json.RawMessage
	if err := json.Unmarshal(raw["plugins"], &entries); err != nil {
		t.Fatalf("%s: plugins: %v", marketplacePath, err)
	}

	for i, entry := range m.Plugins {
		if extra := unknownKeys(entries[i], entryKeys...); len(extra) > 0 {
			t.Errorf("plugin entry %q: unknown keys %v", entry.Name, extra)
		}
		if !pluginNameRe.MatchString(entry.Name) || reservedNameRe.MatchString(entry.Name) {
			t.Errorf("plugin entry name %q: want kebab-case, not a reserved claude/anthropic name", entry.Name)
		}
		if entry.Version != nil {
			t.Errorf("plugin entry %q sets version; keep it only in plugin.json (Claude Code uses plugin.json and validate warns)", entry.Name)
		}
		var source string
		if err := json.Unmarshal(entry.Source, &source); err != nil {
			t.Errorf("plugin entry %q: source must be a relative path string inside this repo: %s", entry.Name, entry.Source)
			continue
		}
		if !strings.HasPrefix(source, "./") || strings.Contains(source, "..") || strings.Contains(source, `\`) {
			t.Errorf("plugin entry %q: source %q must start with ./, use forward slashes, and not contain ..", entry.Name, source)
			continue
		}
		checkClaudePlugin(t, entry.Name, path.Clean(source))
	}
}

// checkClaudePlugin validates one plugin directory (repo-relative, slash
// separated) listed under entryName.
func checkClaudePlugin(t *testing.T, entryName, dir string) {
	t.Helper()

	if info, err := os.Stat(repoPath(dir)); err != nil || !info.IsDir() {
		t.Fatalf("plugin %q: source directory %s does not exist", entryName, dir)
	}

	// Every JSON file in the plugin must parse.
	err := filepath.WalkDir(repoPath(dir), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || filepath.Ext(p) != ".json" {
			return err
		}
		rel, _ := filepath.Rel(repoPath(""), p)
		var v any
		decodeRepoJSON(t, filepath.ToSlash(rel), &v)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	manifestPath := dir + "/.claude-plugin/plugin.json"
	var manifest map[string]json.RawMessage
	decodeRepoJSON(t, manifestPath, &manifest)
	if extra := unknownKeys(manifest, manifestKeys...); len(extra) > 0 {
		t.Errorf("%s: unknown top-level keys %v", manifestPath, extra)
	}
	var meta struct {
		Name        string `json:"name"`
		Version     string `json:"version"`
		Description string `json:"description"`
		Author      struct {
			Name string `json:"name"`
		} `json:"author"`
	}
	decodeRepoJSON(t, manifestPath, &meta)
	if meta.Name != entryName {
		t.Errorf("%s: name %q differs from the marketplace entry name %q (installs by manifest name fail)", manifestPath, meta.Name, entryName)
	}
	if meta.Description == "" || meta.Author.Name == "" {
		t.Errorf("%s: description and author.name should be set (validate warns)", manifestPath)
	}

	var pkg struct {
		Version string `json:"version"`
	}
	decodeRepoJSON(t, "package.json", &pkg)
	if meta.Version != pkg.Version {
		t.Errorf("%s: version %q, package.json is %q (bump both on release, see RELEASING.md)", manifestPath, meta.Version, pkg.Version)
	}

	// Component paths in the manifest must start with ./ and exist.
	for _, key := range componentKeys {
		value, ok := manifest[key]
		if !ok {
			continue
		}
		var paths []string
		var one string
		if json.Unmarshal(value, &one) == nil {
			paths = []string{one}
		} else {
			var list []any
			if json.Unmarshal(value, &list) == nil {
				for _, item := range list {
					if s, ok := item.(string); ok {
						paths = append(paths, s)
					}
				}
			}
		}
		for _, p := range paths {
			if p == "." && key == "skills" {
				continue
			}
			if !strings.HasPrefix(p, "./") || strings.Contains(p, "..") {
				t.Errorf("%s: %s path %q must start with ./ and stay inside the plugin", manifestPath, key, p)
				continue
			}
			if _, err := os.Stat(repoPath(dir + "/" + p)); err != nil {
				t.Errorf("%s: %s path %q not found", manifestPath, key, p)
			}
		}
	}

	checkPluginMCPServers(t, dir)
	checkPluginHooks(t, dir)
	checkPluginSkills(t, dir)
}

func checkPluginMCPServers(t *testing.T, dir string) {
	t.Helper()

	rel := dir + "/.mcp.json"
	if _, err := os.Stat(repoPath(rel)); err != nil {
		return
	}
	var cfg struct {
		MCPServers map[string]struct {
			Command string   `json:"command"`
			Args    []string `json:"args"`
		} `json:"mcpServers"`
	}
	decodeRepoJSON(t, rel, &cfg)
	if len(cfg.MCPServers) == 0 {
		t.Errorf("%s: no servers under mcpServers", rel)
	}
	for name, server := range cfg.MCPServers {
		if server.Command == "" || strings.ContainsAny(server.Command, " \t") {
			t.Errorf("%s: server %q needs a command without spaces (arguments go in args)", rel, name)
		}
	}
}

func checkPluginHooks(t *testing.T, dir string) {
	t.Helper()

	rel := dir + "/hooks/hooks.json"
	if _, err := os.Stat(repoPath(rel)); err != nil {
		return
	}
	var file struct {
		Hooks map[string][]struct {
			Matcher string `json:"matcher"`
			Hooks   []struct {
				Type    string   `json:"type"`
				Command string   `json:"command"`
				Args    []string `json:"args"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	decodeRepoJSON(t, rel, &file)
	if len(file.Hooks) == 0 {
		t.Fatalf("%s: a hooks file needs its event map under a top-level \"hooks\" key", rel)
	}
	for event, groups := range file.Hooks {
		for _, group := range groups {
			if len(group.Hooks) == 0 {
				t.Errorf("%s: %s matcher group has no hooks", rel, event)
			}
			for _, h := range group.Hooks {
				if h.Type == "command" && strings.TrimSpace(h.Command) == "" {
					t.Errorf("%s: %s command hook has no command", rel, event)
				}
			}
		}
	}
}

func checkPluginSkills(t *testing.T, dir string) {
	t.Helper()

	skills, err := os.ReadDir(repoPath(dir + "/skills"))
	if os.IsNotExist(err) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	for _, skill := range skills {
		if !skill.IsDir() {
			continue
		}
		rel := dir + "/skills/" + skill.Name() + "/SKILL.md"
		raw, err := os.ReadFile(repoPath(rel))
		if err != nil {
			t.Errorf("skill %s: %v", skill.Name(), err)
			continue
		}
		text := strings.ReplaceAll(string(raw), "\r\n", "\n")
		front, body, ok := strings.Cut(strings.TrimPrefix(text, "---\n"), "\n---\n")
		if !strings.HasPrefix(text, "---\n") || !ok {
			t.Errorf("%s: frontmatter must open on the first line and close with ---", rel)
			continue
		}
		if !regexp.MustCompile(`(?m)^description: \S`).MatchString(front) {
			t.Errorf("%s: frontmatter needs a description", rel)
		}
		if strings.TrimSpace(body) == "" {
			t.Errorf("%s: skill body is empty", rel)
		}
	}
}
