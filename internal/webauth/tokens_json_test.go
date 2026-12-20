package webauth

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestJSONFileAtomic0600SymlinkRefusalAndCorruptionFailClosed(t *testing.T) {
	dir := t.TempDir()
	nested := filepath.Join(dir, "sub", "state.json")
	jf := NewJSONFile(nested).MaxBytes(128).CapWrites().PrivateDir()

	var vals []string
	found, err := jf.LoadStrict(&vals)
	if err != nil || found {
		t.Fatalf("absent LoadStrict = (%v, %v), want (false, nil)", found, err)
	}
	if saveErr := jf.Save([]string{"ok"}); saveErr != nil {
		t.Fatalf("Save: %v", saveErr)
	}
	subInfo, err := os.Stat(filepath.Join(dir, "sub"))
	if err != nil || subInfo.Mode().Perm() != 0o700 {
		t.Fatalf("private dir mode = %04o, want 0700 (err=%v)", subInfo.Mode().Perm(), err)
	}
	fileInfo, err := os.Stat(nested)
	if err != nil || fileInfo.Mode().Perm() != 0o600 {
		t.Fatalf("state.json mode = %04o, want 0600 (err=%v)", fileInfo.Mode().Perm(), err)
	}
	found, err = jf.LoadStrict(&vals)
	if err != nil || !found || len(vals) != 1 || vals[0] != "ok" {
		t.Fatalf("LoadStrict = (%v, %v, %+v)", found, err, vals)
	}

	// Oversized write refused.
	if saveErr := jf.Save([]string{strings.Repeat("x", 200)}); !errors.Is(saveErr, ErrTooLarge) {
		t.Fatalf("oversized Save = %v, want ErrTooLarge", saveErr)
	}
	// Oversized read refused.
	if wErr := os.WriteFile(nested, []byte(strings.Repeat(" ", 200)), 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	if _, loadErr := jf.LoadStrict(&vals); !errors.Is(loadErr, ErrTooLarge) {
		t.Fatalf("oversized LoadStrict = %v, want ErrTooLarge", loadErr)
	}
	// Corrupt JSON fails closed.
	if wErr := os.WriteFile(nested, []byte("{bad-json"), 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	if _, loadErr := jf.LoadStrict(&vals); !errors.Is(loadErr, ErrCorruptJSON) {
		t.Fatalf("corrupt LoadStrict = %v, want ErrCorruptJSON", loadErr)
	}

	// Symlink target refused on read and write.
	outside := filepath.Join(dir, "outside.json")
	if wErr := os.WriteFile(outside, []byte(`["escaped"]`), 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	if rmErr := os.Remove(nested); rmErr != nil {
		t.Fatal(rmErr)
	}
	if symErr := os.Symlink(outside, nested); symErr != nil {
		t.Fatal(symErr)
	}
	if _, loadErr := jf.LoadStrict(&vals); !errors.Is(loadErr, ErrUnsafePath) {
		t.Fatalf("symlink LoadStrict = %v, want ErrUnsafePath", loadErr)
	}
	if saveErr := jf.Save([]string{"nope"}); !errors.Is(saveErr, ErrUnsafePath) {
		t.Fatalf("symlink Save = %v, want ErrUnsafePath", saveErr)
	}

	// JSONStore.Update rolls back memory on save failure.
	store := OpenJSONStoreOptional[[]string](jf, nil, func(s []string) []string {
		return append([]string(nil), s...)
	})
	if upErr := store.Update(func(s *[]string) (bool, error) {
		*s = append(*s, "mutated")
		return true, nil
	}); !errors.Is(upErr, ErrUnsafePath) {
		t.Fatalf("store.Update on symlink = %v, want ErrUnsafePath", upErr)
	}
	if got := store.Get(); len(got) != 0 {
		t.Fatalf("store memory mutated on failed save: %+v", got)
	}
}

func TestCLITokensHashedCrossInstanceRevokeAndConcurrency(t *testing.T) {
	dir := t.TempDir()
	tokens, err := OpenCLITokens(dir)
	if err != nil {
		t.Fatalf("OpenCLITokens: %v", err)
	}
	if _, _, emptyErr := tokens.Create("   "); !errors.Is(emptyErr, ErrEmptyTokenName) {
		t.Fatalf("empty name err = %v, want ErrEmptyTokenName", emptyErr)
	}

	rec, raw, err := tokens.Create("workstation")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	diskBytes, err := os.ReadFile(filepath.Join(dir, "cli-tokens.json")) // #nosec G304 -- temp test path
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(diskBytes), raw.Expose()) {
		t.Fatal("raw CLI token leaked on disk")
	}

	h := http.Header{"Authorization": []string{"Bearer " + raw.Expose()}}
	proof, ok := tokens.Check(h)
	if !ok || !proof.Valid() || proof.ID != rec.ID {
		t.Fatalf("Check = (%+v, %v)", proof, ok)
	}

	// Another process/instance revoking takes effect on the very next request.
	other, err := OpenCLITokens(dir)
	if err != nil {
		t.Fatal(err)
	}
	removed, err := other.Remove(rec.ID)
	if err != nil || !removed {
		t.Fatalf("other.Remove = (%v, %v)", removed, err)
	}
	if _, stillOK := tokens.Authenticate(h); stillOK {
		t.Fatal("revoked CLI token still authenticated")
	}

	// Concurrent creation across multiple instances preserves all tokens under flock.
	var wg sync.WaitGroup
	const workers = 4
	const perWorker = 8
	for w := range workers {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			inst, oErr := OpenCLITokens(dir)
			if oErr != nil {
				t.Errorf("worker %d open: %v", worker, oErr)
				return
			}
			for i := range perWorker {
				if _, _, cErr := inst.Create(fmt.Sprintf("w%d-%d", worker, i)); cErr != nil {
					t.Errorf("worker %d create %d: %v", worker, i, cErr)
					return
				}
			}
		}(w)
	}
	wg.Wait()
	finalInst, err := OpenCLITokens(dir)
	if err != nil {
		t.Fatal(err)
	}
	list, err := finalInst.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != workers*perWorker {
		t.Fatalf("concurrent CLI token count = %d, want %d", len(list), workers*perWorker)
	}
}

func TestSetupLinksPairingCodesAndMachineTokens(t *testing.T) {
	dir := t.TempDir()
	cs, err := NewCodeStore(dir)
	if err != nil {
		t.Fatal(err)
	}

	// Setup link: single-use, hashed on disk, concurrent race allows exactly 1 winner.
	link, err := cs.IssueSetupLink(15 * time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	diskSetup, err := os.ReadFile(filepath.Join(dir, SetupLinksFile)) // #nosec G304 -- temp test path
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(diskSetup), link.Expose()) {
		t.Fatal("raw setup link leaked on disk")
	}
	valid, err := cs.IsSetupLinkValid(link.Expose())
	if err != nil || !valid {
		t.Fatalf("IsSetupLinkValid = (%v, %v)", valid, err)
	}
	var wins int
	var mu sync.Mutex
	var wg sync.WaitGroup
	start := make(chan struct{})
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			ok, rErr := cs.RedeemSetupLink(link.Expose())
			if rErr != nil {
				t.Errorf("RedeemSetupLink: %v", rErr)
				return
			}
			if ok {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}()
	}
	close(start)
	wg.Wait()
	if wins != 1 {
		t.Fatalf("concurrent setup link redeems won = %d, want exactly 1", wins)
	}

	// Pairing codes: Crockford Base32, loose normalization, rate limit, void-after.
	code, err := cs.IssuePairingCode(15 * time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(code.Expose()) != 11 || code.Expose()[4] != '-' {
		t.Fatalf("unexpected pairing code format: %q", code.Expose())
	}
	if norm, ok := NormalizePairingCode("k7qf-9xmr2d"); !ok || norm != "K7QF9XMR2D" {
		t.Fatalf("NormalizePairingCode = (%q, %v)", norm, ok)
	}
	if norm, ok := NormalizePairingCode("O0IL 9XMR2D"); !ok || norm != "00119XMR2D" {
		t.Fatalf("NormalizePairingCode lookalikes = (%q, %v)", norm, ok)
	}
	if _, ok := NormalizePairingCode("UUUUUUUUUU"); ok {
		t.Fatal("U is not in Crockford Base32")
	}

	// Redeem with lowercase and space instead of hyphen.
	loose := strings.ToLower(strings.ReplaceAll(code.Expose(), "-", " "))
	res, err := cs.RedeemPairingCode(loose)
	if err != nil || res != PairingPaired {
		t.Fatalf("RedeemPairingCode = (%v, %v), want PairingPaired", res, err)
	}
	resAgain, err := cs.RedeemPairingCode(code.Expose())
	if err != nil || resAgain != PairingWrong {
		t.Fatalf("second RedeemPairingCode = (%v, %v), want PairingWrong", resAgain, err)
	}

	// Trigger PairingFailuresPerMinute -> PairingTooMany.
	liveCode, err := cs.IssuePairingCode(15 * time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for range PairingFailuresPerMinute {
		if _, rErr := cs.RedeemPairingCode("0000-000000"); rErr != nil {
			t.Fatalf("RedeemPairingCode wrong guess: %v", rErr)
		}
	}
	resLimited, err := cs.RedeemPairingCode(liveCode.Expose())
	if err != nil || resLimited != PairingTooMany {
		t.Fatalf("expected PairingTooMany after %d wrong codes, got (%v, %v)", PairingFailuresPerMinute, resLimited, err)
	}

	// MachineTokenStore: pair, duplicate naming, re-pair replaces + notifies OnUnpaired.
	var unpaired []string
	ms, err := OpenMachineTokenStore(filepath.Join(dir, "machines.json"))
	if err != nil {
		t.Fatal(err)
	}
	ms.WithOnUnpaired(func(id string) { unpaired = append(unpaired, id) })

	p1, err := ms.Pair("ubuntu", "dev", "")
	if err != nil {
		t.Fatal(err)
	}
	p2, err := ms.Pair("ubuntu", "dev", "")
	if err != nil || p2.Machine != "ubuntu-2" {
		t.Fatalf("second ubuntu pair = (%+v, %v), want ubuntu-2", p2, err)
	}
	// Re-pair p1 using its old token -> replaces p1 and fires OnUnpaired(p1.ID).
	p1New, err := ms.Pair("ubuntu", "dev", p1.Token.Expose())
	if err != nil || p1New.Machine != "ubuntu" {
		t.Fatalf("re-pair p1 = (%+v, %v)", p1New, err)
	}
	if len(unpaired) != 1 || unpaired[0] != p1.ID {
		t.Fatalf("unpaired callbacks = %+v, want [%s]", unpaired, p1.ID)
	}
	if _, ok := ms.Authenticate(http.Header{"Authorization": []string{"Bearer " + p1.Token.Expose()}}); ok {
		t.Fatal("replaced machine token must stop authenticating")
	}
	if tok, ok := ms.Authenticate(http.Header{"Authorization": []string{"Bearer " + p1New.Token.Expose()}}); !ok || tok.ID != p1New.ID {
		t.Fatalf("new machine token failed to authenticate: (%+v, %v)", tok, ok)
	}
}

func TestSymlinkedStateDirRefusedWithoutChmod(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "real-dir")
	if err := os.Mkdir(target, 0o755); err != nil { // #nosec G301 -- deliberate 0755 target to verify symlink refusal does not chmod it
		t.Fatal(err)
	}
	if err := os.Chmod(target, 0o755); err != nil { // #nosec G302 -- deliberate 0755 target to verify symlink refusal does not chmod it
		t.Fatal(err)
	}
	linkDir := filepath.Join(base, "link-state")
	if err := os.Symlink(target, linkDir); err != nil {
		t.Fatal(err)
	}

	assertModeUnchanged := func(label string) {
		t.Helper()
		info, err := os.Stat(target)
		if err != nil {
			t.Fatalf("%s: stat target: %v", label, err)
		}
		if got := info.Mode().Perm(); got != 0o755 {
			t.Fatalf("%s: target dir permissions mutated to %04o, want 0755", label, got)
		}
	}

	if _, err := OpenCLITokens(linkDir); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("OpenCLITokens(symlink) = %v, want ErrUnsafePath", err)
	}
	assertModeUnchanged("OpenCLITokens(symlink)")

	if _, err := NewCodeStore(linkDir); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("NewCodeStore(symlink) = %v, want ErrUnsafePath", err)
	}
	assertModeUnchanged("NewCodeStore(symlink)")

	if _, err := OpenPasskeyStore("https://hub.example.ts.net", linkDir); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("OpenPasskeyStore(symlink) = %v, want ErrUnsafePath", err)
	}
	assertModeUnchanged("OpenPasskeyStore(symlink)")

	// Symlinked ancestor and regular-file stateDir are also rejected.
	nestedUnderLink := filepath.Join(linkDir, "nested")
	if _, err := OpenCLITokens(nestedUnderLink); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("OpenCLITokens(symlink ancestor) = %v, want ErrUnsafePath", err)
	}
	assertModeUnchanged("OpenCLITokens(symlink ancestor)")

	filePath := filepath.Join(base, "not-a-dir")
	if err := os.WriteFile(filePath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewCodeStore(filePath); !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("NewCodeStore(file) = %v, want ErrUnsafePath", err)
	}
}

func TestCLITokensAuthenticateBackwardClockAndMutateFailClosed(t *testing.T) {
	dir := t.TempDir()
	now := uint64(1_700_000_000)
	tokens, err := OpenCLITokens(dir)
	if err != nil {
		t.Fatalf("OpenCLITokens: %v", err)
	}
	tokens.nowUnix = func() uint64 { return now }

	_, raw, err := tokens.Create("clock-test")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	h := http.Header{"Authorization": []string{"Bearer " + raw.Expose()}}

	// Initial auth stamps last_used = now.
	tok, ok := tokens.Authenticate(h)
	if !ok || tok.LastUsed == nil || *tok.LastUsed != now {
		t.Fatalf("initial Authenticate = (%+v, %v), want LastUsed=%d", tok, ok, now)
	}

	// Backward wall-clock step must not underflow uint64 or rewrite last_used.
	now -= 300
	tokBack, ok := tokens.Authenticate(h)
	if !ok || tokBack.LastUsed == nil || *tokBack.LastUsed != 1_700_000_000 {
		t.Fatalf("backward-clock Authenticate = (%+v, %v), want unchanged LastUsed=1700000000", tokBack, ok)
	}

	// Advance past throttle window, settle cache, then replace lock with a symlink
	// so mutate() fails with ErrUnsafePath and Authenticate fails closed.
	now = 1_700_000_000 + CLITokenLastUsedEvery + 10
	tokens.mu.Lock()
	tokens.lastSeen = time.Now().Add(-10 * time.Second)
	tokens.mu.Unlock()
	oldMtime := time.Now().Add(-10 * time.Second)
	if chErr := os.Chtimes(filepath.Join(dir, "cli-tokens.json"), oldMtime, oldMtime); chErr != nil {
		t.Fatal(chErr)
	}
	// Refresh cached stat key for the backdated mtime.
	tokens.mu.Lock()
	if key, statOK := readFileStatKey(tokens.file.Path()); statOK {
		tokens.lastKey = key
	}
	tokens.mu.Unlock()

	outsideLock := filepath.Join(dir, "outside.lock")
	if wErr := os.WriteFile(outsideLock, nil, 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	if rmErr := os.Remove(tokens.lockPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
		t.Fatal(rmErr)
	}
	if symErr := os.Symlink(outsideLock, tokens.lockPath); symErr != nil {
		t.Fatal(symErr)
	}
	if _, ok := tokens.Authenticate(h); ok {
		t.Fatal("Authenticate must fail closed when mutate hits ErrUnsafePath")
	}
}
