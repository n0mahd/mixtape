package webauth

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/binary"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHubUpdaterStrictAllowlistAndSSRFRedirectRefusal(t *testing.T) {
	allowed := []string{
		"https://github.com/n0mahd/mixtape/releases/latest",
		"https://github.com/n0mahd/mixtape/releases/download/v1.2.3/SHA256SUMS",
		"https://api.github.com/repos/n0mahd/mixtape/releases/latest",
		"https://objects.githubusercontent.com/github-production-release-asset/12345",
		"https://release-assets.githubusercontent.com/assets/mxtp-linux-x86_64",
	}
	for _, raw := range allowed {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("parse %s: %v", raw, err)
		}
		if err := ValidateGitHubDownloadURL(u); err != nil {
			t.Errorf("ValidateGitHubDownloadURL(%q) = %v, want nil", raw, err)
		}
	}

	disallowed := []string{
		"http://github.com/n0mahd/mixtape/releases/latest",
		"http://objects.githubusercontent.com/foo",
		"https://github.com:8443/n0mahd/mixtape/releases/latest",
		"https://github.com/otheruser/mixtape/releases/latest",
		"https://api.github.com/repos/other/repo/releases",
		"https://evil.example/n0mahd/mixtape/releases/download/v1.0.0/mxtp",
		"https://user:pass@github.com/n0mahd/mixtape/releases/latest",
		"https://github.com/n0mahd/mixtape/releases/download/v1.0.0/../../evil",
		"https://objects.githubusercontent.com/a#frag",
	}
	for _, raw := range disallowed {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatalf("parse %s: %v", raw, err)
		}
		if err := ValidateGitHubDownloadURL(u); !errors.Is(err, ErrUpdateUntrustedHost) {
			t.Errorf("ValidateGitHubDownloadURL(%q) = %v, want ErrUpdateUntrustedHost", raw, err)
		}
	}

	// Mock transport verifying SSRF redirect to evil host is refused before contacting evil host.
	evilContacted := false
	trEvilRedirect := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host == "evil.example" {
			evilContacted = true
			return nil, errors.New("evil host should never be contacted")
		}
		switch r.URL.Path {
		case "/n0mahd/mixtape/releases/latest":
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": []string{"https://github.com/n0mahd/mixtape/releases/tag/v9.9.9"}},
				Body:       io.NopCloser(strings.NewReader("")),
			}, nil
		case "/n0mahd/mixtape/releases/download/v9.9.9/SHA256SUMS":
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": []string{"https://evil.example/SHA256SUMS"}},
				Body:       io.NopCloser(strings.NewReader("")),
			}, nil
		default:
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Body:       io.NopCloser(strings.NewReader("")),
			}, nil
		}
	})

	stateDir := t.TempDir()
	updater := NewHubUpdater(HubUpdaterConfig{
		CurrentVersion: "1.0.0",
		HostTarget:     "linux-x86_64",
		StateDir:       stateDir,
		Source:         GitHubReleaseSource(),
		Transport:      trEvilRedirect,
	})
	_, applyErr := updater.ApplyUpdate(context.Background())
	if !errors.Is(applyErr, ErrUpdateUntrustedHost) {
		t.Fatalf("SSRF redirect ApplyUpdate err = %v, want ErrUpdateUntrustedHost", applyErr)
	}
	if evilContacted {
		t.Fatal("updater contacted evil redirect target!")
	}

	// Downgrade redirect (https -> http on allowlisted host) also rejected.
	trDowngrade := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path == "/n0mahd/mixtape/releases/latest" {
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": []string{"http://github.com/n0mahd/mixtape/releases/tag/v9.9.9"}},
				Body:       io.NopCloser(strings.NewReader("")),
			}, nil
		}
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	updater2 := NewHubUpdater(HubUpdaterConfig{
		CurrentVersion: "1.0.0",
		HostTarget:     "linux-x86_64",
		StateDir:       stateDir,
		Source:         GitHubReleaseSource(),
		Transport:      trDowngrade,
	})
	st := updater2.CheckLatest(context.Background(), false)
	if st.State != HubUpdateError || st.Error == nil {
		t.Fatalf("expected error state on HTTP downgrade redirect, got %+v", st)
	}
}

func sha256HexBytes(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func testAppendSSHStr(dst, data []byte) []byte {
	dst = binary.BigEndian.AppendUint32(dst, uint32(len(data))) // #nosec G115 -- small fixed test buffers
	return append(dst, data...)
}

func testGenerateTestReleaseKey(t *testing.T, id string) (ed25519.PrivateKey, mcrypto.PublicReleaseKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}
	var raw [mcrypto.Ed25519PublicKeyLen]byte
	copy(raw[:], pub)
	return priv, mcrypto.PublicReleaseKey{ID: id, PubKey: raw}
}

func testSignPublicRelease(t *testing.T, priv ed25519.PrivateKey, msg []byte) []byte {
	t.Helper()
	pub, ok := priv.Public().(ed25519.PublicKey)
	if !ok {
		t.Fatal("extract ed25519 pubkey")
	}
	digest := sha512.Sum512(msg)
	var payload []byte
	payload = append(payload, "SSHSIG"...)
	payload = testAppendSSHStr(payload, []byte(mcrypto.PublicReleaseNamespace))
	payload = testAppendSSHStr(payload, nil)
	payload = testAppendSSHStr(payload, []byte("sha512"))
	payload = testAppendSSHStr(payload, digest[:])

	rawSig := ed25519.Sign(priv, payload)

	var pubBlob []byte
	pubBlob = testAppendSSHStr(pubBlob, []byte("ssh-ed25519"))
	pubBlob = testAppendSSHStr(pubBlob, pub)

	var sigBlob []byte
	sigBlob = testAppendSSHStr(sigBlob, []byte("ssh-ed25519"))
	sigBlob = testAppendSSHStr(sigBlob, rawSig)

	var blob []byte
	blob = append(blob, "SSHSIG"...)
	blob = binary.BigEndian.AppendUint32(blob, 1)
	blob = testAppendSSHStr(blob, pubBlob)
	blob = testAppendSSHStr(blob, []byte(mcrypto.PublicReleaseNamespace))
	blob = testAppendSSHStr(blob, nil)
	blob = testAppendSSHStr(blob, []byte("sha512"))
	blob = testAppendSSHStr(blob, sigBlob)

	return pem.EncodeToMemory(&pem.Block{Type: "SSH SIGNATURE", Bytes: blob})
}

func testVerifierForKeys(keys []mcrypto.PublicReleaseKey) func([]byte, []byte, string) (string, error) {
	return func(sumsBytes, sigBytes []byte, expectedTag string) (string, error) {
		return mcrypto.VerifyPublicReleaseWithKeys(sumsBytes, sigBytes, expectedTag, keys, time.Now())
	}
}

func TestHubUpdaterEndToEndVerifyProbeSwapConfirmAndRestartLatch(t *testing.T) {
	hostTarget, ok := ThisTarget()
	if !ok {
		t.Skip("unsupported test host target")
	}

	priv, pubKey := testGenerateTestReleaseKey(t, "primary-test")

	goodScript := []byte("#!/bin/sh\necho 'mxtp 9.9.9'\n")
	goodSHA := sha256HexBytes(goodScript)
	badProbeScript := []byte("#!/bin/sh\necho 'not-mixtape 9.9.9'\n")
	badProbeSHA := sha256HexBytes(badProbeScript)

	manifestForMode := func(m int32) string {
		switch m {
		case 0:
			return fmt.Sprintf("# mixtape-release: v9.9.9\n%s  mxtp-%s\n", goodSHA, hostTarget)
		case 1:
			return fmt.Sprintf("# mixtape-release: v9.9.9\n%s  mxtp-%s\n", strings.Repeat("0", 64), hostTarget)
		default:
			return fmt.Sprintf("# mixtape-release: v9.9.9\n%s  mxtp-%s\n", badProbeSHA, hostTarget)
		}
	}

	var mode atomic.Int32 // 0 = good, 1 = bad checksum, 2 = bad probe
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest":
			http.Redirect(w, r, "/releases/tag/v9.9.9", http.StatusFound)
		case "/releases/download/v9.9.9/SHA256SUMS":
			if _, wErr := io.WriteString(w, manifestForMode(mode.Load())); wErr != nil {
				t.Errorf("write SHA256SUMS: %v", wErr)
			}
		case "/releases/download/v9.9.9/SHA256SUMS.sig":
			sig := testSignPublicRelease(t, priv, []byte(manifestForMode(mode.Load())))
			if _, wErr := w.Write(sig); wErr != nil {
				t.Errorf("write SHA256SUMS.sig: %v", wErr)
			}
		case "/releases/download/v9.9.9/mxtp-" + hostTarget:
			payload := goodScript
			if mode.Load() == 2 {
				payload = badProbeScript
			}
			if _, wErr := w.Write(payload); wErr != nil {
				t.Errorf("write binary: %v", wErr)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	src, err := ParseReleaseOverride(srv.URL, true)
	if err != nil {
		t.Fatalf("ParseReleaseOverride: %v", err)
	}

	stateDir := t.TempDir()
	binDir := t.TempDir()
	exePath := filepath.Join(binDir, "mxtp")
	origExe := []byte("#!/bin/sh\necho 'mxtp 1.0.0'\n")
	if wErr := os.WriteFile(exePath, origExe, 0o755); wErr != nil { // #nosec G306 -- test executable script
		t.Fatal(wErr)
	}
	wantExePath, err := filepath.EvalSymlinks(exePath)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", exePath, err)
	}

	ui := NewUIEvents()
	updater := NewHubUpdater(HubUpdaterConfig{
		CurrentVersion:    "1.0.0",
		HostTarget:        hostTarget,
		StateDir:          stateDir,
		CurrentExe:        exePath,
		Source:            src,
		UIEvents:          ui,
		RestartFlushDelay: 10 * time.Millisecond,
		VerifyRelease:     testVerifierForKeys([]mcrypto.PublicReleaseKey{pubKey}),
	})

	// 1. CheckLatest discovers v9.9.9 and bumps UIEvents.
	st := updater.CheckLatest(context.Background(), false)
	if st.State != HubUpdateAvailable || st.LatestVersion == nil || *st.LatestVersion != "9.9.9" {
		t.Fatalf("CheckLatest status = %+v", st)
	}
	if ui.Current() != 1 {
		t.Fatalf("expected UIEvents bumped to 1, got %d", ui.Current())
	}

	// 2. Bad SHA256SUMS fails closed without modifying exePath or dist/.
	mode.Store(1)
	if _, aErr := updater.ApplyUpdate(context.Background()); !errors.Is(aErr, ErrUpdateChecksum) {
		t.Fatalf("bad checksum err = %v, want ErrUpdateChecksum", aErr)
	}
	gotExe, err := os.ReadFile(exePath) // #nosec G304 -- temp test path
	if err != nil || !bytes.Equal(gotExe, origExe) {
		t.Fatalf("bad checksum modified running binary (err=%v)", err)
	}

	// 3. Bad --version probe (not "mxtp ") fails closed without modifying exePath or dist/.
	mode.Store(2)
	if _, aErr := updater.ApplyUpdate(context.Background()); !errors.Is(aErr, ErrUpdateProbe) {
		t.Fatalf("bad probe err = %v, want ErrUpdateProbe", aErr)
	}
	gotExe, err = os.ReadFile(exePath) // #nosec G304 -- temp test path
	if err != nil || !bytes.Equal(gotExe, origExe) {
		t.Fatalf("bad probe modified running binary (err=%v)", err)
	}
	if _, statErr := os.Stat(filepath.Join(stateDir, "dist", "mxtp-"+hostTarget)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("bad probe should not stage into dist/, statErr=%v", statErr)
	}

	// 4. ConfirmApply enforces CONFIRM_HUB_UPDATE fresh-tap grant.
	mode.Store(0)
	auth := NewAuth()
	tok := auth.SignIn("cred-1", "")
	sessKey, _ := auth.SessionKey(http.Header{"Cookie": []string{CookieName + "=" + tok.Expose()}})
	if _, cErr := updater.ConfirmApply(context.Background(), auth, sessKey, ""); !errors.Is(cErr, ErrUpdateNeedsConfirm) {
		t.Fatalf("ConfirmApply without grant = %v, want ErrUpdateNeedsConfirm", cErr)
	}
	wrongGrant := auth.Grant(sessKey, ConfirmCreateToken)
	if _, cErr := updater.ConfirmApply(context.Background(), auth, sessKey, wrongGrant.Expose()); !errors.Is(cErr, ErrUpdateNeedsConfirm) {
		t.Fatalf("ConfirmApply with wrong action grant = %v, want ErrUpdateNeedsConfirm", cErr)
	}

	// Register restart handler and apply with valid CONFIRM_HUB_UPDATE grant.
	restartedCh := make(chan string, 1)
	updater.SetRestartHandler(func(path string) {
		restartedCh <- path
	})
	goodGrant := auth.Grant(sessKey, ConfirmHubUpdate)
	outcome, err := updater.ConfirmApply(context.Background(), auth, sessKey, goodGrant.Expose())
	if err != nil {
		t.Fatalf("ConfirmApply valid: %v", err)
	}
	if !outcome.Restarting || outcome.TargetVersion != "9.9.9" || outcome.ExecPath != wantExePath {
		t.Fatalf("unexpected outcome: %+v (want ExecPath=%q)", outcome, wantExePath)
	}

	// Verify both dist/mxtp-<target> and exePath were swapped atomically with 0755.
	gotExe, err = os.ReadFile(exePath) // #nosec G304 -- temp test path
	if err != nil || !bytes.Equal(gotExe, goodScript) {
		t.Fatalf("exePath not swapped: err=%v content=%q", err, string(gotExe))
	}
	gotDist, err := os.ReadFile(filepath.Join(stateDir, "dist", "mxtp-"+hostTarget)) // #nosec G304 -- temp test path
	if err != nil || !bytes.Equal(gotDist, goodScript) {
		t.Fatalf("dist binary not staged: err=%v", err)
	}

	// Restart latch keeps applying=true so concurrent ApplyUpdate returns ErrUpdateBusy
	// and CheckLatest preserves HubUpdateRestarting.
	if !updater.IsApplyingOrLatched() {
		t.Fatal("expected restart latch to remain engaged")
	}
	if _, busyErr := updater.ApplyUpdate(context.Background()); !errors.Is(busyErr, ErrUpdateBusy) {
		t.Fatalf("ApplyUpdate while latched = %v, want ErrUpdateBusy", busyErr)
	}
	if afterSt := updater.CheckLatest(context.Background(), false); afterSt.State != HubUpdateRestarting {
		t.Fatalf("CheckLatest clobbered Restarting state: %+v", afterSt)
	}

	// ScheduleRestart invokes callback cleanly.
	updater.ScheduleRestart(outcome.ExecPath)
	select {
	case p := <-restartedCh:
		if p != wantExePath {
			t.Fatalf("restart callback path = %q, want %q", p, wantExePath)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for ScheduleRestart callback")
	}
}

func TestHubUpdaterVersionedSymlinkAndReadOnlyManagedMode(t *testing.T) {
	hostTarget, ok := ThisTarget()
	if !ok {
		t.Skip("unsupported test host target")
	}

	priv, pubKey := testGenerateTestReleaseKey(t, "primary-test")
	newBin := []byte("#!/bin/sh\necho 'mxtp 2.0.0'\n")
	newSHA := sha256HexBytes(newBin)
	sumsContent := fmt.Sprintf("# mixtape-release: v2.0.0\n%s *./mxtp-%s\n", newSHA, hostTarget)
	sumsSig := testSignPublicRelease(t, priv, []byte(sumsContent))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/latest":
			http.Redirect(w, r, "/releases/tag/v2.0.0", http.StatusFound)
		case "/releases/download/v2.0.0/SHA256SUMS":
			if _, wErr := io.WriteString(w, sumsContent); wErr != nil {
				t.Errorf("write SHA256SUMS: %v", wErr)
			}
		case "/releases/download/v2.0.0/SHA256SUMS.sig":
			if _, wErr := w.Write(sumsSig); wErr != nil {
				t.Errorf("write SHA256SUMS.sig: %v", wErr)
			}
		case "/releases/download/v2.0.0/mxtp-" + hostTarget:
			if _, wErr := w.Write(newBin); wErr != nil {
				t.Errorf("write binary: %v", wErr)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	src, err := ParseReleaseOverride(srv.URL, true)
	if err != nil {
		t.Fatal(err)
	}

	// 1. VersionedSymlink layout.
	libDir := t.TempDir()
	oldVerDir := filepath.Join(libDir, "versions", "0000000000000000")
	if mkErr := os.MkdirAll(oldVerDir, 0o755); mkErr != nil { // #nosec G301 -- test versioned dir
		t.Fatal(mkErr)
	}
	oldBin := filepath.Join(oldVerDir, "mxtp")
	if wErr := os.WriteFile(oldBin, []byte("#!/bin/sh\necho 'mxtp 1.0.0'\n"), 0o755); wErr != nil { // #nosec G306 -- test executable script
		t.Fatal(wErr)
	}
	curLink := filepath.Join(libDir, "current")
	if sErr := os.Symlink(filepath.Join("versions", "0000000000000000", "mxtp"), curLink); sErr != nil {
		t.Fatal(sErr)
	}
	wantLibDir, err := filepath.EvalSymlinks(libDir)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", libDir, err)
	}
	wantCurLink := filepath.Join(wantLibDir, "current")

	state1 := t.TempDir()
	upSym := NewHubUpdater(HubUpdaterConfig{
		CurrentVersion: "1.0.0",
		HostTarget:     hostTarget,
		StateDir:       state1,
		CurrentExe:     curLink,
		Source:         src,
		VerifyRelease:  testVerifierForKeys([]mcrypto.PublicReleaseKey{pubKey}),
	})
	upSym.SetRestartHandler(func(string) {})
	outSym, err := upSym.ApplyUpdate(context.Background())
	if err != nil {
		t.Fatalf("VersionedSymlink ApplyUpdate: %v", err)
	}
	if !outSym.Restarting || outSym.ExecPath != wantCurLink {
		t.Fatalf("unexpected symlink outcome: %+v (want ExecPath=%q)", outSym, wantCurLink)
	}
	newTarget, err := os.Readlink(curLink)
	if err != nil || newTarget != filepath.Join("versions", newSHA[:16], "mxtp") {
		t.Fatalf("current symlink = (%q, %v)", newTarget, err)
	}
	prevTarget, err := os.Readlink(filepath.Join(libDir, "previous"))
	if err != nil || prevTarget != filepath.Join("versions", "0000000000000000", "mxtp") {
		t.Fatalf("previous symlink = (%q, %v)", prevTarget, err)
	}

	// 2. ManagedReadOnly layout (no exe path) still stages dist/ cleanly without restarting.
	state2 := t.TempDir()
	upRO := NewHubUpdater(HubUpdaterConfig{
		CurrentVersion: "1.0.0",
		HostTarget:     hostTarget,
		StateDir:       state2,
		CurrentExe:     "",
		Source:         src,
		VerifyRelease:  testVerifierForKeys([]mcrypto.PublicReleaseKey{pubKey}),
	})
	outRO, err := upRO.ApplyUpdate(context.Background())
	if err != nil {
		t.Fatalf("ManagedReadOnly ApplyUpdate: %v", err)
	}
	if outRO.Restarting || outRO.HubManagedReason == "" || len(outRO.StagedTargets) != 1 {
		t.Fatalf("unexpected ManagedReadOnly outcome: %+v", outRO)
	}
	if _, statErr := os.Stat(filepath.Join(state2, "dist", "mxtp-"+hostTarget)); statErr != nil {
		t.Fatalf("dist binary not staged in ManagedReadOnly mode: %v", statErr)
	}
}

func TestProbeStagedBinaryRejectsUnsafePaths(t *testing.T) {
	dir := t.TempDir()

	// Relative path rejected.
	if _, err := ProbeStagedBinary(context.Background(), "relative/mxtp"); !errors.Is(err, ErrUpdateProbe) || !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("relative path err = %v, want ErrUpdateProbe + ErrUnsafePath", err)
	}

	// Directory rejected.
	if _, err := ProbeStagedBinary(context.Background(), dir); !errors.Is(err, ErrUpdateProbe) || !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("directory path err = %v, want ErrUpdateProbe + ErrUnsafePath", err)
	}

	// Symlink rejected.
	realBin := filepath.Join(dir, "real-mxtp")
	if err := os.WriteFile(realBin, []byte("#!/bin/sh\necho mxtp 1.0.0\n"), 0o700); err != nil { // #nosec G306 -- test executable
		t.Fatal(err)
	}
	linkBin := filepath.Join(dir, "link-mxtp")
	if err := os.Symlink(realBin, linkBin); err != nil {
		t.Fatal(err)
	}
	if _, err := ProbeStagedBinary(context.Background(), linkBin); !errors.Is(err, ErrUpdateProbe) || !errors.Is(err, ErrUnsafePath) {
		t.Fatalf("symlink path err = %v, want ErrUpdateProbe + ErrUnsafePath", err)
	}
}

func TestHubUpdaterPublicReleaseSignatureVerification(t *testing.T) {
	hostTarget, ok := ThisTarget()
	if !ok {
		t.Skip("unsupported test host target")
	}

	primaryPriv, primaryKey := testGenerateTestReleaseKey(t, "primary-2026")
	backupPriv, backupKey := testGenerateTestReleaseKey(t, "backup-2026")
	untrustedPriv, _ := testGenerateTestReleaseKey(t, "attacker")
	trustedKeys := []mcrypto.PublicReleaseKey{primaryKey, backupKey}

	newBin := []byte("#!/bin/sh\necho 'mxtp 3.0.0'\n")
	newSHA := sha256HexBytes(newBin)
	validSums := fmt.Sprintf("# mixtape-release: v3.0.0\n%s  mxtp-%s\n", newSHA, hostTarget)
	wrongTagSums := fmt.Sprintf("# mixtape-release: v0.1.0\n%s  mxtp-%s\n", newSHA, hostTarget)
	malformedSums := fmt.Sprintf("# mixtape-release: v3.0.0\n%s  mxtp-%s\nnot-valid-line\n", newSHA, hostTarget)
	duplicateSums := fmt.Sprintf("# mixtape-release: v3.0.0\n%s  mxtp-%s\n%s  mxtp-%s\n", newSHA, hostTarget, newSHA, hostTarget)

	cases := []struct {
		name           string
		sums           string
		sig            []byte
		missingSig     bool
		useDefaultKeys bool
		wantErr        error
		wantSubstr     string
	}{
		{
			name: "valid_primary_key",
			sums: validSums,
			sig:  testSignPublicRelease(t, primaryPriv, []byte(validSums)),
		},
		{
			name: "valid_backup_key",
			sums: validSums,
			sig:  testSignPublicRelease(t, backupPriv, []byte(validSums)),
		},
		{
			name:       "missing_sig_fails_closed",
			sums:       validSums,
			missingSig: true,
			wantErr:    ErrUpdateSignature,
			wantSubstr: "SHA256SUMS.sig",
		},
		{
			name:       "tampered_sums_fails_closed",
			sums:       validSums + "# tampered\n",
			sig:        testSignPublicRelease(t, primaryPriv, []byte(validSums)),
			wantErr:    mcrypto.ErrReleaseSigInvalid,
			wantSubstr: "invalid or SHA256SUMS was modified",
		},
		{
			name:       "wrong_release_tag_fails_closed",
			sums:       wrongTagSums,
			sig:        testSignPublicRelease(t, primaryPriv, []byte(wrongTagSums)),
			wantErr:    mcrypto.ErrReleaseSigTagMismatch,
			wantSubstr: "does not match expected release v3.0.0",
		},
		{
			name:       "untrusted_key_fails_closed",
			sums:       validSums,
			sig:        testSignPublicRelease(t, untrustedPriv, []byte(validSums)),
			wantErr:    mcrypto.ErrReleaseSigUntrustedKey,
			wantSubstr: "not signed by a trusted Mixtape release key",
		},
		{
			name:           "default_embedded_keys_reject_untrusted",
			sums:           validSums,
			sig:            testSignPublicRelease(t, untrustedPriv, []byte(validSums)),
			useDefaultKeys: true,
			wantErr:        mcrypto.ErrReleaseSigUntrustedKey,
			wantSubstr:     "not signed by a trusted Mixtape release key",
		},
		{
			name:       "malformed_line_fails_closed",
			sums:       malformedSums,
			sig:        testSignPublicRelease(t, primaryPriv, []byte(malformedSums)),
			wantErr:    ErrUpdateChecksum,
			wantSubstr: "malformed line",
		},
		{
			name:       "duplicate_line_fails_closed",
			sums:       duplicateSums,
			sig:        testSignPublicRelease(t, primaryPriv, []byte(duplicateSums)),
			wantErr:    ErrUpdateChecksum,
			wantSubstr: "duplicate SHA256SUMS entry",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			binDownloaded := atomic.Bool{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/releases/latest":
					http.Redirect(w, r, "/releases/tag/v3.0.0", http.StatusFound)
				case "/releases/download/v3.0.0/SHA256SUMS":
					if _, wErr := io.WriteString(w, tc.sums); wErr != nil {
						t.Errorf("write SHA256SUMS: %v", wErr)
					}
				case "/releases/download/v3.0.0/SHA256SUMS.sig":
					if tc.missingSig {
						http.NotFound(w, r)
						return
					}
					if _, wErr := w.Write(tc.sig); wErr != nil {
						t.Errorf("write SHA256SUMS.sig: %v", wErr)
					}
				case "/releases/download/v3.0.0/mxtp-" + hostTarget:
					binDownloaded.Store(true)
					if _, wErr := w.Write(newBin); wErr != nil {
						t.Errorf("write binary: %v", wErr)
					}
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			src, err := ParseReleaseOverride(srv.URL, true)
			if err != nil {
				t.Fatalf("ParseReleaseOverride: %v", err)
			}
			stateDir := t.TempDir()
			binDir := t.TempDir()
			exePath := filepath.Join(binDir, "mxtp")
			origExe := []byte("#!/bin/sh\necho 'mxtp 1.0.0'\n")
			if wErr := os.WriteFile(exePath, origExe, 0o755); wErr != nil { // #nosec G306
				t.Fatal(wErr)
			}

			cfg := HubUpdaterConfig{
				CurrentVersion: "1.0.0",
				HostTarget:     hostTarget,
				StateDir:       stateDir,
				CurrentExe:     exePath,
				Source:         src,
			}
			if !tc.useDefaultKeys {
				cfg.VerifyRelease = testVerifierForKeys(trustedKeys)
			}
			up := NewHubUpdater(cfg)

			_, applyErr := up.ApplyUpdate(context.Background())
			if tc.wantErr == nil {
				if applyErr != nil {
					t.Fatalf("ApplyUpdate unexpected error: %v", applyErr)
				}
				got, rErr := os.ReadFile(exePath) // #nosec G304
				if rErr != nil || !bytes.Equal(got, newBin) {
					t.Fatalf("expected updated binary, got %q (err=%v)", got, rErr)
				}
				return
			}

			if !errors.Is(applyErr, tc.wantErr) {
				t.Fatalf("ApplyUpdate err = %v, want errors.Is(%v)", applyErr, tc.wantErr)
			}
			if tc.wantSubstr != "" && !strings.Contains(applyErr.Error(), tc.wantSubstr) {
				t.Fatalf("ApplyUpdate err %q missing expected phrase %q", applyErr.Error(), tc.wantSubstr)
			}
			if binDownloaded.Load() {
				t.Fatal("binary should NEVER be downloaded when signature or manifest validation fails")
			}
			got, rErr := os.ReadFile(exePath) // #nosec G304
			if rErr != nil || !bytes.Equal(got, origExe) {
				t.Fatalf("existing binary modified despite failed verification (err=%v)", rErr)
			}
		})
	}
}
