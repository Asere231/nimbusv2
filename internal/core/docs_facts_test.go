package core

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// What the handbook lists by hand and the repository knows. Each of these had
// drifted when it was looked at before 0.30.0: ten examples, five ports, five
// commands, four engines and four counts were missing or old.

func dirsIn(t *testing.T, path ...string) (names []string) {
	t.Helper()
	list, err := os.ReadDir(filepath.Join(append([]string{repoRoot(t)}, path...)...))
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range list {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	if len(names) < 2 {
		t.Fatalf("%d directories in %v; this test is not looking where it thinks", len(names), path)
	}
	return names
}

func TestTheHandbookListsEveryExample(t *testing.T) {
	doc := readDoc(t, filepath.Join(repoRoot(t), "docs", "README.md"))
	_, table, ok := strings.Cut(doc, "\n## Worked examples\n")
	if !ok {
		t.Fatal("docs/README.md has no Worked examples")
	}
	table, _, _ = strings.Cut(table, "\n## ")
	names := dirsIn(t, "examples", "terraform")
	for _, n := range dirsIn(t, "examples") {
		if n != "terraform" && n != "apps" {
			names = append(names, "../"+n)
		}
	}
	for _, n := range names {
		if !strings.Contains(table, "`"+n+"`") {
			t.Errorf("docs/README.md does not list the example %s", n)
		}
	}
}

func TestEveryPortIsInBothTables(t *testing.T) {
	root := repoRoot(t)
	src := readDoc(t, filepath.Join(root, "cmd", "nimbus", "main.go"))
	ports := regexp.MustCompile(`fs\.Int\("([a-z-]+-port)", (\d+),`).FindAllStringSubmatch(src, -1)
	if len(ports) < 11 {
		t.Fatalf("found %d ports in main.go; this test is not looking where it thinks", len(ports))
	}
	for _, name := range []string{"README.md", "INSTALL.md"} {
		doc := readDoc(t, filepath.Join(root, "docs", name))
		for _, p := range ports {
			if !strings.Contains(doc, "\n| "+p[2]+" |") {
				t.Errorf("docs/%s has no row for port %s (--%s)", name, p[2], p[1])
			}
		}
	}
}

func TestTheArchitectureNamesEveryEngine(t *testing.T) {
	doc := readDoc(t, filepath.Join(repoRoot(t), "docs", "ARCHITECTURE.md"))
	for _, n := range dirsIn(t, "internal", "engines") {
		if n == "foreigntest" {
			continue // a help for tests
		}
		if !strings.Contains(doc, "\n| `"+n+"` |") {
			t.Errorf("docs/ARCHITECTURE.md has no row for internal/engines/%s", n)
		}
	}
}

// docs/IAM.md says how much was compared with the providers' pages.
func TestTheIAMPageCountsWhatWasChecked(t *testing.T) {
	root := repoRoot(t)
	doc := readDoc(t, filepath.Join(root, "docs", "IAM.md"))
	for cloud, counted := range map[string]map[string]string{
		"aws":   {"requests": `(\d+) requests`, "policies": `the (\d+) managed policies`, "accessPolicies": `the (\d+) EKS access policies`},
		"azure": {"requests": `(\d+) requests`, "roles": `the (\d+) roles`},
		"gcp":   {"requests": `(\d+) requests`, "permissions": `each of (\d+) permissions`},
	} {
		file := "internal/" + cloud + "/testdata/iam_checked.json"
		var table map[string]json.RawMessage
		if err := json.Unmarshal([]byte(readDoc(t, filepath.Join(root, filepath.FromSlash(file)))), &table); err != nil {
			t.Fatal(err)
		}
		row := regexp.MustCompile("(?m)^.*`" + regexp.QuoteMeta(file) + "`.*$").FindString(doc)
		for key, says := range counted {
			var rows []json.RawMessage
			var byName map[string]json.RawMessage
			n := 0
			if json.Unmarshal(table[key], &rows) == nil {
				n = len(rows)
			} else if json.Unmarshal(table[key], &byName) == nil {
				n = len(byName)
			}
			if n == 0 {
				t.Fatalf("%s has no %s", file, key)
			}
			if m := regexp.MustCompile(says).FindStringSubmatch(row); m == nil || m[1] != strconv.Itoa(n) {
				t.Errorf("docs/IAM.md says %v for %s's %s, and there are %d", m, cloud, key, n)
			}
		}
	}
}

// The list at the top of docs/CLI.md is the one people read first.
func TestTheCLIPageBeginsWithEveryCommand(t *testing.T) {
	doc := readDoc(t, filepath.Join(repoRoot(t), "docs", "CLI.md"))
	list, rest, _ := strings.Cut(doc, "\n---\n")
	headings := regexp.MustCompile("(?m)^## `nimbus ([a-z -]*[a-z])").FindAllStringSubmatch(rest, -1)
	if len(headings) < 15 {
		t.Fatalf("found %d commands; this test is not looking where it thinks", len(headings))
	}
	for _, h := range headings {
		if name := strings.TrimSuffix(h[1], " --"); name != "gcp auth-token" && !strings.Contains(list, "\nnimbus "+name) {
			t.Errorf("the list at the top of docs/CLI.md has no `nimbus %s`", name)
		}
	}
}

// A page that the handbook does not list is found by nobody. The dated
// handoffs and the map's own sources are not pages of the handbook.
func TestTheHandbookListsEveryPage(t *testing.T) {
	root := repoRoot(t)
	doc := readDoc(t, filepath.Join(root, "docs", "README.md"))
	pages, err := filepath.Glob(filepath.Join(root, "docs", "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) < 12 {
		t.Fatalf("found %d pages; this test is not looking where it thinks", len(pages))
	}
	for _, p := range pages {
		name := filepath.Base(p)
		if name == "README.md" || strings.HasPrefix(name, "HANDOFF-") || strings.HasPrefix(name, "CONSTANTINOPLE-") {
			continue
		}
		if !strings.Contains(doc, "]("+name+")") {
			t.Errorf("docs/README.md does not link to %s", name)
		}
	}
}

// Blocks was added, and the first paragraph of the README went on saying that
// the page has two views. The names are those on the page's own buttons.
func TestTheReadmeNamesEveryView(t *testing.T) {
	root := repoRoot(t)
	readme := readDoc(t, filepath.Join(root, "README.md"))
	_, status, ok := strings.Cut(readme, "**Status (v")
	if !ok {
		t.Fatal("README.md has no Status")
	}
	status, _, _ = strings.Cut(status, "\n\n")
	files, err := filepath.Glob(filepath.Join(root, "internal", "ui", "static", "view-*.js"))
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"Classic"}
	for _, f := range files {
		if m := regexp.MustCompile(`(?m)^  id: "[a-z]+", label: "([^"]+)"`).FindStringSubmatch(readDoc(t, f)); m != nil {
			names = append(names, m[1])
		}
	}
	// All of them may be taken out (docs/VIEWS.md), and then views.js has no line.
	list := readDoc(t, filepath.Join(root, "internal", "ui", "static", "views.js"))
	if plugged := strings.Count(list, "VIEWS.push("); len(names)-1 != plugged {
		t.Fatalf("views.js has %d views and their files name %v; this test is not looking where it thinks", plugged, names[1:])
	}
	for _, n := range names {
		if !strings.Contains(status, "**"+n+"**") {
			t.Errorf("the Status in README.md does not name the view %s", n)
		}
	}
}

// Both pages began at `go build`, and neither said of what.
func TestTheInstallStepsBeginWithTheSource(t *testing.T) {
	root := repoRoot(t)
	mod := readDoc(t, filepath.Join(root, "go.mod"))
	m := regexp.MustCompile(`(?m)^module (\S+)`).FindStringSubmatch(mod)
	if m == nil {
		t.Fatal("go.mod names no module")
	}
	for _, name := range []string{"README.md", "docs/INSTALL.md"} {
		doc := readDoc(t, filepath.Join(root, filepath.FromSlash(name)))
		clone := strings.Index(doc, "git clone https://"+m[1])
		build := strings.Index(doc, "go build -o bin/nimbus")
		if clone < 0 || build < 0 || clone > build {
			t.Errorf("%s does not say how to get the source before it says how to build it", name)
		}
	}
}
