package harness

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const fixturesRoot = "../../crates/mixtape-harness/tests/fixtures"

var (
	usedFixturesMu sync.Mutex
	usedFixtures   = make(map[string]struct{})
)

func recordFixtureUse(rel string) {
	usedFixturesMu.Lock()
	defer usedFixturesMu.Unlock()
	usedFixtures[filepath.ToSlash(rel)] = struct{}{}
}

func readFixtureBytes(t *testing.T, rel string) []byte {
	t.Helper()
	recordFixtureUse(rel)
	full := filepath.Join(fixturesRoot, filepath.FromSlash(rel))
	data, err := os.ReadFile(full) // #nosec G304 -- reading checked-in test fixtures
	if err != nil {
		t.Fatalf("read fixture %s: %v", rel, err)
	}
	return data
}

func readFixtureString(t *testing.T, rel string) string {
	t.Helper()
	return string(readFixtureBytes(t, rel))
}

func assertGolden(t *testing.T, rel string, got []byte) {
	t.Helper()
	want := readFixtureBytes(t, rel)
	if !bytes.Equal(got, want) {
		t.Fatalf("golden fixture %s mismatch!\n--- WANT (%d bytes) ---\n%s\n--- GOT (%d bytes) ---\n%s",
			rel, len(want), string(want), len(got), string(got))
	}
}

func requireWrite(t *testing.T, ch Change) []byte {
	t.Helper()
	if ch.Kind != ChangeWrite {
		t.Fatalf("expected ChangeWrite, got kind=%v", ch.Kind)
	}
	return ch.Bytes
}

func mustParseJSON(t *testing.T, data []byte) *JSONValue {
	t.Helper()
	v, err := ParseStrictJSON(data)
	if err != nil {
		t.Fatalf("ParseStrictJSON failed: %v\n%s", err, string(data))
	}
	return v
}

func mustReadHarnessesDoc(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("../../crates/mixtape-harness/HARNESSES.md") // #nosec G304 -- reading checked-in docs
	if err != nil {
		t.Fatalf("read HARNESSES.md: %v", err)
	}
	return string(data)
}

func stringsMap(pairs [][2]string) map[string]string {
	m := make(map[string]string, len(pairs))
	for _, p := range pairs {
		m[p[0]] = p[1]
	}
	return m
}

func stringSet(items ...string) map[string]struct{} {
	m := make(map[string]struct{}, len(items))
	for _, s := range items {
		m[s] = struct{}{}
	}
	return m
}

func harnessSet(kinds ...Kind) map[Kind]struct{} {
	m := make(map[Kind]struct{}, len(kinds))
	for _, k := range kinds {
		m[k] = struct{}{}
	}
	return m
}

func collectAllFixtures(t *testing.T) []string {
	t.Helper()
	var list []string
	err := filepath.WalkDir(fixturesRoot, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		rel, errRel := filepath.Rel(fixturesRoot, p)
		if errRel != nil {
			return errRel
		}
		list = append(list, filepath.ToSlash(rel))
		return nil
	})
	if err != nil {
		t.Fatalf("walk fixtures: %v", err)
	}
	return list
}

func containsSubstring(list []string, sub string) bool {
	for _, s := range list {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
