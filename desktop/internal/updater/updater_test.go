//go:build unix

package updater

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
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
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
)

type tarSpec struct {
	name     string
	body     []byte
	typeflag byte
	linkname string
	mode     int64
	pax      map[string]string
}

func buildTarGz(t *testing.T, specs []tarSpec) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, s := range specs {
		tf := s.typeflag
		if tf == 0 {
			tf = tar.TypeReg
		}
		mode := s.mode
		if mode == 0 {
			if tf == tar.TypeDir {
				mode = 0o755
			} else {
				mode = 0o755
			}
		}
		hdr := &tar.Header{
			Name:       s.name,
			Typeflag:   tf,
			Linkname:   s.linkname,
			Mode:       mode,
			Size:       int64(len(s.body)),
			PAXRecords: s.pax,
		}
		if tf == tar.TypeDir || tf == tar.TypeSymlink || tf == tar.TypeLink {
			hdr.Size = 0
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatalf("write tar header %q: %v", s.name, err)
		}
		if tf == tar.TypeReg && len(s.body) > 0 {
			if _, err := tw.Write(s.body); err != nil {
				t.Fatalf("write tar body %q: %v", s.name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func makeRawTarBlock(name string, typeflag byte, size int64) [512]byte {
	var b [512]byte
	copy(b[0:100], name)
	copy(b[100:108], "0000755\x00")
	copy(b[108:116], "0000000\x00")
	copy(b[116:124], "0000000\x00")
	copy(b[124:136], fmt.Sprintf("%011o\x00", size))
	copy(b[136:148], "00000000000\x00")
	for i := 148; i < 156; i++ {
		b[i] = ' '
	}
	b[156] = typeflag
	copy(b[257:263], "ustar\x00")
	copy(b[263:265], "00")
	var sum int
	for _, c := range b {
		sum += int(c)
	}
	copy(b[148:156], fmt.Sprintf("%06o\x00 ", sum))
	return b
}

func buildRawPAXLinkpathTarGz(t *testing.T) []byte {
	t.Helper()
	var raw bytes.Buffer
	paxRec := "23 linkpath=/etc/shadow\n"
	paxHdr := makeRawTarBlock("PaxHeader/mixtape-desktop", 'x', int64(len(paxRec)))
	raw.Write(paxHdr[:])
	raw.WriteString(paxRec)
	if pad := 512 - (len(paxRec) % 512); pad < 512 {
		raw.Write(make([]byte, pad))
	}
	body := []byte("elf")
	fileHdr := makeRawTarBlock("mixtape-desktop", '0', int64(len(body)))
	raw.Write(fileHdr[:])
	raw.Write(body)
	raw.Write(make([]byte, 512-len(body)))
	raw.Write(make([]byte, 1024))

	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	if _, err := gz.Write(raw.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return gzBuf.Bytes()
}

func sha256HexBytes(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func testAppendSSHStr(dst, data []byte) []byte {
	dst = binary.BigEndian.AppendUint32(dst, uint32(len(data))) // #nosec G115 -- small fixed test buffers
	return append(dst, data...)
}

func testGenerateReleaseKey(t *testing.T, id string) (ed25519.PrivateKey, mcrypto.PublicReleaseKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}
	var raw [mcrypto.Ed25519PublicKeyLen]byte
	copy(raw[:], pub)
	return priv, mcrypto.PublicReleaseKey{ID: id, PubKey: raw}
}

func testSignReleaseSums(t *testing.T, priv ed25519.PrivateKey, msg []byte) []byte {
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

func testVerifierForKeys(keys []mcrypto.PublicReleaseKey) VerifyReleaseFunc {
	return func(sumsBytes, sigBytes []byte, expectedTag string) (string, error) {
		return mcrypto.VerifyPublicReleaseWithKeys(sumsBytes, sigBytes, expectedTag, keys, time.Now())
	}
}

func TestSemVerParsingAndComparison(t *testing.T) {
	if !IsNewer("0.1.0", "v0.1.1") {
		t.Fatal("0.1.1 should be newer than 0.1.0")
	}
	if IsNewer("0.1.5", "v0.1.5") || IsNewer("0.1.5", "0.1.4") {
		t.Fatal("equal or older versions must never be offered")
	}
	if !IsNewer("0.1.0-rc.1", "0.1.0") || !IsNewer("0.1.0-rc.1", "0.1.0-rc.2") {
		t.Fatal("prerelease ordering failed")
	}
	for _, bad := range []string{"", "1.2", "1.2.3.4", "v1.2.x", "1.2.3 ", "1.2.3\n"} {
		if _, ok := ParseSemVer(bad); ok {
			t.Fatalf("accepted invalid semver %q", bad)
		}
	}
}

func TestStrictHTTPSAllowlistAndRedirectRefusal(t *testing.T) {
	// Plain HTTP server (must be refused as initial URL and as redirect hop).
	plainSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer plainSrv.Close()

	// Second TLS server on a different port to test cross-port redirect refusal.
	otherPortSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer otherPortSrv.Close()

	// Disallowed HTTPS host simulated via second TLS server (different host check).
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/downgrade/releases/latest":
			http.Redirect(w, r, plainSrv.URL+"/releases/tag/v9.9.9", http.StatusFound)
		case "/evil-host/releases/latest":
			http.Redirect(w, r, "https://evil.example/releases/tag/v9.9.9", http.StatusFound)
		case "/cross-port/releases/latest":
			http.Redirect(w, r, otherPortSrv.URL+"/cross-port/releases/tag/v9.9.9", http.StatusFound)
		case "/cross-port-dl":
			http.Redirect(w, r, otherPortSrv.URL+"/dl/SHA256SUMS", http.StatusFound)
		case "/loop/releases/latest":
			http.Redirect(w, r, "/loop/releases/latest", http.StatusFound)
		case "/good/releases/latest":
			http.Redirect(w, r, "/good/releases/tag/v2.4.0", http.StatusFound)
		case "/good/releases/tag/v2.4.0":
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer tlsSrv.Close()

	ctx := context.Background()
	tr := tlsSrv.Client().Transport

	// 1. Plain http:// override refused immediately.
	if _, err := ResolveRelease(ctx, tr, plainSrv.URL+"/releases/latest"); err == nil {
		t.Fatal("expected plain http:// release override to be refused")
	}

	// 2. HTTPS -> HTTP redirect downgrade refused.
	if _, err := ResolveRelease(ctx, tr, tlsSrv.URL+"/downgrade/releases/latest"); err == nil {
		t.Fatal("expected https -> http redirect downgrade to be refused")
	}

	// 3. Redirect to disallowed external host refused.
	if _, err := ResolveRelease(ctx, tr, tlsSrv.URL+"/evil-host/releases/latest"); err == nil {
		t.Fatal("expected redirect to evil.example to be refused")
	}

	// 4. Cross-port redirect on same host from override URL refused fail-closed.
	if _, err := ResolveRelease(ctx, tr, tlsSrv.URL+"/cross-port/releases/latest"); err == nil {
		t.Fatal("expected cross-port redirect from override URL to be refused")
	}

	// 5. Cross-port redirect during downloadText refused fail-closed.
	overrideURL, parseErr := ValidateHTTPSURL(tlsSrv.URL)
	if parseErr != nil {
		t.Fatal(parseErr)
	}
	if _, dlErr := downloadText(ctx, tr, tlsSrv.URL+"/cross-port-dl", CanonicalHTTPSAuthority(overrideURL), MaxTextBytes); dlErr == nil {
		t.Fatal("expected cross-port redirect in downloadText to be refused")
	}

	// 6. Redirect loop (>5 hops) refused.
	if _, loopErr := ResolveRelease(ctx, tr, tlsSrv.URL+"/loop/releases/latest"); loopErr == nil {
		t.Fatal("expected redirect loop to be refused")
	}

	// 7. Valid same-host/same-port HTTPS redirect accepted and pinned to tag v2.4.0.
	rel, err := ResolveRelease(ctx, tr, tlsSrv.URL+"/good/releases/latest")
	if err != nil {
		t.Fatalf("expected valid TLS redirect to succeed, got: %v", err)
	}
	if rel.Tag != "v2.4.0" || rel.DownloadBase != tlsSrv.URL+"/good/releases/download/v2.4.0" {
		t.Fatalf("unexpected resolved release: %+v", rel)
	}
}

func TestValidateReleaseURLPortPinning(t *testing.T) {
	// Allowed GitHub release hosts on default or explicit port 443.
	for _, okURL := range []string{
		"https://github.com/n0mahd/mixtape/releases/latest",
		"https://github.com:443/n0mahd/mixtape/releases/latest",
		"https://objects.githubusercontent.com/github-production-release-asset/123",
		"https://objects.githubusercontent.com:443/github-production-release-asset/123",
		"https://release-assets.githubusercontent.com/asset.tar.gz",
		"https://github-releases.githubusercontent.com/asset.tar.gz",
	} {
		if _, err := ValidateReleaseURL(okURL, ""); err != nil {
			t.Fatalf("ValidateReleaseURL(%q, \"\") unexpected error: %v", okURL, err)
		}
	}

	// Non-443 ports on allowlisted GitHub hosts MUST be rejected fail-closed.
	for _, badURL := range []string{
		"https://github.com:8443/n0mahd/mixtape/releases/latest",
		"https://objects.githubusercontent.com:8443/asset.tar.gz",
		"https://release-assets.githubusercontent.com:8080/asset.tar.gz",
		"https://github-releases.githubusercontent.com:9443/asset.tar.gz",
		"http://github.com/n0mahd/mixtape/releases/latest",
		"https://evil.example/n0mahd/mixtape/releases/latest",
	} {
		if _, err := ValidateReleaseURL(badURL, ""); err == nil {
			t.Fatalf("ValidateReleaseURL(%q, \"\") should have failed", badURL)
		}
	}

	// Override authority enforces exact canonical host:port matching.
	if _, err := ValidateReleaseURL("https://127.0.0.1:12345/releases/tag/v1.0.0", "127.0.0.1:12345"); err != nil {
		t.Fatalf("expected exact override host:port match to succeed: %v", err)
	}
	if _, err := ValidateReleaseURL("https://127.0.0.1:9999/releases/tag/v1.0.0", "127.0.0.1:12345"); err == nil {
		t.Fatal("expected cross-port override URL (127.0.0.1:12345 -> 127.0.0.1:9999) to be rejected")
	}
	if _, err := ValidateReleaseURL("https://mirror.example.com:443/releases/tag/v1.0.0", "mirror.example.com"); err != nil {
		t.Fatalf("expected canonical default port 443 match to succeed: %v", err)
	}
	if _, err := ValidateReleaseURL("https://mirror.example.com:8443/releases/tag/v1.0.0", "mirror.example.com"); err == nil {
		t.Fatal("expected non-443 port against default-443 override to be rejected")
	}

	// Initial non-443 GitHub URL rejected by downloadText & downloadFileWithSHA256.
	ctx := context.Background()
	if _, err := downloadText(ctx, nil, "https://github.com:8443/n0mahd/mixtape/releases/download/v1.0.0/SHA256SUMS", "", MaxTextBytes); err == nil {
		t.Fatal("expected downloadText to reject https://github.com:8443")
	}
	if _, _, err := downloadFileWithSHA256(ctx, nil, "https://objects.githubusercontent.com:8443/asset.tar.gz", "", filepath.Join(t.TempDir(), "out"), MaxArchiveBytes); err == nil {
		t.Fatal("expected downloadFileWithSHA256 to reject https://objects.githubusercontent.com:8443")
	}
}

func TestMaliciousTarGzRefusal(t *testing.T) {
	tmp, err := os.MkdirTemp("/tmp", "mt-tar-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if rmErr := os.RemoveAll(tmp); rmErr != nil {
			t.Logf("cleanup %s: %v", tmp, rmErr)
		}
	})

	cases := []struct {
		name     string
		platform DesktopPlatform
		specs    []tarSpec
	}{
		{
			name:     "symlink entry",
			platform: PlatformLinuxX8664,
			specs: []tarSpec{
				{name: "mixtape-desktop", body: []byte("elf")},
				{name: "mixtape-passkey-helper", typeflag: tar.TypeSymlink, linkname: "/etc/passwd"},
			},
		},
		{
			name:     "hardlink entry",
			platform: PlatformLinuxX8664,
			specs: []tarSpec{
				{name: "mixtape-desktop", body: []byte("elf")},
				{name: "mixtape-passkey-helper", typeflag: tar.TypeLink, linkname: "mixtape-desktop"},
			},
		},
		{
			name:     "parent traversal",
			platform: PlatformLinuxX8664,
			specs: []tarSpec{
				{name: "../escape", body: []byte("evil")},
			},
		},
		{
			name:     "absolute path",
			platform: PlatformLinuxX8664,
			specs: []tarSpec{
				{name: "/usr/local/bin/mixtape-desktop", body: []byte("evil")},
			},
		},
		{
			name:     "appledouble dot-underscore",
			platform: PlatformLinuxX8664,
			specs: []tarSpec{
				{name: "mixtape-desktop", body: []byte("elf")},
				{name: "._mixtape-desktop", body: []byte("mac-junk")},
			},
		},
		{
			name:     "duplicate entry",
			platform: PlatformLinuxX8664,
			specs: []tarSpec{
				{name: "mixtape-desktop", body: []byte("elf1")},
				{name: "mixtape-desktop", body: []byte("elf2")},
			},
		},
		{
			name:     "unexpected file in linux archive",
			platform: PlatformLinuxX8664,
			specs: []tarSpec{
				{name: "mixtape-desktop", body: []byte("elf")},
				{name: "postinstall.sh", body: []byte("id")},
			},
		},
		{
			name:     "macos outside Mixtape.app",
			platform: PlatformMacosAarch64,
			specs: []tarSpec{
				{name: "Mixtape.app/Contents/MacOS/mixtape-desktop", body: []byte("macho")},
				{name: "Other.app/evil", body: []byte("bad")},
			},
		},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			archivePath := filepath.Join(tmp, fmt.Sprintf("bad-%d.tar.gz", i))
			if err := os.WriteFile(archivePath, buildTarGz(t, tc.specs), 0o600); err != nil {
				t.Fatal(err)
			}
			extractDir := filepath.Join(tmp, fmt.Sprintf("extract-%d", i))
			if err := os.Mkdir(extractDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := ValidateAndExtractArchive(archivePath, extractDir, tc.platform); err == nil {
				t.Fatalf("expected %s to be refused", tc.name)
			}
			entries, rdErr := os.ReadDir(extractDir)
			if rdErr != nil {
				t.Fatal(rdErr)
			}
			if len(entries) != 0 {
				t.Fatalf("Pass 1 should have prevented creating any files, found %d", len(entries))
			}
		})
	}

	// Raw PAX extended header ('x') carrying linkpath=/etc/shadow MUST be refused.
	t.Run("raw pax linkpath header", func(t *testing.T) {
		paxArchive := filepath.Join(tmp, "pax-linkpath.tar.gz")
		if err := os.WriteFile(paxArchive, buildRawPAXLinkpathTarGz(t), 0o600); err != nil {
			t.Fatal(err)
		}
		paxDir := filepath.Join(tmp, "extract-pax")
		if err := os.Mkdir(paxDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := ValidateAndExtractArchive(paxArchive, paxDir, PlatformLinuxX8664); err == nil {
			t.Fatal("expected raw PAX linkpath header to be refused")
		}
	})

	// Exceeding MaxArchiveEntries (512) MUST be refused before extraction.
	var many []tarSpec
	many = append(many, tarSpec{name: "Mixtape.app/Contents/MacOS/mixtape-desktop", body: []byte("bin")})
	for i := range MaxArchiveEntries + 5 {
		many = append(many, tarSpec{name: fmt.Sprintf("Mixtape.app/Contents/Resources/f%d", i), body: []byte("x")})
	}
	manyPath := filepath.Join(tmp, "many.tar.gz")
	if err := os.WriteFile(manyPath, buildTarGz(t, many), 0o600); err != nil {
		t.Fatal(err)
	}
	manyDir := filepath.Join(tmp, "extract-many")
	if err := os.Mkdir(manyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := ValidateAndExtractArchive(manyPath, manyDir, PlatformMacosAarch64); err == nil {
		t.Fatal("expected >512-entry archive to be refused")
	}
}

func TestDownloadVerifyAtomicSwapAndRollback(t *testing.T) {
	tmp, err := os.MkdirTemp("/tmp", "mt-upd-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if rmErr := os.RemoveAll(tmp); rmErr != nil {
			t.Logf("cleanup %s: %v", tmp, rmErr)
		}
	})

	installDir := filepath.Join(tmp, "bin")
	if mkErr := os.MkdirAll(installDir, 0o755); mkErr != nil { // #nosec G301 -- test bin dir
		t.Fatal(mkErr)
	}
	exePath := filepath.Join(installDir, "mixtape-desktop")
	uiPath := filepath.Join(installDir, "mixtape-desktop-ui")
	helperPath := filepath.Join(installDir, "mixtape-passkey-helper")
	if wErr := os.WriteFile(exePath, []byte("old-desktop-v1"), 0o755); wErr != nil { // #nosec G306
		t.Fatal(wErr)
	}
	if wErr := os.WriteFile(uiPath, []byte("old-ui-v1"), 0o755); wErr != nil { // #nosec G306
		t.Fatal(wErr)
	}
	if wErr := os.WriteFile(helperPath, []byte("old-helper-v1"), 0o755); wErr != nil { // #nosec G306
		t.Fatal(wErr)
	}

	goodTar := buildTarGz(t, []tarSpec{
		{name: "mixtape-desktop", body: []byte("new-desktop-v2")},
		{name: "mixtape-desktop-ui", body: []byte("new-ui-v2")},
		{name: "mixtape-passkey-helper", body: []byte("new-helper-v2")},
	})
	goodSHA := sha256HexBytes(goodTar)
	assetName := PlatformLinuxX8664.AssetName()

	priv, pubKey := testGenerateReleaseKey(t, "primary-test")
	verifyFn := testVerifierForKeys([]mcrypto.PublicReleaseKey{pubKey})

	badSums := "# mixtape-release: v2.0.0\n" + strings.Repeat("0", 64) + "  " + assetName + "\n"
	badSumsSig := testSignReleaseSums(t, priv, []byte(badSums))
	goodSums := "# mixtape-release: v2.0.0\n" + goodSHA + "  " + assetName + "\n"
	goodSumsSig := testSignReleaseSums(t, priv, []byte(goodSums))
	serveBadSums := true

	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dl/SHA256SUMS":
			if serveBadSums {
				if _, wErr := w.Write([]byte(badSums)); wErr != nil {
					_ = wErr
				}
			} else {
				if _, wErr := w.Write([]byte(goodSums)); wErr != nil {
					_ = wErr
				}
			}
		case "/dl/SHA256SUMS.sig":
			if serveBadSums {
				if _, wErr := w.Write(badSumsSig); wErr != nil {
					_ = wErr
				}
			} else {
				if _, wErr := w.Write(goodSumsSig); wErr != nil {
					_ = wErr
				}
			}
		case "/dl/" + assetName:
			if _, wErr := w.Write(goodTar); wErr != nil {
				_ = wErr
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer tlsSrv.Close()

	u, err := ValidateHTTPSURL(tlsSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	target := InstallTarget{
		Kind:       TargetLinuxBinary,
		ExePath:    exePath,
		InstallDir: installDir,
		Home:       tmp,
	}
	rel := ResolvedRelease{
		Tag:          "v2.0.0",
		DownloadBase: tlsSrv.URL + "/dl",
		ReleaseURL:   tlsSrv.URL + "/releases/tag/v2.0.0",
	}

	// 1. Bad SHA256SUMS MUST fail closed and leave existing binaries untouched.
	_, err = DownloadAndApplyFromReleaseWithVerifier(context.Background(), tlsSrv.Client().Transport, CanonicalHTTPSAuthority(u), rel, PlatformLinuxX8664, target, MaxArchiveBytes, nil, verifyFn)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "sha-256 verification failed") {
		t.Fatalf("expected SHA-256 failure, got %v", err)
	}
	gotOld, rOldErr := os.ReadFile(exePath) // #nosec G304 -- test binary
	if rOldErr != nil || string(gotOld) != "old-desktop-v1" {
		t.Fatalf("binary modified despite SHA-256 mismatch: %q (err=%v)", gotOld, rOldErr)
	}

	// 2. Valid SHA256SUMS swaps all three binaries atomically!
	serveBadSums = false
	var stages []UpdateState
	outcome, err := DownloadAndApplyFromReleaseWithVerifier(context.Background(), tlsSrv.Client().Transport, CanonicalHTTPSAuthority(u), rel, PlatformLinuxX8664, target, MaxArchiveBytes, func(st UpdateState) {
		stages = append(stages, st)
	}, verifyFn)
	if err != nil {
		t.Fatalf("DownloadAndApplyFromRelease failed: %v", err)
	}
	if outcome.Version != "2.0.0" || outcome.SHA256 != goodSHA {
		t.Fatalf("unexpected outcome: %+v", outcome)
	}
	if len(stages) != 2 || stages[0] != StateDownloading || stages[1] != StateInstalling {
		t.Fatalf("unexpected stages: %+v", stages)
	}
	for p, want := range map[string]string{
		exePath:    "new-desktop-v2",
		uiPath:     "new-ui-v2",
		helperPath: "new-helper-v2",
	} {
		b, rErr := os.ReadFile(p) // #nosec G304 -- test binary
		if rErr != nil || string(b) != want {
			t.Fatalf("%s = %q (err=%v), want %q", p, string(b), rErr, want)
		}
	}

	// 3. Deterministic rollback: simulate failure on final mixtape-desktop rename -> ALL siblings restored!
	extractDir := filepath.Join(tmp, "rollback-extract")
	if mkErr := os.Mkdir(extractDir, 0o700); mkErr != nil {
		t.Fatal(mkErr)
	}
	if wErr := os.WriteFile(filepath.Join(extractDir, "mixtape-desktop"), []byte("v3-desktop"), 0o755); wErr != nil { // #nosec G306
		t.Fatal(wErr)
	}
	if wErr := os.WriteFile(filepath.Join(extractDir, "mixtape-desktop-ui"), []byte("v3-ui"), 0o755); wErr != nil { // #nosec G306
		t.Fatal(wErr)
	}
	if wErr := os.WriteFile(filepath.Join(extractDir, "mixtape-passkey-helper"), []byte("v3-helper"), 0o755); wErr != nil { // #nosec G306
		t.Fatal(wErr)
	}

	err = applyLinuxExtracted(extractDir, exePath, installDir, tmp, func(src, dst string) error {
		if dst == exePath {
			return errors.New("simulated EXDEV on final swap")
		}
		return os.Rename(src, dst)
	})
	if err == nil {
		t.Fatal("expected simulated rename failure")
	}
	for p, want := range map[string]string{
		exePath:    "new-desktop-v2",
		uiPath:     "new-ui-v2",
		helperPath: "new-helper-v2",
	} {
		b, rErr := os.ReadFile(p) // #nosec G304 -- test binary
		if rErr != nil || string(b) != want {
			t.Fatalf("rollback failed for %s: got %q (err=%v), want %q", p, string(b), rErr, want)
		}
	}

	// 4. macOS .app bundle atomic swap + rollback test.
	appsDir := filepath.Join(tmp, "Applications")
	bundlePath := filepath.Join(appsDir, "Mixtape.app")
	if mkErr := os.MkdirAll(filepath.Join(bundlePath, "Contents", "MacOS"), 0o755); mkErr != nil { // #nosec G301 -- test bundle dir
		t.Fatal(mkErr)
	}
	origMacBin := filepath.Join(bundlePath, "Contents", "MacOS", "mixtape-desktop")
	origMacUI := filepath.Join(bundlePath, "Contents", "MacOS", "mixtape-desktop-ui")
	if wErr := os.WriteFile(origMacBin, []byte("mac-v1"), 0o755); wErr != nil { // #nosec G306
		t.Fatal(wErr)
	}
	if wErr := os.WriteFile(origMacUI, []byte("mac-ui-v1"), 0o755); wErr != nil { // #nosec G306
		t.Fatal(wErr)
	}

	macExtract := filepath.Join(tmp, "mac-extract")
	if mkErr := os.MkdirAll(filepath.Join(macExtract, "Mixtape.app", "Contents", "MacOS"), 0o755); mkErr != nil { // #nosec G301 -- test bundle dir
		t.Fatal(mkErr)
	}
	if wErr := os.WriteFile(filepath.Join(macExtract, "Mixtape.app", "Contents", "MacOS", "mixtape-desktop"), []byte("mac-v2"), 0o755); wErr != nil { // #nosec G306
		t.Fatal(wErr)
	}
	if wErr := os.WriteFile(filepath.Join(macExtract, "Mixtape.app", "Contents", "MacOS", "mixtape-desktop-ui"), []byte("mac-ui-v2"), 0o755); wErr != nil { // #nosec G306
		t.Fatal(wErr)
	}

	err = applyMacosExtracted(macExtract, bundlePath, appsDir, func(src, dst string) error {
		if dst == bundlePath {
			return errors.New("simulated macOS bundle swap failure")
		}
		return os.Rename(src, dst)
	})
	if err == nil {
		t.Fatal("expected simulated macOS swap failure")
	}
	restoredMac, err := os.ReadFile(origMacBin) // #nosec G304 -- test bundle binary
	if err != nil || string(restoredMac) != "mac-v1" {
		t.Fatalf("macOS rollback failed: got %q (err=%v), want mac-v1", string(restoredMac), err)
	}
	restoredMacUI, err := os.ReadFile(origMacUI) // #nosec G304 -- test bundle binary
	if err != nil || string(restoredMacUI) != "mac-ui-v1" {
		t.Fatalf("macOS UI rollback failed: got %q (err=%v), want mac-ui-v1", string(restoredMacUI), err)
	}
}

func TestLegacyAndIncompleteArchiveRefusal(t *testing.T) {
	tmp, err := os.MkdirTemp("/tmp", "mt-legacy-*")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if rmErr := os.RemoveAll(tmp); rmErr != nil {
			t.Logf("cleanup %s: %v", tmp, rmErr)
		}
	})

	// 1. ValidateAndExtractArchive rejects Linux & macOS archives missing, empty, or symlinked mixtape-desktop-ui.
	tarCases := []struct {
		name     string
		platform DesktopPlatform
		specs    []tarSpec
		wantErr  string
	}{
		{
			name:     "linux missing mixtape-desktop-ui",
			platform: PlatformLinuxX8664,
			specs: []tarSpec{
				{name: "mixtape-desktop", body: []byte("legacy-v014-elf")},
				{name: "mixtape-passkey-helper", body: []byte("helper")},
			},
			wantErr: "mixtape-desktop-ui",
		},
		{
			name:     "linux empty mixtape-desktop-ui",
			platform: PlatformLinuxX8664,
			specs: []tarSpec{
				{name: "mixtape-desktop", body: []byte("elf")},
				{name: "mixtape-desktop-ui", body: []byte{}},
			},
			wantErr: "mixtape-desktop-ui",
		},
		{
			name:     "linux symlinked mixtape-desktop-ui",
			platform: PlatformLinuxX8664,
			specs: []tarSpec{
				{name: "mixtape-desktop", body: []byte("elf")},
				{name: "mixtape-desktop-ui", typeflag: tar.TypeSymlink, linkname: "mixtape-desktop"},
			},
			wantErr: "symlink",
		},
		{
			name:     "macos missing mixtape-desktop-ui",
			platform: PlatformMacosAarch64,
			specs: []tarSpec{
				{name: "Mixtape.app", typeflag: tar.TypeDir},
				{name: "Mixtape.app/Contents/MacOS/mixtape-desktop", body: []byte("legacy-v014-macho")},
			},
			wantErr: "Mixtape.app/Contents/MacOS/mixtape-desktop-ui",
		},
		{
			name:     "macos empty mixtape-desktop-ui",
			platform: PlatformMacosAarch64,
			specs: []tarSpec{
				{name: "Mixtape.app", typeflag: tar.TypeDir},
				{name: "Mixtape.app/Contents/MacOS/mixtape-desktop", body: []byte("macho")},
				{name: "Mixtape.app/Contents/MacOS/mixtape-desktop-ui", body: []byte{}},
			},
			wantErr: "Mixtape.app/Contents/MacOS/mixtape-desktop-ui",
		},
		{
			name:     "macos symlinked mixtape-desktop-ui",
			platform: PlatformMacosAarch64,
			specs: []tarSpec{
				{name: "Mixtape.app", typeflag: tar.TypeDir},
				{name: "Mixtape.app/Contents/MacOS/mixtape-desktop", body: []byte("macho")},
				{name: "Mixtape.app/Contents/MacOS/mixtape-desktop-ui", typeflag: tar.TypeSymlink, linkname: "mixtape-desktop"},
			},
			wantErr: "symlink",
		},
	}

	for i, tc := range tarCases {
		t.Run(tc.name, func(t *testing.T) {
			archivePath := filepath.Join(tmp, fmt.Sprintf("legacy-%d.tar.gz", i))
			if wErr := os.WriteFile(archivePath, buildTarGz(t, tc.specs), 0o600); wErr != nil {
				t.Fatal(wErr)
			}
			extractDir := filepath.Join(tmp, fmt.Sprintf("legacy-extract-%d", i))
			if mkErr := os.Mkdir(extractDir, 0o700); mkErr != nil {
				t.Fatal(mkErr)
			}
			vErr := ValidateAndExtractArchive(archivePath, extractDir, tc.platform)
			if vErr == nil {
				t.Fatalf("expected %s to be rejected", tc.name)
			}
			if !strings.Contains(vErr.Error(), tc.wantErr) {
				t.Fatalf("error %q did not contain %q", vErr.Error(), tc.wantErr)
			}
			entries, rdErr := os.ReadDir(extractDir)
			if rdErr != nil {
				t.Fatal(rdErr)
			}
			if len(entries) != 0 {
				t.Fatalf("Pass 1 should have prevented creating any files, found %d", len(entries))
			}
		})
	}

	// 2. End-to-end DownloadAndApplyFromRelease rejects valid-SHA256 legacy tarballs
	// and leaves existing Linux and macOS installations byte-for-byte untouched.
	linuxLegacyTar := buildTarGz(t, []tarSpec{
		{name: "mixtape-desktop", body: []byte("legacy-linux-v014")},
	})
	macosLegacyTar := buildTarGz(t, []tarSpec{
		{name: "Mixtape.app", typeflag: tar.TypeDir},
		{name: "Mixtape.app/Contents/MacOS/mixtape-desktop", body: []byte("legacy-mac-v014")},
	})
	priv, pubKey := testGenerateReleaseKey(t, "primary-test")
	verifyFn := testVerifierForKeys([]mcrypto.PublicReleaseKey{pubKey})

	linuxAsset := PlatformLinuxX8664.AssetName()
	macosAsset := PlatformMacosAarch64.AssetName()
	sums := "# mixtape-release: v0.2.0\n" +
		sha256HexBytes(linuxLegacyTar) + "  " + linuxAsset + "\n" +
		sha256HexBytes(macosLegacyTar) + "  " + macosAsset + "\n"
	sumsSig := testSignReleaseSums(t, priv, []byte(sums))

	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dl/SHA256SUMS":
			if _, wErr := w.Write([]byte(sums)); wErr != nil {
				_ = wErr
			}
		case "/dl/SHA256SUMS.sig":
			if _, wErr := w.Write(sumsSig); wErr != nil {
				_ = wErr
			}
		case "/dl/" + linuxAsset:
			if _, wErr := w.Write(linuxLegacyTar); wErr != nil {
				_ = wErr
			}
		case "/dl/" + macosAsset:
			if _, wErr := w.Write(macosLegacyTar); wErr != nil {
				_ = wErr
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer tlsSrv.Close()

	u, err := ValidateHTTPSURL(tlsSrv.URL)
	if err != nil {
		t.Fatal(err)
	}
	rel := ResolvedRelease{
		Tag:          "v0.2.0",
		DownloadBase: tlsSrv.URL + "/dl",
		ReleaseURL:   tlsSrv.URL + "/releases/tag/v0.2.0",
	}

	// Linux existing two-process install untouched.
	linDir := filepath.Join(tmp, "lin-bin")
	if mkErr := os.MkdirAll(linDir, 0o755); mkErr != nil { // #nosec G301
		t.Fatal(mkErr)
	}
	linExe := filepath.Join(linDir, "mixtape-desktop")
	linUI := filepath.Join(linDir, "mixtape-desktop-ui")
	if wErr := os.WriteFile(linExe, []byte("current-linux-desktop"), 0o755); wErr != nil { // #nosec G306
		t.Fatal(wErr)
	}
	if wErr := os.WriteFile(linUI, []byte("current-linux-ui"), 0o755); wErr != nil { // #nosec G306
		t.Fatal(wErr)
	}
	_, err = DownloadAndApplyFromReleaseWithVerifier(
		context.Background(),
		tlsSrv.Client().Transport,
		CanonicalHTTPSAuthority(u),
		rel,
		PlatformLinuxX8664,
		InstallTarget{Kind: TargetLinuxBinary, ExePath: linExe, InstallDir: linDir, Home: tmp},
		MaxArchiveBytes,
		nil,
		verifyFn,
	)
	if err == nil || !strings.Contains(err.Error(), "mixtape-desktop-ui") {
		t.Fatalf("expected Linux legacy archive rejection mentioning mixtape-desktop-ui, got %v", err)
	}
	if got, rErr := os.ReadFile(linExe); rErr != nil || string(got) != "current-linux-desktop" { // #nosec G304
		t.Fatalf("existing Linux mixtape-desktop modified: %q (err=%v)", got, rErr)
	}
	if got, rErr := os.ReadFile(linUI); rErr != nil || string(got) != "current-linux-ui" { // #nosec G304
		t.Fatalf("existing Linux mixtape-desktop-ui modified: %q (err=%v)", got, rErr)
	}

	// macOS existing two-process bundle untouched.
	macApps := filepath.Join(tmp, "mac-apps")
	macBundle := filepath.Join(macApps, "Mixtape.app")
	if mkErr := os.MkdirAll(filepath.Join(macBundle, "Contents", "MacOS"), 0o755); mkErr != nil { // #nosec G301
		t.Fatal(mkErr)
	}
	macExe := filepath.Join(macBundle, "Contents", "MacOS", "mixtape-desktop")
	macUI := filepath.Join(macBundle, "Contents", "MacOS", "mixtape-desktop-ui")
	if wErr := os.WriteFile(macExe, []byte("current-mac-desktop"), 0o755); wErr != nil { // #nosec G306
		t.Fatal(wErr)
	}
	if wErr := os.WriteFile(macUI, []byte("current-mac-ui"), 0o755); wErr != nil { // #nosec G306
		t.Fatal(wErr)
	}
	_, err = DownloadAndApplyFromReleaseWithVerifier(
		context.Background(),
		tlsSrv.Client().Transport,
		CanonicalHTTPSAuthority(u),
		rel,
		PlatformMacosAarch64,
		InstallTarget{Kind: TargetMacosAppBundle, ExePath: macExe, BundlePath: macBundle, ParentDir: macApps, Home: tmp},
		MaxArchiveBytes,
		nil,
		verifyFn,
	)
	if err == nil || !strings.Contains(err.Error(), "Mixtape.app/Contents/MacOS/mixtape-desktop-ui") {
		t.Fatalf("expected macOS legacy archive rejection mentioning mixtape-desktop-ui, got %v", err)
	}
	if got, rErr := os.ReadFile(macExe); rErr != nil || string(got) != "current-mac-desktop" { // #nosec G304
		t.Fatalf("existing macOS mixtape-desktop modified: %q (err=%v)", got, rErr)
	}
	if got, rErr := os.ReadFile(macUI); rErr != nil || string(got) != "current-mac-ui" { // #nosec G304
		t.Fatalf("existing macOS mixtape-desktop-ui modified: %q (err=%v)", got, rErr)
	}

	// 3. Direct applyLinuxExtracted / applyMacosExtracted defense-in-depth checks
	// (missing, empty, or symlinked mixtape-desktop-ui).
	for _, kind := range []string{"missing", "empty", "symlink"} {
		t.Run("applyLinuxExtracted-"+kind, func(t *testing.T) {
			ex := filepath.Join(tmp, "apply-lin-"+kind)
			if mkErr := os.MkdirAll(ex, 0o700); mkErr != nil {
				t.Fatal(mkErr)
			}
			if wErr := os.WriteFile(filepath.Join(ex, "mixtape-desktop"), []byte("new-desktop"), 0o755); wErr != nil { // #nosec G306
				t.Fatal(wErr)
			}
			switch kind {
			case "empty":
				if wErr := os.WriteFile(filepath.Join(ex, "mixtape-desktop-ui"), nil, 0o755); wErr != nil { // #nosec G306
					t.Fatal(wErr)
				}
			case "symlink":
				if sErr := os.Symlink(filepath.Join(ex, "mixtape-desktop"), filepath.Join(ex, "mixtape-desktop-ui")); sErr != nil {
					t.Fatal(sErr)
				}
			}
			if aErr := applyLinuxExtracted(ex, linExe, linDir, tmp, os.Rename); aErr == nil || !strings.Contains(aErr.Error(), "mixtape-desktop-ui") {
				t.Fatalf("applyLinuxExtracted(%s) = %v, want error mentioning mixtape-desktop-ui", kind, aErr)
			}
			if got, rErr := os.ReadFile(linExe); rErr != nil || string(got) != "current-linux-desktop" { // #nosec G304
				t.Fatalf("applyLinuxExtracted(%s) modified existing desktop: %q (err=%v)", kind, got, rErr)
			}
		})

		t.Run("applyMacosExtracted-"+kind, func(t *testing.T) {
			ex := filepath.Join(tmp, "apply-mac-"+kind)
			exMacOS := filepath.Join(ex, "Mixtape.app", "Contents", "MacOS")
			if mkErr := os.MkdirAll(exMacOS, 0o755); mkErr != nil { // #nosec G301
				t.Fatal(mkErr)
			}
			if wErr := os.WriteFile(filepath.Join(exMacOS, "mixtape-desktop"), []byte("new-mac"), 0o755); wErr != nil { // #nosec G306
				t.Fatal(wErr)
			}
			switch kind {
			case "empty":
				if wErr := os.WriteFile(filepath.Join(exMacOS, "mixtape-desktop-ui"), nil, 0o755); wErr != nil { // #nosec G306
					t.Fatal(wErr)
				}
			case "symlink":
				if sErr := os.Symlink(filepath.Join(exMacOS, "mixtape-desktop"), filepath.Join(exMacOS, "mixtape-desktop-ui")); sErr != nil {
					t.Fatal(sErr)
				}
			}
			if aErr := applyMacosExtracted(ex, macBundle, macApps, os.Rename); aErr == nil || !strings.Contains(aErr.Error(), "mixtape-desktop-ui") {
				t.Fatalf("applyMacosExtracted(%s) = %v, want error mentioning mixtape-desktop-ui", kind, aErr)
			}
			if got, rErr := os.ReadFile(macExe); rErr != nil || string(got) != "current-mac-desktop" { // #nosec G304
				t.Fatalf("applyMacosExtracted(%s) modified existing macOS desktop: %q (err=%v)", kind, got, rErr)
			}
		})
	}
}

func TestRewriteDesktopEntryAndLinuxMetadataUpdate(t *testing.T) {
	tpl := "[Desktop Entry]\nType=Application\nName=Mixtape\nExec=mixtape-desktop %u\nIcon=mixtape\n"
	exe := `/home/user/My Apps/bin/$mixtape"100%\` + "`" + `desktop`
	got, ok := rewriteDesktopEntry(tpl, exe)
	if !ok {
		t.Fatal("rewriteDesktopEntry returned ok=false for valid exePath")
	}
	wantExec := `Exec="/home/user/My Apps/bin/\\$mixtape\\"100%%\\\\` + "\\\\`" + `desktop" %u`
	if !strings.Contains(got, wantExec+"\n") {
		t.Fatalf("rewriteDesktopEntry() =\n%s\nwant line: %s", got, wantExec)
	}
	if !strings.Contains(got, "Name=Mixtape\n") || !strings.Contains(got, "Icon=mixtape\n") {
		t.Fatalf("rewriteDesktopEntry() dropped unrelated lines:\n%s", got)
	}

	// Validate generated .desktop file with /usr/bin/desktop-file-validate when present.
	if _, statErr := os.Stat("/usr/bin/desktop-file-validate"); statErr == nil {
		validatePath := filepath.Join(t.TempDir(), "mixtape.desktop")
		if wErr := os.WriteFile(validatePath, []byte(got), 0o644); wErr != nil { // #nosec G306
			t.Fatal(wErr)
		}
		cmd := exec.CommandContext(context.Background(), "/usr/bin/desktop-file-validate", validatePath) // #nosec G204 -- fixed system binary on test file
		if out, vErr := cmd.CombinedOutput(); vErr != nil {
			t.Fatalf("/usr/bin/desktop-file-validate failed on rewritten .desktop:\n%s\noutput:\n%s", got, string(out))
		}
	}

	// Reject any ASCII control byte (< 0x20 or 0x7f) in exePath.
	for _, badExe := range []string{
		"/home/user/bin/mixtape\nExec=evil",
		"/home/user/bin/mixtape\rdesktop",
		"/home/user/bin/mixtape\tdesktop",
		"/home/user/bin/mixtape\x00desktop",
		"/home/user/bin/mixtape\x1fdesktop",
		"/home/user/bin/mixtape\x7fdesktop",
	} {
		if rendered, ok := rewriteDesktopEntry(tpl, badExe); ok || rendered != "" {
			t.Errorf("rewriteDesktopEntry(%q) = (%q, %t), want (\"\", false)", badExe, rendered, ok)
		}
	}

	// Verify applyLinuxExtracted writes rewritten mixtape.desktop + mixtape.png to XDG_DATA_HOME,
	// and does NOT overwrite them if the binary swap fails and rolls back.
	tmp := t.TempDir()
	xdgData := filepath.Join(tmp, "xdg-data")
	t.Setenv("XDG_DATA_HOME", xdgData)

	installDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(installDir, 0o755); err != nil { // #nosec G301
		t.Fatal(err)
	}
	exePath := filepath.Join(installDir, "mixtape-desktop")
	if err := os.WriteFile(exePath, []byte("old-bin"), 0o755); err != nil { // #nosec G306
		t.Fatal(err)
	}

	extractDir := filepath.Join(tmp, "extract")
	if err := os.MkdirAll(extractDir, 0o755); err != nil { // #nosec G301
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extractDir, "mixtape-desktop"), []byte("new-bin"), 0o755); err != nil { // #nosec G306
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extractDir, "mixtape-desktop-ui"), []byte("new-ui-bin"), 0o755); err != nil { // #nosec G306
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extractDir, "mixtape.desktop"), []byte(tpl), 0o644); err != nil { // #nosec G306
		t.Fatal(err)
	}
	iconBytes := []byte("\x89PNG\r\n\x1a\nfake-icon-512")
	if err := os.WriteFile(filepath.Join(extractDir, "icon-512.png"), iconBytes, 0o644); err != nil { // #nosec G306
		t.Fatal(err)
	}

	// Control bytes in exePath skip writing mixtape.desktop while not crashing.
	ctrlXDG := filepath.Join(tmp, "xdg-ctrl")
	t.Setenv("XDG_DATA_HOME", ctrlXDG)
	updateLinuxDesktopMetadataBestEffort(extractDir, "/tmp/bad\nExec=evil", tmp)
	if _, err := os.Lstat(filepath.Join(ctrlXDG, "applications", "mixtape.desktop")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("control-byte exePath unexpectedly wrote mixtape.desktop (err=%v)", err)
	}
	t.Setenv("XDG_DATA_HOME", xdgData)

	// Failed binary swap must NOT write metadata.
	if err := applyLinuxExtracted(extractDir, exePath, installDir, tmp, func(_, dst string) error {
		if dst == exePath {
			return errors.New("swap fail")
		}
		return nil
	}); err == nil {
		t.Fatal("expected swap fail")
	}
	desktopDst := filepath.Join(xdgData, "applications", "mixtape.desktop")
	iconDst := filepath.Join(xdgData, "icons", "hicolor", "512x512", "apps", "mixtape.png")
	if _, err := os.Lstat(desktopDst); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("failed swap unexpectedly created %s", desktopDst)
	}

	// Successful swap installs rewritten .desktop entry and 512px icon.
	if err := applyLinuxExtracted(extractDir, exePath, installDir, tmp, os.Rename); err != nil {
		t.Fatalf("applyLinuxExtracted failed: %v", err)
	}
	gotDesktop, err := os.ReadFile(desktopDst) // #nosec G304
	if err != nil {
		t.Fatalf("read installed mixtape.desktop: %v", err)
	}
	if !strings.Contains(string(gotDesktop), `Exec="`+exePath+`" %u`) {
		t.Fatalf("installed mixtape.desktop did not rewrite Exec:\n%s", string(gotDesktop))
	}
	gotIcon, err := os.ReadFile(iconDst) // #nosec G304
	if err != nil || string(gotIcon) != string(iconBytes) {
		t.Fatalf("installed mixtape.png mismatch: got %q (err=%v)", string(gotIcon), err)
	}

	// Also test fallback to home/.local/share when XDG_DATA_HOME is empty.
	t.Setenv("XDG_DATA_HOME", "")
	fallbackHome := filepath.Join(tmp, "home-fallback")
	updateLinuxDesktopMetadataBestEffort(extractDir, exePath, fallbackHome)
	if _, err := os.Stat(filepath.Join(fallbackHome, ".local", "share", "applications", "mixtape.desktop")); err != nil {
		t.Fatalf("fallback home mixtape.desktop missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(fallbackHome, ".local", "share", "icons", "hicolor", "512x512", "apps", "mixtape.png")); err != nil {
		t.Fatalf("fallback home mixtape.png missing: %v", err)
	}
}

func TestRestartOverlayServiceIfActiveBestEffort(t *testing.T) {
	ctx := context.Background()

	// 1. Linux: missing unit file -> no command invoked.
	emptyHome := t.TempDir()
	called := 0
	if ok := restartOverlayServiceIfActiveWith(ctx, emptyHome, "linux", func(_ context.Context, _ string, _ ...string) (int, string, error) {
		called++
		return 0, "", nil
	}); ok || called != 0 {
		t.Fatalf("missing systemd unit: ok=%v called=%d, want false/0", ok, called)
	}

	// 2. Linux: unit exists and is active -> invokes try-restart --no-block.
	linuxHome := t.TempDir()
	unitPath := filepath.Join(linuxHome, ".config", "systemd", "user", "mxtp-t3-overlay.service")
	if err := os.MkdirAll(filepath.Dir(unitPath), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unitPath, []byte("[Unit]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var linuxCalls []string
	ok := restartOverlayServiceIfActiveWith(ctx, linuxHome, "linux", func(_ context.Context, name string, args ...string) (int, string, error) {
		linuxCalls = append(linuxCalls, name+" "+strings.Join(args, " "))
		return 0, "", nil
	})
	if !ok {
		t.Fatalf("expected active linux overlay service restart to return true")
	}
	if len(linuxCalls) != 2 ||
		linuxCalls[0] != "systemctl --user is-active --quiet mxtp-t3-overlay.service" ||
		linuxCalls[1] != "systemctl --user try-restart --no-block mxtp-t3-overlay.service" {
		t.Fatalf("unexpected linux calls: %v", linuxCalls)
	}

	// 3. Linux: unit exists but inactive (exit 3) -> does not restart.
	linuxCalls = nil
	ok = restartOverlayServiceIfActiveWith(ctx, linuxHome, "linux", func(_ context.Context, name string, args ...string) (int, string, error) {
		linuxCalls = append(linuxCalls, name+" "+strings.Join(args, " "))
		return 3, "", nil
	})
	if ok || len(linuxCalls) != 1 {
		t.Fatalf("inactive linux unit should not restart: ok=%v calls=%v", ok, linuxCalls)
	}

	// 4. macOS: plist exists and launchctl print reports running -> invokes launchctl kickstart -k.
	macHome := t.TempDir()
	plistPath := filepath.Join(macHome, "Library", "LaunchAgents", "dev.mxtp.t3-overlay.plist")
	if err := os.MkdirAll(filepath.Dir(plistPath), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plistPath, []byte("<plist/>"), 0o600); err != nil {
		t.Fatal(err)
	}
	var macCalls []string
	ok = restartOverlayServiceIfActiveWith(ctx, macHome, "darwin", func(_ context.Context, name string, args ...string) (int, string, error) {
		cmdLine := name + " " + strings.Join(args, " ")
		macCalls = append(macCalls, cmdLine)
		switch name {
		case "id":
			return 0, "501", nil
		case "launchctl":
			if len(args) > 0 && args[0] == "print" {
				return 0, "state = running\n", nil
			}
			return 0, "", nil
		default:
			return 1, "", nil
		}
	})
	if !ok {
		t.Fatalf("expected active macOS overlay service restart to return true")
	}
	if len(macCalls) != 3 || macCalls[2] != "launchctl kickstart -k gui/501/dev.mxtp.t3-overlay" {
		t.Fatalf("unexpected macOS calls: %v", macCalls)
	}

	// 5. Manager.triggerOverlayRestart calls injectable hook cleanly.
	var hookHome string
	mgr := NewManager(linuxHome)
	mgr.onOverlayRestart = func(h string) { hookHome = h }
	mgr.triggerOverlayRestart()
	if hookHome != linuxHome {
		t.Fatalf("triggerOverlayRestart hook home = %q, want %q", hookHome, linuxHome)
	}
}

func TestDesktopUpdaterPublicReleaseSignatureVerification(t *testing.T) {
	primaryPriv, primaryKey := testGenerateReleaseKey(t, "primary-2026")
	backupPriv, backupKey := testGenerateReleaseKey(t, "backup-2026")
	untrustedPriv, _ := testGenerateReleaseKey(t, "attacker")
	trustedKeys := []mcrypto.PublicReleaseKey{primaryKey, backupKey}

	goodTar := buildTarGz(t, []tarSpec{
		{name: "mixtape-desktop", body: []byte("new-desktop-v2")},
		{name: "mixtape-desktop-ui", body: []byte("new-ui-v2")},
	})
	goodSHA := sha256HexBytes(goodTar)
	assetName := PlatformLinuxX8664.AssetName()
	validSums := fmt.Sprintf("# mixtape-release: v2.0.0\n%s  %s\n", goodSHA, assetName)
	wrongTagSums := fmt.Sprintf("# mixtape-release: v0.1.0\n%s  %s\n", goodSHA, assetName)
	malformedSums := fmt.Sprintf("# mixtape-release: v2.0.0\n%s  %s\ngarbage-line\n", goodSHA, assetName)
	duplicateSums := fmt.Sprintf("# mixtape-release: v2.0.0\n%s  %s\n%s  %s\n", goodSHA, assetName, goodSHA, assetName)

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
			sig:  testSignReleaseSums(t, primaryPriv, []byte(validSums)),
		},
		{
			name: "valid_backup_key",
			sums: validSums,
			sig:  testSignReleaseSums(t, backupPriv, []byte(validSums)),
		},
		{
			name:       "missing_sig_fails_closed",
			sums:       validSums,
			missingSig: true,
			wantErr:    ErrReleaseSignature,
			wantSubstr: "SHA256SUMS.sig",
		},
		{
			name:       "tampered_sums_fails_closed",
			sums:       validSums + "# tampered\n",
			sig:        testSignReleaseSums(t, primaryPriv, []byte(validSums)),
			wantErr:    mcrypto.ErrReleaseSigInvalid,
			wantSubstr: "invalid or SHA256SUMS was modified",
		},
		{
			name:       "wrong_release_tag_fails_closed",
			sums:       wrongTagSums,
			sig:        testSignReleaseSums(t, primaryPriv, []byte(wrongTagSums)),
			wantErr:    mcrypto.ErrReleaseSigTagMismatch,
			wantSubstr: "does not match expected release v2.0.0",
		},
		{
			name:       "untrusted_key_fails_closed",
			sums:       validSums,
			sig:        testSignReleaseSums(t, untrustedPriv, []byte(validSums)),
			wantErr:    mcrypto.ErrReleaseSigUntrustedKey,
			wantSubstr: "not signed by a trusted Mixtape release key",
		},
		{
			name:           "default_embedded_keys_reject_untrusted",
			sums:           validSums,
			sig:            testSignReleaseSums(t, untrustedPriv, []byte(validSums)),
			useDefaultKeys: true,
			wantErr:        mcrypto.ErrReleaseSigUntrustedKey,
			wantSubstr:     "not signed by a trusted Mixtape release key",
		},
		{
			name:       "malformed_line_fails_closed",
			sums:       malformedSums,
			sig:        testSignReleaseSums(t, primaryPriv, []byte(malformedSums)),
			wantSubstr: "malformed line",
		},
		{
			name:       "duplicate_line_fails_closed",
			sums:       duplicateSums,
			sig:        testSignReleaseSums(t, primaryPriv, []byte(duplicateSums)),
			wantSubstr: "duplicate SHA256SUMS entry",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			installDir := filepath.Join(tmp, "bin")
			if mkErr := os.MkdirAll(installDir, 0o755); mkErr != nil { // #nosec G301
				t.Fatal(mkErr)
			}
			exePath := filepath.Join(installDir, "mixtape-desktop")
			uiPath := filepath.Join(installDir, "mixtape-desktop-ui")
			if wErr := os.WriteFile(exePath, []byte("old-desktop"), 0o755); wErr != nil { // #nosec G306
				t.Fatal(wErr)
			}
			if wErr := os.WriteFile(uiPath, []byte("old-ui"), 0o755); wErr != nil { // #nosec G306
				t.Fatal(wErr)
			}

			archiveDownloaded := atomic.Bool{}
			tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/dl/SHA256SUMS":
					if _, wErr := w.Write([]byte(tc.sums)); wErr != nil {
						t.Errorf("write SHA256SUMS: %v", wErr)
					}
				case "/dl/SHA256SUMS.sig":
					if tc.missingSig {
						http.NotFound(w, r)
						return
					}
					if _, wErr := w.Write(tc.sig); wErr != nil {
						t.Errorf("write SHA256SUMS.sig: %v", wErr)
					}
				case "/dl/" + assetName:
					archiveDownloaded.Store(true)
					if _, wErr := w.Write(goodTar); wErr != nil {
						t.Errorf("write archive: %v", wErr)
					}
				default:
					http.NotFound(w, r)
				}
			}))
			defer tlsSrv.Close()

			u, err := ValidateHTTPSURL(tlsSrv.URL)
			if err != nil {
				t.Fatal(err)
			}
			rel := ResolvedRelease{
				Tag:          "v2.0.0",
				DownloadBase: tlsSrv.URL + "/dl",
				ReleaseURL:   tlsSrv.URL + "/releases/tag/v2.0.0",
			}
			target := InstallTarget{
				Kind:       TargetLinuxBinary,
				ExePath:    exePath,
				InstallDir: installDir,
				Home:       tmp,
			}

			var applyErr error
			if tc.useDefaultKeys {
				_, applyErr = DownloadAndApplyFromRelease(
					context.Background(),
					tlsSrv.Client().Transport,
					CanonicalHTTPSAuthority(u),
					rel,
					PlatformLinuxX8664,
					target,
					MaxArchiveBytes,
					nil,
				)
			} else {
				_, applyErr = DownloadAndApplyFromReleaseWithVerifier(
					context.Background(),
					tlsSrv.Client().Transport,
					CanonicalHTTPSAuthority(u),
					rel,
					PlatformLinuxX8664,
					target,
					MaxArchiveBytes,
					nil,
					testVerifierForKeys(trustedKeys),
				)
			}

			if tc.wantErr == nil && tc.wantSubstr == "" {
				if applyErr != nil {
					t.Fatalf("unexpected error: %v", applyErr)
				}
				got, rErr := os.ReadFile(exePath) // #nosec G304
				if rErr != nil || string(got) != "new-desktop-v2" {
					t.Fatalf("expected updated desktop binary, got %q (err=%v)", got, rErr)
				}
				return
			}

			if applyErr == nil {
				t.Fatalf("expected error, got nil")
			}
			if tc.wantErr != nil && !errors.Is(applyErr, tc.wantErr) {
				t.Fatalf("err = %v, want errors.Is(%v)", applyErr, tc.wantErr)
			}
			if tc.wantSubstr != "" && !strings.Contains(applyErr.Error(), tc.wantSubstr) {
				t.Fatalf("err %q missing expected phrase %q", applyErr.Error(), tc.wantSubstr)
			}
			if archiveDownloaded.Load() {
				t.Fatal("archive must NEVER be downloaded when signature or manifest validation fails")
			}
			got, rErr := os.ReadFile(exePath) // #nosec G304
			if rErr != nil || string(got) != "old-desktop" {
				t.Fatalf("existing binary modified despite failed verification: %q (err=%v)", got, rErr)
			}
		})
	}
}

func isCaseInsensitiveDir(t *testing.T, dir string) bool {
	t.Helper()
	lower := filepath.Join(dir, "casecheck")
	if err := os.WriteFile(lower, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := os.Remove(lower); err != nil {
			t.Logf("cleanup %s: %v", lower, err)
		}
	}()
	lowerInfo, err := os.Lstat(lower)
	if err != nil {
		t.Fatal(err)
	}
	upperInfo, err := os.Lstat(filepath.Join(dir, "CASECHECK"))
	if err != nil {
		return false
	}
	return os.SameFile(lowerInfo, upperInfo)
}

func TestCleanupLegacyLinuxDesktopEntries(t *testing.T) {
	const (
		canonicalDesktop = "[Desktop Entry]\nType=Application\nName=Mixtape\nExec=\"/home/user/.local/bin/mixtape-desktop\" %u\nIcon=mixtape\n"
		legacyDesktop    = "[Desktop Entry]\nType=Application\nName=Mixtape\nExec=\"/home/user/.local/bin/mixtape-desktop\" %u\nIcon=mixtape-desktop\n"
		hubWebappOmarchy = "[Desktop Entry]\nVersion=1.0\nName=Mixtape\nComment=Mixtape\nExec=omarchy-launch-webapp \"https://hub.example.ts.net:7443/\"\nTerminal=false\nType=Application\nIcon=/home/user/.local/share/applications/icons/Mixtape.png\nStartupNotify=true\n"
		hubWebappXdgOpen = "[Desktop Entry]\nVersion=1.0\nName=Mixtape\nComment=Mixtape\nExec=xdg-open \"https://hub.example.ts.net:7443/\"\nTerminal=false\nType=Application\nIcon=/home/user/.local/share/applications/icons/Mixtape.png\nStartupNotify=true\n"
	)

	t.Run("removes legacy and hub-generated duplicates while keeping canonical files", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			hubBody string
		}{
			{name: "omarchy-launch-webapp", hubBody: hubWebappOmarchy},
			{name: "xdg-open", hubBody: hubWebappXdgOpen},
		} {
			t.Run(tc.name, func(t *testing.T) {
				xdgData := t.TempDir()
				caseInsensitive := isCaseInsensitiveDir(t, xdgData)
				appsDir := filepath.Join(xdgData, "applications")
				iconsDir := filepath.Join(xdgData, "icons", "hicolor", "512x512", "apps")
				if err := os.MkdirAll(appsDir, 0o755); err != nil { // #nosec G301
					t.Fatal(err)
				}
				if err := os.MkdirAll(iconsDir, 0o755); err != nil { // #nosec G301
					t.Fatal(err)
				}

				canonDesktopPath := filepath.Join(appsDir, "mixtape.desktop")
				legacyDesktopPath := filepath.Join(appsDir, "mixtape-desktop.desktop")
				hubDesktopPath := filepath.Join(appsDir, "Mixtape.desktop")
				canonIconPath := filepath.Join(iconsDir, "mixtape.png")
				legacyIconPath := filepath.Join(iconsDir, "mixtape-desktop.png")

				if !caseInsensitive {
					for path, body := range map[string]string{
						canonDesktopPath:  canonicalDesktop,
						legacyDesktopPath: legacyDesktop,
						hubDesktopPath:    tc.hubBody,
						canonIconPath:     "PNG-CANONICAL",
						legacyIconPath:    "PNG-LEGACY",
					} {
						if err := os.WriteFile(path, []byte(body), 0o644); err != nil { // #nosec G306
							t.Fatal(err)
						}
					}

					cleanupLegacyLinuxDesktopEntries(xdgData)

					if _, err := os.Lstat(canonDesktopPath); err != nil {
						t.Fatalf("canonical mixtape.desktop should be preserved: %v", err)
					}
					if _, err := os.Lstat(canonIconPath); err != nil {
						t.Fatalf("canonical mixtape.png should be preserved: %v", err)
					}
					for _, removed := range []string{legacyDesktopPath, hubDesktopPath, legacyIconPath} {
						if _, err := os.Lstat(removed); !errors.Is(err, os.ErrNotExist) {
							t.Fatalf("expected %s to be removed, lstat err=%v", removed, err)
						}
					}
					return
				}

				// Case-insensitive filesystem (e.g. macOS APFS):
				// 1. Legacy mixtape-desktop.desktop and mixtape-desktop.png are removed alongside canonical files.
				for path, body := range map[string]string{
					canonDesktopPath:  canonicalDesktop,
					legacyDesktopPath: legacyDesktop,
					canonIconPath:     "PNG-CANONICAL",
					legacyIconPath:    "PNG-LEGACY",
				} {
					if err := os.WriteFile(path, []byte(body), 0o644); err != nil { // #nosec G306
						t.Fatal(err)
					}
				}
				cleanupLegacyLinuxDesktopEntries(xdgData)
				if _, err := os.Lstat(canonDesktopPath); err != nil {
					t.Fatalf("canonical mixtape.desktop should be preserved: %v", err)
				}
				if _, err := os.Lstat(canonIconPath); err != nil {
					t.Fatalf("canonical mixtape.png should be preserved: %v", err)
				}
				for _, removed := range []string{legacyDesktopPath, legacyIconPath} {
					if _, err := os.Lstat(removed); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("expected %s to be removed, lstat err=%v", removed, err)
					}
				}

				// 2. Separate sub-dir without mixtape.desktop: Hub-generated Mixtape.desktop is removed.
				hubOnlyXdg := t.TempDir()
				hubOnlyApps := filepath.Join(hubOnlyXdg, "applications")
				if err := os.MkdirAll(hubOnlyApps, 0o755); err != nil { // #nosec G301
					t.Fatal(err)
				}
				hubOnlyDesktop := filepath.Join(hubOnlyApps, "Mixtape.desktop")
				if err := os.WriteFile(hubOnlyDesktop, []byte(tc.hubBody), 0o644); err != nil { // #nosec G306
					t.Fatal(err)
				}
				cleanupLegacyLinuxDesktopEntries(hubOnlyXdg)
				if _, err := os.Lstat(hubOnlyDesktop); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("expected Hub-generated %s to be removed, lstat err=%v", hubOnlyDesktop, err)
				}

				// 3. When mixtape.desktop exists on a case-insensitive FS, os.SameFile preserves it even if content matches Hub entry.
				sameFileXdg := t.TempDir()
				sameFileApps := filepath.Join(sameFileXdg, "applications")
				if err := os.MkdirAll(sameFileApps, 0o755); err != nil { // #nosec G301
					t.Fatal(err)
				}
				sameFileCanon := filepath.Join(sameFileApps, "mixtape.desktop")
				if err := os.WriteFile(sameFileCanon, []byte(tc.hubBody), 0o644); err != nil { // #nosec G306
					t.Fatal(err)
				}
				cleanupLegacyLinuxDesktopEntries(sameFileXdg)
				if _, err := os.Lstat(sameFileCanon); err != nil {
					t.Fatalf("canonical mixtape.desktop must be preserved via os.SameFile on case-insensitive FS: %v", err)
				}
			})
		}
	})

	t.Run("preserves canonical files when legacy candidate resolves to the same inode", func(t *testing.T) {
		xdgData := t.TempDir()
		appsDir := filepath.Join(xdgData, "applications")
		iconsDir := filepath.Join(xdgData, "icons", "hicolor", "512x512", "apps")
		if err := os.MkdirAll(appsDir, 0o755); err != nil { // #nosec G301
			t.Fatal(err)
		}
		if err := os.MkdirAll(iconsDir, 0o755); err != nil { // #nosec G301
			t.Fatal(err)
		}

		canonDesktopPath := filepath.Join(appsDir, "mixtape.desktop")
		if err := os.WriteFile(canonDesktopPath, []byte(hubWebappOmarchy), 0o644); err != nil { // #nosec G306
			t.Fatal(err)
		}
		if !isCaseInsensitiveDir(t, xdgData) {
			if err := os.Link(canonDesktopPath, filepath.Join(appsDir, "Mixtape.desktop")); err != nil {
				t.Fatal(err)
			}
		}
		canonIconPath := filepath.Join(iconsDir, "mixtape.png")
		if err := os.WriteFile(canonIconPath, []byte("PNG-CANONICAL"), 0o644); err != nil { // #nosec G306
			t.Fatal(err)
		}
		if err := os.Link(canonIconPath, filepath.Join(iconsDir, "mixtape-desktop.png")); err != nil {
			t.Fatal(err)
		}

		cleanupLegacyLinuxDesktopEntries(xdgData)

		if _, err := os.Lstat(canonDesktopPath); err != nil {
			t.Fatalf("canonical mixtape.desktop should be preserved when same inode: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(iconsDir, "mixtape-desktop.png")); err != nil {
			t.Fatalf("hardlinked mixtape-desktop.png should not be unlinked when same inode as mixtape.png: %v", err)
		}
	})

	t.Run("keeps legacy icon when canonical mixtape.png is absent", func(t *testing.T) {
		xdgData := t.TempDir()
		iconsDir := filepath.Join(xdgData, "icons", "hicolor", "512x512", "apps")
		if err := os.MkdirAll(iconsDir, 0o755); err != nil { // #nosec G301
			t.Fatal(err)
		}
		legacyIconPath := filepath.Join(iconsDir, "mixtape-desktop.png")
		if err := os.WriteFile(legacyIconPath, []byte("PNG-LEGACY"), 0o644); err != nil { // #nosec G306
			t.Fatal(err)
		}

		cleanupLegacyLinuxDesktopEntries(xdgData)

		if _, err := os.Lstat(legacyIconPath); err != nil {
			t.Fatalf("legacy mixtape-desktop.png must not be removed without canonical mixtape.png: %v", err)
		}
	})

	t.Run("refuses to remove symlinks even when pointing to matching files", func(t *testing.T) {
		xdgData := t.TempDir()
		appsDir := filepath.Join(xdgData, "applications")
		iconsDir := filepath.Join(xdgData, "icons", "hicolor", "512x512", "apps")
		targetsDir := filepath.Join(xdgData, "targets")
		for _, d := range []string{appsDir, iconsDir, targetsDir} {
			if err := os.MkdirAll(d, 0o755); err != nil { // #nosec G301
				t.Fatal(err)
			}
		}

		legacyTarget := filepath.Join(targetsDir, "legacy.desktop")
		hubTarget := filepath.Join(targetsDir, "hub.desktop")
		iconTarget := filepath.Join(targetsDir, "legacy.png")
		if err := os.WriteFile(legacyTarget, []byte(legacyDesktop), 0o644); err != nil { // #nosec G306
			t.Fatal(err)
		}
		if err := os.WriteFile(hubTarget, []byte(hubWebappOmarchy), 0o644); err != nil { // #nosec G306
			t.Fatal(err)
		}
		if err := os.WriteFile(iconTarget, []byte("PNG-TARGET"), 0o644); err != nil { // #nosec G306
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(iconsDir, "mixtape.png"), []byte("PNG-CANONICAL"), 0o644); err != nil { // #nosec G306
			t.Fatal(err)
		}

		legacyLink := filepath.Join(appsDir, "mixtape-desktop.desktop")
		hubLink := filepath.Join(appsDir, "Mixtape.desktop")
		iconLink := filepath.Join(iconsDir, "mixtape-desktop.png")
		if err := os.Symlink(legacyTarget, legacyLink); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(hubTarget, hubLink); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(iconTarget, iconLink); err != nil {
			t.Fatal(err)
		}

		cleanupLegacyLinuxDesktopEntries(xdgData)

		for _, link := range []string{legacyLink, hubLink, iconLink} {
			info, err := os.Lstat(link)
			if err != nil {
				t.Fatalf("symlink %s should not have been removed: %v", link, err)
			}
			if info.Mode()&os.ModeSymlink == 0 {
				t.Fatalf("%s is no longer a symlink", link)
			}
		}
	})

	t.Run("refuses to remove custom user-authored or oversized desktop entries", func(t *testing.T) {
		xdgData := t.TempDir()
		appsDir := filepath.Join(xdgData, "applications")
		if err := os.MkdirAll(appsDir, 0o755); err != nil { // #nosec G301
			t.Fatal(err)
		}

		customLegacy := filepath.Join(appsDir, "mixtape-desktop.desktop")
		customHub := filepath.Join(appsDir, "Mixtape.desktop")
		if err := os.WriteFile(customLegacy, []byte("[Desktop Entry]\nName=Mixtape\nExec=/usr/local/bin/my-custom-music-app\n"), 0o644); err != nil { // #nosec G306
			t.Fatal(err)
		}
		if err := os.WriteFile(customHub, []byte("[Desktop Entry]\nName=Mixtape\nComment=My Custom Playlist App\nExec=/usr/bin/my-player\nIcon=my-player\n"), 0o644); err != nil { // #nosec G306
			t.Fatal(err)
		}

		cleanupLegacyLinuxDesktopEntries(xdgData)

		for _, keep := range []string{customLegacy, customHub} {
			if _, err := os.Lstat(keep); err != nil {
				t.Fatalf("custom user file %s must not be removed: %v", keep, err)
			}
		}

		// Oversized (> 16 KiB) file must also be skipped without removal.
		oversized := legacyDesktop + strings.Repeat("# padding\n", 2000)
		if err := os.WriteFile(customLegacy, []byte(oversized), 0o644); err != nil { // #nosec G306
			t.Fatal(err)
		}
		cleanupLegacyLinuxDesktopEntries(xdgData)
		if _, err := os.Lstat(customLegacy); err != nil {
			t.Fatalf("oversized file %s must not be removed: %v", customLegacy, err)
		}
	})
}
