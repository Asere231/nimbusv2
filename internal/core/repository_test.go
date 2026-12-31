package core

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Nimbus moved to a repository of its own after 0.30.0, and the module is
// named after it: `go install` refuses a module whose path is not the place it
// came from. The old repository is private, so a link to it leads nowhere.
//
// What was written about the old one keeps its name, because the runs and the
// commits it speaks of are there: the changelog and the dated handoffs.
func TestOnlyHistoryNamesTheOldRepository(t *testing.T) {
	root := repoRoot(t)
	old := regexp.MustCompile(`Asere231/` + `nimbus($|[^v]|v[^2])`) // in two parts, or this line would match
	read := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			switch rel {
			case ".git", ".claude", "bin", "docs/prompts":
				return filepath.SkipDir
			}
			if d.Name() == ".terraform" || d.Name() == ".venv" {
				return filepath.SkipDir
			}
			return nil
		}
		if rel == "docs/CHANGELOG.md" || strings.HasPrefix(rel, "docs/HANDOFF-") {
			return nil
		}
		switch filepath.Ext(rel) {
		case ".go", ".mod", ".md", ".yml", ".txt", ".js", ".mjs", ".sh", ".tf", ".html":
		default:
			return nil
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		read++
		for i, line := range strings.Split(string(text), "\n") {
			if old.MatchString(line) {
				t.Errorf("%s:%d names the old repository: %s", rel, i+1, strings.TrimSpace(line))
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// A walk that found nothing to read proves nothing.
	if read < 500 {
		t.Fatalf("read only %d files", read)
	}
}
