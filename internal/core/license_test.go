package core

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// What the license says is said in several files, and what others made is
// listed by hand. Neither shows when it goes wrong, so both are read here.

func plain(s string) string { return strings.Join(strings.Fields(s), " ") }

func TestTheLicenseIsTheSameEverywhere(t *testing.T) {
	root := repoRoot(t)
	license := plain(readDoc(t, filepath.Join(root, "LICENSE")))
	for _, want := range []string{
		"Copyright 2026 Asere231. All rights reserved.",
		"use, copy, modify, distribute, sell or sublicense",
		"prior written permission",
		// What was given away under the AGPL stays given.
		"after the tag v0.30.0", "GNU Affero General Public License, version 3",
		// What others made is not Asere231's to forbid.
		"THIRD_PARTY_NOTICES.md",
	} {
		if !strings.Contains(license, want) {
			t.Errorf("LICENSE does not say %q", want)
		}
	}
	for _, name := range []string{"README.md", "THIRD_PARTY_NOTICES.md"} {
		text := plain(readDoc(t, filepath.Join(root, name)))
		if !strings.Contains(text, "Copyright 2026 Asere231. All rights reserved.") {
			t.Errorf("%s does not say what LICENSE says", name)
		}
		for _, old := range []string{"is free software", "AGPL-3.0-only", "licensed under the GNU"} {
			if strings.Contains(text, old) {
				t.Errorf("%s still says %q, which is true of 0.30.0 only", name, old)
			}
		}
	}
}

func TestTheNoticesNameWhatOthersMade(t *testing.T) {
	root := repoRoot(t)
	notices := readDoc(t, filepath.Join(root, "THIRD_PARTY_NOTICES.md"))

	vendored, err := filepath.Glob(filepath.Join(root, "internal/ui/static/vendor/*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range vendored {
		if name := filepath.Base(path); !strings.Contains(notices, name) {
			t.Errorf("vendor/%s is in no notice", name)
		}
	}

	// A file that has moved leaves a notice about nothing.
	for _, m := range regexp.MustCompile("`((?:internal|docs|tools)/[^`]+)`").FindAllStringSubmatch(notices, -1) {
		if found, _ := filepath.Glob(filepath.Join(root, m[1])); len(found) == 0 {
			t.Errorf("the notices name %s, which is not there", m[1])
		}
	}

	// The program contains Go's own library, and Go's license asks for its
	// text beside every copy of a program built with it.
	if !strings.Contains(notices, "Copyright 2009 The Go Authors.") {
		t.Error("the notices do not have Go's license")
	}
}

// Amazon's documentation is CC BY-SA 4.0: what is made from it is shared under
// the same terms. So its tables are in files of their own with no code of
// Nimbus's in them, and each file says so.
func TestAmazonsTablesAreApartFromNimbussCode(t *testing.T) {
	root := repoRoot(t)
	const terms = "CC BY-SA 4.0"
	notices := readDoc(t, filepath.Join(root, "THIRD_PARTY_NOTICES.md"))
	if !strings.Contains(notices, terms) {
		t.Errorf("the notices do not name %s", terms)
	}
	const name = "internal/aws/eks_access_tables.go"
	if !strings.Contains(notices, name) {
		t.Errorf("the notices do not name %s", name)
	}
	src, err := os.ReadFile(filepath.Join(root, name))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), terms) {
		t.Errorf("%s does not say that it is under %s", name, terms)
	}
	if regexp.MustCompile(`(?m)^(func|type) `).Match(src) {
		t.Errorf("%s has code in it; only the tables belong there", name)
	}
	code, err := os.ReadFile(filepath.Join(root, "internal/aws/eks_access_policies.go"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(code), "eksAccessPolicies = map") {
		t.Error("the tables are still among Nimbus's code")
	}
}
