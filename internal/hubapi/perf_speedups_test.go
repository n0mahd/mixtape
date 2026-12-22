package hubapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/store"
)

func TestClientBuildsCacheHitAndInvalidation(t *testing.T) {
	distDir := t.TempDir()
	binPath := filepath.Join(distDir, "mxtp-linux-x86_64")
	v1 := []byte("mixtape-binary-payload-v1")
	if err := os.WriteFile(binPath, v1, 0o600); err != nil {
		t.Fatalf("write v1: %v", err)
	}
	sum1 := sha256.Sum256(v1)
	want1 := hex.EncodeToString(sum1[:])

	builds := ClientBuilds(distDir)
	if got := builds["linux-x86_64"].SHA256; got != want1 {
		t.Fatalf("first ClientBuilds SHA256 = %q, want %q", got, want1)
	}

	// cachedSHA256 (used by /install) caches by (mtime, size), while ClientBuilds
	// always hashes afresh for signed release manifests.
	if got, ok := cachedSHA256(binPath); !ok || got != want1 {
		t.Fatalf("first cachedSHA256 = (%q, %v), want (%q, true)", got, ok, want1)
	}
	installDigestMu.Lock()
	cached, ok := installDigestCache[binPath]
	if !ok || cached.sha256 != want1 {
		installDigestMu.Unlock()
		t.Fatalf("expected cache entry for %s with %q, got ok=%v entry=%+v", binPath, want1, ok, cached)
	}
	// Sentinel value in cache proves cachedSHA256 hits cache, while ClientBuilds ignores it.
	cached.sha256 = "sentinel-hit"
	installDigestCache[binPath] = cached
	installDigestMu.Unlock()

	if got, ok := cachedSHA256(binPath); !ok || got != "sentinel-hit" {
		t.Fatalf("expected cachedSHA256 hit, got (%q, %v)", got, ok)
	}
	if got := ClientBuilds(distDir)["linux-x86_64"].SHA256; got != want1 {
		t.Fatalf("ClientBuilds must hash afresh (ignoring installDigestCache), got %q want %q", got, want1)
	}

	// Size change invalidates immediately.
	v2 := []byte("mixtape-binary-payload-v2-longer")
	if err := os.WriteFile(binPath, v2, 0o600); err != nil {
		t.Fatalf("write v2: %v", err)
	}
	sum2 := sha256.Sum256(v2)
	want2 := hex.EncodeToString(sum2[:])
	if got := ClientBuilds(distDir)["linux-x86_64"].SHA256; got != want2 {
		t.Fatalf("after size change SHA256 = %q, want %q", got, want2)
	}

	// Same size + mtime change invalidates immediately.
	v3 := []byte("mixtape-binary-payload-v3-longer")
	if len(v3) != len(v2) {
		t.Fatalf("test setup error: expected same length")
	}
	if err := os.WriteFile(binPath, v3, 0o600); err != nil {
		t.Fatalf("write v3: %v", err)
	}
	future := time.Now().Add(5 * time.Second)
	if err := os.Chtimes(binPath, future, future); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	sum3 := sha256.Sum256(v3)
	want3 := hex.EncodeToString(sum3[:])
	if got := ClientBuilds(distDir)["linux-x86_64"].SHA256; got != want3 {
		t.Fatalf("after mtime change SHA256 = %q, want %q", got, want3)
	}

	// Removal drops target.
	if err := os.Remove(binPath); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, exists := ClientBuilds(distDir)["linux-x86_64"]; exists {
		t.Fatalf("expected removed binary to disappear from ClientBuilds")
	}
}

func TestReleaseStoreCacheAndSaveInvalidation(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	rs := th.state.Writer.Releases

	if nums := rs.Numbers(); len(nums) != 0 {
		t.Fatalf("expected 0 initial releases, got %v", nums)
	}
	if latest := rs.Latest(); latest != nil {
		t.Fatalf("expected nil initial Latest(), got %+v", latest)
	}

	saveRelease := func(num uint64) *mcrypto.VerifiedRelease {
		t.Helper()
		manifest, _, err := BuildManifest(th.state.Sources, th.state.Writer.Repo, num, testOrigin, th.state.Writer.Signer.OwnerKeys(), nowUnix())
		if err != nil {
			t.Fatalf("BuildManifest(%d): %v", num, err)
		}
		raw, err := json.Marshal(manifest)
		if err != nil {
			t.Fatalf("json.Marshal(%d): %v", num, err)
		}
		digest := sha256.Sum256(raw)
		assertCred, err := th.passkey.AssertChallenge(digest[:])
		if err != nil {
			t.Fatalf("AssertChallenge(%d): %v", num, err)
		}
		signed := mcrypto.SignedRelease{
			Number:   num,
			Manifest: mcrypto.EncodeBase64URL(raw),
			Signature: &mcrypto.Assertion{
				CredentialID:      assertCred.ID,
				AuthenticatorData: assertCred.Response.AuthenticatorData,
				ClientDataJSON:    assertCred.Response.ClientDataJSON,
				Signature:         assertCred.Response.Signature,
			},
		}
		verified, err := mcrypto.VerifyRelease(signed, th.state.Writer.Signer.OwnerKeys(), testOrigin, th.state.Writer.RPID())
		if err != nil {
			t.Fatalf("VerifyRelease(%d): %v", num, err)
		}
		if err := rs.Save(verified); err != nil {
			t.Fatalf("Save(%d): %v", num, err)
		}
		return verified
	}

	saveRelease(1)
	r1a := rs.Latest()
	if r1a == nil || r1a.Number != 1 {
		t.Fatalf("Latest() after save 1 = %+v, want 1", r1a)
	}
	r1b := rs.Latest()
	if r1b != r1a {
		t.Fatalf("expected second Latest() call to return cached pointer")
	}
	if owner := rs.LatestOwner(); owner == nil || owner.Number != 1 {
		t.Fatalf("LatestOwner() = %+v, want 1", owner)
	}
	g1a, ok := rs.Get(1)
	if !ok || g1a == nil || g1a.Number != 1 {
		t.Fatalf("Get(1) = %v, %+v", ok, g1a)
	}
	g1b, ok := rs.Get(1)
	if !ok || g1b != g1a {
		t.Fatalf("expected second Get(1) to hit cache")
	}

	// Mutating returned slice from Numbers() must not corrupt cache.
	nums := rs.Numbers()
	if len(nums) != 1 || nums[0] != 1 {
		t.Fatalf("Numbers() = %v, want [1]", nums)
	}
	nums[0] = 999
	if nums2 := rs.Numbers(); len(nums2) != 1 || nums2[0] != 1 {
		t.Fatalf("Numbers() after caller mutation = %v, want [1]", nums2)
	}

	// Saving release 2 invalidates cache atomically.
	saveRelease(2)
	r2 := rs.Latest()
	if r2 == nil || r2.Number != 2 {
		t.Fatalf("Latest() after save 2 = %+v, want 2", r2)
	}
	if owner2 := rs.LatestOwner(); owner2 == nil || owner2.Number != 2 {
		t.Fatalf("LatestOwner() after save 2 = %+v, want 2", owner2)
	}
	if nums := rs.Numbers(); len(nums) != 2 || nums[0] != 1 || nums[1] != 2 {
		t.Fatalf("Numbers() after save 2 = %v, want [1 2]", nums)
	}
}

func TestSlicesWatchAdaptiveIdleBackoff(t *testing.T) {
	dir := t.TempDir()
	knowledge := filepath.Join(dir, "knowledge")
	if err := os.MkdirAll(knowledge, 0o750); err != nil {
		t.Fatalf("mkdir knowledge: %v", err)
	}
	if err := os.WriteFile(filepath.Join(knowledge, "note.md"), []byte("v1"), 0o600); err != nil {
		t.Fatalf("write note.md: %v", err)
	}

	sl := NewSlices()
	var subs atomic.Int32
	sl.SetSubscriberCount(func() int { return int(subs.Load()) })
	sl.SetWatchIntervals(15*time.Millisecond, 250*time.Millisecond)

	if got := sl.nextWatchInterval(); got != 250*time.Millisecond {
		t.Fatalf("nextWatchInterval with 0 subscribers = %v, want 250ms", got)
	}
	subs.Store(1)
	if got := sl.nextWatchInterval(); got != 15*time.Millisecond {
		t.Fatalf("nextWatchInterval with 1 subscriber = %v, want 15ms", got)
	}

	sources := store.Sources{Home: dir, Knowledge: knowledge}
	sl.Watch(sources, nil)
	defer sl.StopWatch()

	// Wait briefly for initial fingerprint capture, then edit file.
	time.Sleep(40 * time.Millisecond)
	genBefore := sl.Generation.Load()
	if err := os.WriteFile(filepath.Join(knowledge, "note.md"), []byte("v2-updated"), 0o600); err != nil {
		t.Fatalf("update note.md: %v", err)
	}

	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if sl.Generation.Load() > genBefore {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if sl.Generation.Load() <= genBefore {
		t.Fatalf("expected active Watch to invalidate generation on outside edit (stayed at %d)", genBefore)
	}

	// Verify WakeWatch wakes an idle watcher promptly on 0 -> 1 subscriber transition.
	slIdle := NewSlices()
	var idleSubs atomic.Int32
	slIdle.SetSubscriberCount(func() int { return int(idleSubs.Load()) })
	slIdle.SetWatchIntervals(15*time.Millisecond, 5*time.Second)
	slIdle.Watch(sources, nil)
	defer slIdle.StopWatch()

	time.Sleep(30 * time.Millisecond)
	genIdle := slIdle.Generation.Load()
	if err := os.WriteFile(filepath.Join(knowledge, "note.md"), []byte("v3-wake-test"), 0o600); err != nil {
		t.Fatalf("update note.md for wake test: %v", err)
	}
	idleSubs.Store(1)
	slIdle.WakeWatch()

	wakeDeadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(wakeDeadline) {
		if slIdle.Generation.Load() > genIdle {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("expected WakeWatch to wake idle watcher promptly (stayed at %d)", genIdle)
}

func TestDistBuildSymlinksRefused(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	distDir := filepath.Join(th.state.Writer.StateDir, "dist")
	if err := os.MkdirAll(distDir, 0o700); err != nil {
		t.Fatalf("mkdir dist: %v", err)
	}

	outsideSecret := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outsideSecret, []byte("TOP-SECRET-OUTSIDE-FILE"), 0o600); err != nil {
		t.Fatalf("write outside secret: %v", err)
	}

	binPath := filepath.Join(distDir, "mxtp-linux-x86_64")
	if err := os.Symlink(outsideSecret, binPath); err != nil {
		t.Fatalf("symlink build: %v", err)
	}

	if p, ok := DistBuildPath(distDir, "linux-x86_64"); ok {
		t.Fatalf("DistBuildPath followed symlink: got %q", p)
	}
	if sum, ok := cachedSHA256(binPath); ok {
		t.Fatalf("cachedSHA256 followed symlink: got %q", sum)
	}
	if sum, err := sha256FileHex(binPath); err == nil {
		t.Fatalf("sha256FileHex followed symlink: got %q", sum)
	}
	if builds := ClientBuilds(distDir); len(builds) != 0 {
		t.Fatalf("ClientBuilds included symlinked build: %+v", builds)
	}

	req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/install/mxtp-linux-x86_64", http.NoBody)
	req.SetPathValue("name", "mxtp-linux-x86_64")
	rec := httptest.NewRecorder()
	th.state.HandleInstallBinary(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("HandleInstallBinary status = %d, want 404", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "TOP-SECRET") {
		t.Fatalf("HandleInstallBinary leaked symlink target content")
	}

	// Regular file gets cached, then replaced with a symlink -> must immediately refuse.
	if err := os.Remove(binPath); err != nil {
		t.Fatalf("remove symlink: %v", err)
	}
	if err := os.WriteFile(binPath, []byte("legit-binary"), 0o600); err != nil {
		t.Fatalf("write legit binary: %v", err)
	}
	if _, ok := ClientBuilds(distDir)["linux-x86_64"]; !ok {
		t.Fatal("expected regular binary to appear in ClientBuilds")
	}
	if err := os.Remove(binPath); err != nil {
		t.Fatalf("remove legit binary: %v", err)
	}
	if err := os.Symlink(outsideSecret, binPath); err != nil {
		t.Fatalf("re-symlink build: %v", err)
	}
	if _, ok := ClientBuilds(distDir)["linux-x86_64"]; ok {
		t.Fatal("expected replaced symlink to be refused even after prior cache hit")
	}
	rec2 := httptest.NewRecorder()
	th.state.HandleInstallBinary(rec2, req)
	if rec2.Code != http.StatusNotFound {
		t.Fatalf("HandleInstallBinary after symlink swap status = %d, want 404", rec2.Code)
	}
}

func TestReleaseStoreConcurrentSaveAndReadsNoABAStaleness(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	rs := th.state.Writer.Releases

	const total = 8
	verified := make([]*mcrypto.VerifiedRelease, 0, total)
	for num := uint64(1); num <= total; num++ {
		manifest, _, err := BuildManifest(th.state.Sources, th.state.Writer.Repo, num, testOrigin, th.state.Writer.Signer.OwnerKeys(), nowUnix())
		if err != nil {
			t.Fatalf("BuildManifest(%d): %v", num, err)
		}
		raw, err := json.Marshal(manifest)
		if err != nil {
			t.Fatalf("json.Marshal(%d): %v", num, err)
		}
		digest := sha256.Sum256(raw)
		assertCred, err := th.passkey.AssertChallenge(digest[:])
		if err != nil {
			t.Fatalf("AssertChallenge(%d): %v", num, err)
		}
		signed := mcrypto.SignedRelease{
			Number:   num,
			Manifest: mcrypto.EncodeBase64URL(raw),
			Signature: &mcrypto.Assertion{
				CredentialID:      assertCred.ID,
				AuthenticatorData: assertCred.Response.AuthenticatorData,
				ClientDataJSON:    assertCred.Response.ClientDataJSON,
				Signature:         assertCred.Response.Signature,
			},
		}
		v, err := mcrypto.VerifyRelease(signed, th.state.Writer.Signer.OwnerKeys(), testOrigin, th.state.Writer.RPID())
		if err != nil {
			t.Fatalf("VerifyRelease(%d): %v", num, err)
		}
		verified = append(verified, v)
	}

	stop := make(chan struct{})
	var readers sync.WaitGroup
	for range 6 {
		readers.Add(1)
		go func() {
			defer readers.Done()
			for {
				select {
				case <-stop:
					return
				default:
					if rel := rs.Latest(); rel != nil {
						_, _ = rs.Get(rel.Number)
					}
					_ = rs.LatestOwner()
					_ = rs.Numbers()
				}
			}
		}()
	}

	for _, v := range verified {
		if err := rs.Save(v); err != nil {
			close(stop)
			readers.Wait()
			t.Fatalf("Save(%d): %v", v.Signed().Number, err)
		}
	}
	close(stop)
	readers.Wait()

	if latest := rs.Latest(); latest == nil || latest.Number != total {
		t.Fatalf("final Latest() = %+v, want %d", latest, total)
	}
	if owner := rs.LatestOwner(); owner == nil || owner.Number != total {
		t.Fatalf("final LatestOwner() = %+v, want %d", owner, total)
	}
	if nums := rs.Numbers(); len(nums) != total || nums[len(nums)-1] != total {
		t.Fatalf("final Numbers() = %v, want 1..%d", nums, total)
	}
	if got, ok := rs.Get(total); !ok || got == nil || got.Number != total {
		t.Fatalf("final Get(%d) = (%v, %+v)", total, ok, got)
	}

	// Verify invalidateCache + rescan strictly advances cacheGen even when dir mtime/size are unchanged.
	rs.mu.Lock()
	genBefore := rs.cacheGen
	rs.mu.Unlock()
	rs.invalidateCache()
	rs.mu.Lock()
	genAfterInv := rs.cacheGen
	_ = rs.syncCacheLocked()
	genAfterSync := rs.cacheGen
	rs.mu.Unlock()
	if genAfterInv <= genBefore || genAfterSync <= genAfterInv {
		t.Fatalf("expected cacheGen to advance on invalidate and rescan: before=%d inv=%d sync=%d", genBefore, genAfterInv, genAfterSync)
	}
}
