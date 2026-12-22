//go:build unix

package routines

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/kernel"
	coreroutines "github.com/n0mahd/mixtape/internal/core/routines"
)

func TestFileStateStoreRoundTripPermissionsAndSymlinkRefusal(t *testing.T) {
	stateDir := t.TempDir()
	st, err := OpenFileStateStore(stateDir)
	if err != nil {
		t.Fatalf("OpenFileStateStore: %v", err)
	}

	dirInfo, err := os.Lstat(st.Dir())
	if err != nil {
		t.Fatalf("Lstat routines dir: %v", err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("expected 0700 dir perms, got %04o", got)
	}

	key := kernel.Slug("t3-dev-box")
	if _, ok, lErr := st.Load(key); lErr != nil || ok {
		t.Fatalf("expected missing state (false, nil), got ok=%v err=%v", ok, lErr)
	}

	want := coreroutines.SyncState{
		SourceKey:  key,
		Source:     coreroutines.SourceT3,
		Machine:    "dev-box",
		LastSyncAt: 1700000100,
		Routines: map[kernel.Slug]coreroutines.RoutineSyncEntry{
			"dev-box-morning-112233": {
				Slug:             "dev-box-morning-112233",
				ExternalID:       "task-01",
				BaseConfigSHA256: coreroutines.ContentSHA256("cfg"),
				BasePromptSHA256: coreroutines.ContentSHA256("prompt"),
				BaseCombinedSHA:  coreroutines.ContentSHA256("combined"),
				RemoteRev:        "2026-12-22T00:00:00Z",
				LastSyncedAt:     1700000100,
			},
		},
		Conflicts: []coreroutines.Conflict{
			{
				Slug:         "dev-box-conflict-445566",
				BaseSHA256:   coreroutines.ContentSHA256("a"),
				LocalSHA256:  coreroutines.ContentSHA256("b"),
				RemoteSHA256: coreroutines.ContentSHA256("c"),
				DetectedAt:   1700000100,
				Reason:       "both changed",
			},
		},
	}

	if sErr := st.Save(want); sErr != nil {
		t.Fatalf("Save: %v", sErr)
	}

	filePath := filepath.Join(st.Dir(), "t3-dev-box.json")
	fInfo, err := os.Lstat(filePath)
	if err != nil {
		t.Fatalf("Lstat state file: %v", err)
	}
	if got := fInfo.Mode().Perm(); got != 0o600 {
		t.Fatalf("expected 0600 file perms, got %04o", got)
	}

	got, ok, err := st.Load(key)
	if err != nil || !ok {
		t.Fatalf("Load: ok=%v err=%v", ok, err)
	}
	if got.SourceKey != want.SourceKey || got.Source != want.Source || got.Machine != want.Machine || got.LastSyncAt != want.LastSyncAt {
		t.Fatalf("loaded metadata mismatch: got=%+v want=%+v", got, want)
	}
	if len(got.Routines) != 1 || got.Routines["dev-box-morning-112233"].BaseCombinedSHA != want.Routines["dev-box-morning-112233"].BaseCombinedSHA {
		t.Fatalf("loaded routines mismatch: %+v", got.Routines)
	}
	if len(got.Conflicts) != 1 || got.Conflicts[0].Slug != "dev-box-conflict-445566" {
		t.Fatalf("loaded conflicts mismatch: %+v", got.Conflicts)
	}

	// Save a second source key and verify deterministic List ordering.
	second := coreroutines.SyncState{
		SourceKey: kernel.Slug("t3-alpha"),
		Source:    coreroutines.SourceT3,
		Routines:  map[kernel.Slug]coreroutines.RoutineSyncEntry{},
	}
	if sErr := st.Save(second); sErr != nil {
		t.Fatalf("Save second: %v", sErr)
	}
	listed, err := st.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(listed) != 2 || listed[0].SourceKey != "t3-alpha" || listed[1].SourceKey != "t3-dev-box" {
		t.Fatalf("unexpected List ordering: %+v", listed)
	}

	// Delete removes cleanly.
	deleted, err := st.Delete(key)
	if err != nil || !deleted {
		t.Fatalf("Delete: deleted=%v err=%v", deleted, err)
	}
	deletedAgain, err := st.Delete(key)
	if err != nil || deletedAgain {
		t.Fatalf("second Delete: deleted=%v err=%v", deletedAgain, err)
	}

	// Invalid source key & invalid source rejected.
	if _, _, badErr := st.Load(kernel.Slug("../escape")); badErr == nil {
		t.Fatalf("expected error for traversal source key")
	}
	var storeErr coreroutines.StoreError
	badSaveErr := st.Save(coreroutines.SyncState{SourceKey: kernel.Slug("ok-key"), Source: coreroutines.SourceKind("bogus")})
	if !errors.As(badSaveErr, &storeErr) || storeErr.Kind != coreroutines.StoreErrInvalid {
		t.Fatalf("expected StoreErrInvalid for bogus source, got %v", badSaveErr)
	}

	// Symlink refusal on state file.
	decoy := filepath.Join(t.TempDir(), "decoy.json")
	if wErr := os.WriteFile(decoy, []byte(`{"source_key":"sym-src","source":"t3","routines":{}}`), 0o600); wErr != nil {
		t.Fatalf("write decoy: %v", wErr)
	}
	if symErr := os.Symlink(decoy, filepath.Join(st.Dir(), "sym-src.json")); symErr != nil {
		t.Fatalf("symlink: %v", symErr)
	}
	if _, _, lErr := st.Load(kernel.Slug("sym-src")); lErr == nil {
		t.Fatalf("expected symlink state file Load to fail")
	}
	if sErr := st.Save(coreroutines.SyncState{SourceKey: kernel.Slug("sym-src"), Source: coreroutines.SourceT3}); sErr == nil {
		t.Fatalf("expected symlink state file Save to fail")
	}
	if _, dErr := st.Delete(kernel.Slug("sym-src")); dErr == nil {
		t.Fatalf("expected symlink state file Delete to fail")
	}

	// Symlink refusal on routines state directory itself.
	parent2 := t.TempDir()
	realTarget := filepath.Join(parent2, "real")
	if mkErr := os.MkdirAll(realTarget, 0o700); mkErr != nil {
		t.Fatalf("mkdir real: %v", mkErr)
	}
	if symErr := os.Symlink(realTarget, filepath.Join(parent2, "routines")); symErr != nil {
		t.Fatalf("symlink routines dir: %v", symErr)
	}
	if _, oErr := OpenFileStateStore(parent2); oErr == nil {
		t.Fatalf("expected OpenFileStateStore to refuse symlinked routines directory")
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
				s := coreroutines.SyncState{
					SourceKey:  kernel.Slug("t3-concurrent"),
					Source:     coreroutines.SourceT3,
					LastSyncAt: int64(idx*100 + step),
					Routines:   map[kernel.Slug]coreroutines.RoutineSyncEntry{},
				}
				if sErr := st.Save(s); sErr != nil {
					t.Errorf("Save: %v", sErr)
				}
				if _, _, lErr := st.Load(s.SourceKey); lErr != nil {
					t.Errorf("Load: %v", lErr)
				}
			}
		}(i)
	}
	wg.Wait()
}
