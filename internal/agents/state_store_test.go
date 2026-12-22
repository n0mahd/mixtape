//go:build unix

package agents

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/kernel"
)

func TestFileStateStoreRoundTripPermissionsAndSymlinkRefusal(t *testing.T) {
	stateDir := t.TempDir()
	st, err := OpenFileStateStore(stateDir)
	if err != nil {
		t.Fatalf("OpenFileStateStore: %v", err)
	}

	dirInfo, err := os.Lstat(st.Dir())
	if err != nil {
		t.Fatalf("Lstat agents dir: %v", err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("expected 0700 dir perms, got %04o", got)
	}

	slug := kernel.Slug("openbot-prod")
	if _, ok, lErr := st.Load(slug); lErr != nil || ok {
		t.Fatalf("expected missing state (false, nil), got ok=%v err=%v", ok, lErr)
	}

	want := coreagents.SyncState{
		Slug:       slug,
		Provider:   coreagents.ProviderOpenBot,
		ExternalID: "agent-01",
		LastSyncAt: 1700000100,
		Files: map[string]coreagents.FileSyncEntry{
			coreagents.InstructionsFile: {
				RelPath:      coreagents.InstructionsFile,
				Kind:         coreagents.FileKindInstruction,
				BaseSHA256:   coreagents.ContentSHA256("# Hello\n"),
				RemoteRev:    "2026-01-01T00:00:00Z",
				LastSyncedAt: 1700000100,
			},
		},
		Conflicts: []coreagents.Conflict{
			{
				RelPath:      "memory/prefs.md",
				BaseSHA256:   coreagents.ContentSHA256("a"),
				LocalSHA256:  coreagents.ContentSHA256("b"),
				RemoteSHA256: coreagents.ContentSHA256("c"),
				DetectedAt:   1700000100,
				Reason:       "both changed",
			},
		},
	}

	if sErr := st.Save(want); sErr != nil {
		t.Fatalf("Save: %v", sErr)
	}

	filePath := filepath.Join(st.Dir(), "openbot-prod.json")
	fInfo, err := os.Lstat(filePath)
	if err != nil {
		t.Fatalf("Lstat state file: %v", err)
	}
	if got := fInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("expected 0600 file perms, got %04o", got)
	}

	got, ok, err := st.Load(slug)
	if err != nil || !ok {
		t.Fatalf("Load: ok=%v err=%v", ok, err)
	}
	if got.Slug != want.Slug || got.Provider != want.Provider || got.ExternalID != want.ExternalID || got.LastSyncAt != want.LastSyncAt {
		t.Fatalf("loaded metadata mismatch: got=%+v want=%+v", got, want)
	}
	if len(got.Files) != 1 || got.Files[coreagents.InstructionsFile].BaseSHA256 != want.Files[coreagents.InstructionsFile].BaseSHA256 {
		t.Fatalf("loaded files mismatch: %+v", got.Files)
	}
	if len(got.Conflicts) != 1 || got.Conflicts[0].RelPath != "memory/prefs.md" {
		t.Fatalf("loaded conflicts mismatch: %+v", got.Conflicts)
	}

	// Save a second workspace and verify deterministic List ordering.
	second := coreagents.SyncState{
		Slug:     kernel.Slug("alpha-bot"),
		Provider: coreagents.ProviderOpenBot,
		Files:    map[string]coreagents.FileSyncEntry{},
	}
	if sErr := st.Save(second); sErr != nil {
		t.Fatalf("Save second: %v", sErr)
	}
	listed, err := st.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(listed) != 2 || listed[0].Slug != "alpha-bot" || listed[1].Slug != "openbot-prod" {
		t.Fatalf("unexpected List ordering: %+v", listed)
	}

	// Delete removes cleanly.
	deleted, err := st.Delete(slug)
	if err != nil || !deleted {
		t.Fatalf("Delete: deleted=%v err=%v", deleted, err)
	}
	deletedAgain, err := st.Delete(slug)
	if err != nil || deletedAgain {
		t.Fatalf("second Delete: deleted=%v err=%v", deletedAgain, err)
	}

	// Invalid slug & invalid provider are rejected.
	if _, _, badErr := st.Load(kernel.Slug("../escape")); badErr == nil {
		t.Fatalf("expected error for traversal slug")
	}
	var storeErr coreagents.StoreError
	badSaveErr := st.Save(coreagents.SyncState{Slug: kernel.Slug("ok-slug"), Provider: coreagents.ProviderKind("bogus")})
	if !errors.As(badSaveErr, &storeErr) || storeErr.Kind != coreagents.StoreErrInvalid {
		t.Fatalf("expected StoreErrInvalid for bogus provider, got %v", badSaveErr)
	}

	// Symlink refusal on state file.
	decoy := filepath.Join(t.TempDir(), "decoy.json")
	if wErr := os.WriteFile(decoy, []byte(`{"slug":"sym-bot","provider":"openbot","files":{}}`), 0o600); wErr != nil {
		t.Fatalf("write decoy: %v", wErr)
	}
	if symErr := os.Symlink(decoy, filepath.Join(st.Dir(), "sym-bot.json")); symErr != nil {
		t.Fatalf("symlink: %v", symErr)
	}
	if _, _, lErr := st.Load(kernel.Slug("sym-bot")); lErr == nil {
		t.Fatalf("expected symlink state file Load to fail")
	}
	if sErr := st.Save(coreagents.SyncState{Slug: kernel.Slug("sym-bot"), Provider: coreagents.ProviderOpenBot}); sErr == nil {
		t.Fatalf("expected symlink state file Save to fail")
	}
	if _, dErr := st.Delete(kernel.Slug("sym-bot")); dErr == nil {
		t.Fatalf("expected symlink state file Delete to fail")
	}

	// Symlink refusal on agents directory itself.
	parent2 := t.TempDir()
	realTarget := filepath.Join(parent2, "real")
	if mkErr := os.MkdirAll(realTarget, 0o700); mkErr != nil {
		t.Fatalf("mkdir real: %v", mkErr)
	}
	if symErr := os.Symlink(realTarget, filepath.Join(parent2, "agents")); symErr != nil {
		t.Fatalf("symlink agents dir: %v", symErr)
	}
	if _, oErr := OpenFileStateStore(parent2); oErr == nil {
		t.Fatalf("expected OpenFileStateStore to refuse symlinked agents directory")
	}
}

func TestFileStateStoreConcurrentAccess(t *testing.T) {
	st, err := OpenFileStateStore(t.TempDir())
	if err != nil {
		t.Fatalf("OpenFileStateStore: %v", err)
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for step := range 5 {
				s := coreagents.SyncState{
					Slug:       kernel.Slug("concurrent-bot"),
					Provider:   coreagents.ProviderOpenBot,
					LastSyncAt: int64(idx*100 + step),
					Files:      map[string]coreagents.FileSyncEntry{},
				}
				if sErr := st.Save(s); sErr != nil {
					t.Errorf("Save: %v", sErr)
				}
				if _, _, lErr := st.Load(s.Slug); lErr != nil {
					t.Errorf("Load: %v", lErr)
				}
			}
		}(i)
	}
	wg.Wait()
}
