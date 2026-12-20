// Package core tests include the living-documentation architecture map check.
// The docs are the map agents read before changing anything, so they must describe
// the code. This test fails when `documents/architecture.md` and the Go workspace
// disagree about which top-level `internal/` packages exist, when a living doc
// names a repo path that does not exist (or stale `crates/` / `desktop-go/` paths),
// or when `documents/strategy.md` loses a section.
package core_test

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

var livingDocs = []string{
	"AGENTS.md",
	"README.md",
	"REVIEW.md",
	"documents/architecture.md",
	"documents/strategy.md",
}

var pathRoots = []string{
	"cmd/",
	"internal/",
	"desktop/",
	"deploy/",
	"docs/",
	"documents/",
	".github/",
	".githooks/",
	"scripts/",
	"site/",
	"assets/",
	"e2e/",
	"ios/",
	"testdata/",
	"crates/",
	"desktop-go/",
}

var strategySections = []string{
	"## Purpose",
	"## Priorities",
	"## Invariants",
	"## Direction",
	"## Debt register",
	"## Open decisions",
	"## Keeping this true",
}

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	root, err := filepath.Abs(filepath.Join(wd, "..", ".."))
	if err != nil {
		t.Fatalf("resolve repo root: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(root, "go.mod")); statErr != nil {
		t.Fatalf("expected go.mod at repo root %s: %v", root, statErr)
	}
	return root
}

func readDoc(t *testing.T, root, rel string) string {
	t.Helper()
	//nolint:gosec // G304: test reads static repo documentation paths.
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(data)
}

func backtickedTokens(text string) []string {
	parts := strings.Split(text, "`")
	var out []string
	for i := 1; i < len(parts); i += 2 {
		out = append(out, parts[i])
	}
	return out
}

func parsePackageTable(doc, marker string) []string {
	lines := strings.Split(doc, "\n")
	found := false
	inTable := false
	seen := make(map[string]struct{})
	for _, line := range lines {
		if !found {
			if strings.HasPrefix(line, marker) {
				found = true
			}
			continue
		}
		if strings.HasPrefix(line, "|") {
			inTable = true
			tokens := backtickedTokens(line)
			if len(tokens) > 0 && strings.HasPrefix(tokens[0], "internal/") {
				seen[strings.TrimSuffix(tokens[0], "/")] = struct{}{}
			}
		} else if inTable {
			break
		}
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func internalPackagesOnDisk(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, "internal"))
	if err != nil {
		t.Fatalf("readdir internal: %v", err)
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			out = append(out, "internal/"+e.Name())
		}
	}
	sort.Strings(out)
	return out
}

func TestPackageTableMatchesWorkspace(t *testing.T) {
	root := repoRoot(t)
	doc := readDoc(t, root, "documents/architecture.md")
	built := parsePackageTable(doc, "Built:")
	onDisk := internalPackagesOnDisk(t, root)
	if len(built) == 0 {
		t.Fatalf("documents/architecture.md must keep its \"Built:\" package table")
	}
	if !reflect.DeepEqual(built, onDisk) {
		t.Fatalf("documents/architecture.md Built table does not match internal/ packages on disk:\n  table: %v\n  disk:  %v", built, onDisk)
	}
}

func TestEveryPathInLivingDocsExists(t *testing.T) {
	root := repoRoot(t)
	var missing []string
	for _, doc := range livingDocs {
		for _, tok := range backtickedTokens(readDoc(t, root, doc)) {
			p := strings.TrimRight(tok, ".,;:)")
			hasRoot := false
			for _, r := range pathRoots {
				if strings.HasPrefix(p, r) {
					hasRoot = true
					break
				}
			}
			if !hasRoot || strings.ContainsAny(p, "<>* {") {
				continue
			}
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(p))); err != nil {
				missing = append(missing, doc+": "+p)
			}
		}
	}
	if len(missing) > 0 {
		t.Fatalf("living docs name paths that do not exist (fix the doc or the path):\n%s", strings.Join(missing, "\n"))
	}
}

func TestStrategyPageKeepsItsSections(t *testing.T) {
	root := repoRoot(t)
	doc := readDoc(t, root, "documents/strategy.md")
	lines := strings.Split(doc, "\n")
	var missing []string
	for _, sec := range strategySections {
		found := false
		for _, l := range lines {
			if strings.HasPrefix(l, sec) {
				found = true
				break
			}
		}
		if !found {
			missing = append(missing, sec)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("documents/strategy.md lost sections: %v", missing)
	}
}
