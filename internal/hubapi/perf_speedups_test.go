package hubapi

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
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

	// Verify entry is populated in installDigestCache and serves a cache hit.
	installDigestMu.Lock()
	cached, ok := installDigestCache[binPath]
	if !ok || cached.sha256 != want1 {
		installDigestMu.Unlock()
		t.Fatalf("expected cache entry for %s with %q, got ok=%v entry=%+v", binPath, want1, ok, cached)
	}
	// Sentinel value in cache proves second call hits cache without re-hashing.
	cached.sha256 = "sentinel-hit"
	installDigestCache[binPath] = cached
	installDigestMu.Unlock()

	if got := ClientBuilds(distDir)["linux-x86_64"].SHA256; got != "sentinel-hit" {
		t.Fatalf("expected cached SHA256 hit, got %q", got)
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
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("expected active Watch to invalidate generation on outside edit (stayed at %d)", genBefore)
}
