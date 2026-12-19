package main

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// The release assets are named in four places that must agree: the npm
// installer (what users download), the release workflow and the local
// release script (what gets built), and the Homebrew formula template.

func readRepoFile(t *testing.T, rel string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(raw), "\r\n", "\n")
}

func matchesOf(t *testing.T, re *regexp.Regexp, text, what string) []string {
	t.Helper()
	var out []string
	for _, m := range re.FindAllStringSubmatch(text, -1) {
		out = append(out, m[1])
	}
	if len(out) == 0 {
		t.Fatalf("found no %s", what)
	}
	sort.Strings(out)
	return out
}

// installerAssets derives every asset name scripts/install.js can request
// from its platform and arch maps.
func installerAssets(t *testing.T) []string {
	t.Helper()
	js := readRepoFile(t, "scripts/install.js")
	mapValues := func(name string) []string {
		block := regexp.MustCompile(`(?s)const ` + name + ` = \{(.*?)\};`).FindStringSubmatch(js)
		if block == nil {
			t.Fatalf("install.js has no %s", name)
		}
		return matchesOf(t, regexp.MustCompile(`:\s*"([^"]+)"`), block[1], name+" values")
	}
	var assets []string
	for _, platform := range mapValues("platformMap") {
		for _, arch := range mapValues("archMap") {
			name := "agit-" + platform + "-" + arch
			if platform == "windows" {
				name += ".exe"
			}
			assets = append(assets, name)
		}
	}
	sort.Strings(assets)
	return assets
}

func TestReleaseBuildersCoverInstallerAssets(t *testing.T) {
	want := installerAssets(t)

	workflow := matchesOf(t, regexp.MustCompile(`(?m)^\s*output:\s*(agit-\S+)\s*$`),
		readRepoFile(t, ".github/workflows/release.yml"), "workflow matrix outputs")
	script := matchesOf(t, regexp.MustCompile(`Output = "(agit-[^"]+)"`),
		readRepoFile(t, "scripts/build-release.ps1"), "build-release.ps1 targets")

	if strings.Join(workflow, " ") != strings.Join(want, " ") {
		t.Errorf("release.yml builds %v, install.js needs %v", workflow, want)
	}
	if strings.Join(script, " ") != strings.Join(workflow, " ") {
		t.Errorf("build-release.ps1 builds %v, release.yml builds %v", script, workflow)
	}
}

func TestHomebrewTemplateMatchesRelease(t *testing.T) {
	formula := readRepoFile(t, "packaging/homebrew/agit.rb.template")

	for _, want := range []string{
		`license "AGPL-3.0-only"`,
		`homepage "https://github.com/Satari4545/ai-git"`,
		// main.version is the tag (vX.Y.Z); the formula version has no v.
		`assert_match "agit v#{version}"`,
	} {
		if !strings.Contains(formula, want) {
			t.Errorf("formula template missing %s", want)
		}
	}

	installer := map[string]bool{}
	for _, name := range installerAssets(t) {
		installer[name] = true
	}
	urls := matchesOf(t, regexp.MustCompile(`url "([^"]+)"`), formula, "formula urls")
	if len(urls) != 4 {
		t.Errorf("formula has %d urls, want darwin/linux x amd64/arm64", len(urls))
	}
	const base = "https://github.com/Satari4545/ai-git-releases/releases/download/vVERSION/"
	for _, url := range urls {
		asset, ok := strings.CutPrefix(url, base)
		if !ok || !installer[asset] {
			t.Errorf("formula url %s is not a release asset under %s", url, base)
		}
	}
	if !strings.Contains(readRepoFile(t, "scripts/install.js"), `"https://github.com/Satari4545/ai-git-releases/releases/download"`) {
		t.Error("install.js and the formula download from different release repos")
	}
}
