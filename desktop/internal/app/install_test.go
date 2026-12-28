//go:build unix

package app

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
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/desktop/internal/updater"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
)

func testInstallAppendSSHStr(dst, data []byte) []byte {
	dst = binary.BigEndian.AppendUint32(dst, uint32(len(data))) // #nosec G115 -- small fixed test buffers
	return append(dst, data...)
}

func testInstallGenReleaseKey(t *testing.T, id string) (ed25519.PrivateKey, mcrypto.PublicReleaseKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate ed25519 key: %v", err)
	}
	var raw [mcrypto.Ed25519PublicKeyLen]byte
	copy(raw[:], pub)
	return priv, mcrypto.PublicReleaseKey{ID: id, PubKey: raw}
}

func testInstallSignSums(t *testing.T, priv ed25519.PrivateKey, msg []byte) []byte {
	t.Helper()
	pub, ok := priv.Public().(ed25519.PublicKey)
	if !ok {
		t.Fatal("extract ed25519 pubkey")
	}
	digest := sha512.Sum512(msg)
	var payload []byte
	payload = append(payload, "SSHSIG"...)
	payload = testInstallAppendSSHStr(payload, []byte(mcrypto.PublicReleaseNamespace))
	payload = testInstallAppendSSHStr(payload, nil)
	payload = testInstallAppendSSHStr(payload, []byte("sha512"))
	payload = testInstallAppendSSHStr(payload, digest[:])

	rawSig := ed25519.Sign(priv, payload)

	var pubBlob []byte
	pubBlob = testInstallAppendSSHStr(pubBlob, []byte("ssh-ed25519"))
	pubBlob = testInstallAppendSSHStr(pubBlob, pub)

	var sigBlob []byte
	sigBlob = testInstallAppendSSHStr(sigBlob, []byte("ssh-ed25519"))
	sigBlob = testInstallAppendSSHStr(sigBlob, rawSig)

	var blob []byte
	blob = append(blob, "SSHSIG"...)
	blob = binary.BigEndian.AppendUint32(blob, 1)
	blob = testInstallAppendSSHStr(blob, pubBlob)
	blob = testInstallAppendSSHStr(blob, []byte(mcrypto.PublicReleaseNamespace))
	blob = testInstallAppendSSHStr(blob, nil)
	blob = testInstallAppendSSHStr(blob, []byte("sha512"))
	blob = testInstallAppendSSHStr(blob, sigBlob)

	return pem.EncodeToMemory(&pem.Block{Type: "SSH SIGNATURE", Bytes: blob})
}

func TestInstallMxtpFromGitHubPublicReleaseSignatureVerification(t *testing.T) {
	target, err := ThisMxtpTarget()
	if err != nil {
		t.Skipf("unsupported target: %v", err)
	}
	assetName := "mxtp-" + target

	primaryPriv, primaryKey := testInstallGenReleaseKey(t, "primary-2026")
	backupPriv, backupKey := testInstallGenReleaseKey(t, "backup-2026")
	untrustedPriv, _ := testInstallGenReleaseKey(t, "attacker")
	trustedKeys := []mcrypto.PublicReleaseKey{primaryKey, backupKey}

	mxtpBin := []byte("#!/bin/sh\necho 'mxtp 0.2.3'\n")
	sumArr := sha256.Sum256(mxtpBin)
	goodSHA := hex.EncodeToString(sumArr[:])

	validSums := fmt.Sprintf("# mixtape-release: v0.2.3\n%s  %s\n", goodSHA, assetName)
	wrongTagSums := fmt.Sprintf("# mixtape-release: v0.1.0\n%s  %s\n", goodSHA, assetName)
	badBinHashSums := fmt.Sprintf("# mixtape-release: v0.2.3\n%s  %s\n", strings.Repeat("0", 64), assetName)
	malformedSums := fmt.Sprintf("# mixtape-release: v0.2.3\n%s  %s\nbad-line\n", goodSHA, assetName)
	duplicateSums := fmt.Sprintf("# mixtape-release: v0.2.3\n%s  %s\n%s  %s\n", goodSHA, assetName, goodSHA, assetName)

	cases := []struct {
		name           string
		sums           string
		sig            []byte
		missingSig     bool
		useDefaultKeys bool
		wantErr        error
		wantSubstr     string
		expectBinFetch bool
	}{
		{
			name:           "valid_primary_key",
			sums:           validSums,
			sig:            testInstallSignSums(t, primaryPriv, []byte(validSums)),
			expectBinFetch: true,
		},
		{
			name:           "valid_backup_key",
			sums:           validSums,
			sig:            testInstallSignSums(t, backupPriv, []byte(validSums)),
			expectBinFetch: true,
		},
		{
			name:       "missing_sig_fails_closed",
			sums:       validSums,
			missingSig: true,
			wantSubstr: "SHA256SUMS.sig",
		},
		{
			name:       "tampered_sums_fails_closed",
			sums:       validSums + "# tampered\n",
			sig:        testInstallSignSums(t, primaryPriv, []byte(validSums)),
			wantErr:    mcrypto.ErrReleaseSigInvalid,
			wantSubstr: "invalid or SHA256SUMS was modified",
		},
		{
			name:       "wrong_release_tag_fails_closed",
			sums:       wrongTagSums,
			sig:        testInstallSignSums(t, primaryPriv, []byte(wrongTagSums)),
			wantErr:    mcrypto.ErrReleaseSigTagMismatch,
			wantSubstr: "does not match expected release v0.2.3",
		},
		{
			name:       "untrusted_key_fails_closed",
			sums:       validSums,
			sig:        testInstallSignSums(t, untrustedPriv, []byte(validSums)),
			wantErr:    mcrypto.ErrReleaseSigUntrustedKey,
			wantSubstr: "not signed by a trusted Mixtape release key",
		},
		{
			name:           "default_embedded_keys_reject_untrusted",
			sums:           validSums,
			sig:            testInstallSignSums(t, untrustedPriv, []byte(validSums)),
			useDefaultKeys: true,
			wantErr:        mcrypto.ErrReleaseSigUntrustedKey,
			wantSubstr:     "not signed by a trusted Mixtape release key",
		},
		{
			name:           "bad_binary_checksum_fails_closed",
			sums:           badBinHashSums,
			sig:            testInstallSignSums(t, primaryPriv, []byte(badBinHashSums)),
			wantSubstr:     "sha-256 verification failed",
			expectBinFetch: true,
		},
		{
			name:       "malformed_sums_line_fails_closed",
			sums:       malformedSums,
			sig:        testInstallSignSums(t, primaryPriv, []byte(malformedSums)),
			wantSubstr: "malformed line",
		},
		{
			name:       "duplicate_sums_entry_fails_closed",
			sums:       duplicateSums,
			sig:        testInstallSignSums(t, primaryPriv, []byte(duplicateSums)),
			wantSubstr: "duplicate SHA256SUMS entry",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			binFetched := atomic.Bool{}

			tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/releases/latest":
					http.Redirect(w, r, "/releases/tag/v0.2.3", http.StatusFound)
				case "/releases/tag/v0.2.3":
					w.WriteHeader(http.StatusOK)
				case "/releases/download/v0.2.3/SHA256SUMS":
					if _, wErr := w.Write([]byte(tc.sums)); wErr != nil {
						t.Errorf("write SHA256SUMS: %v", wErr)
					}
				case "/releases/download/v0.2.3/SHA256SUMS.sig":
					if tc.missingSig {
						http.NotFound(w, r)
						return
					}
					if _, wErr := w.Write(tc.sig); wErr != nil {
						t.Errorf("write SHA256SUMS.sig: %v", wErr)
					}
				case "/releases/download/v0.2.3/" + assetName:
					binFetched.Store(true)
					if _, wErr := w.Write(mxtpBin); wErr != nil {
						t.Errorf("write binary: %v", wErr)
					}
				default:
					http.NotFound(w, r)
				}
			}))
			defer tlsSrv.Close()

			var verifyFn updater.VerifyReleaseFunc
			if !tc.useDefaultKeys {
				verifyFn = func(sumsBytes, sigBytes []byte, expectedTag string) (string, error) {
					return mcrypto.VerifyPublicReleaseWithKeys(sumsBytes, sigBytes, expectedTag, trustedKeys, time.Now())
				}
			}

			out, instErr := installMxtpFromGitHubWith(
				context.Background(),
				home,
				tlsSrv.Client().Transport,
				tlsSrv.URL+"/releases/latest",
				verifyFn,
			)
			destPath := filepath.Join(home, ".local", "bin", "mxtp")

			if tc.wantErr == nil && tc.wantSubstr == "" {
				if instErr != nil {
					t.Fatalf("installMxtpFromGitHubWith unexpected error: %v", instErr)
				}
				if out.Path != destPath || out.SHA256 != goodSHA || !out.ChecksumVerified {
					t.Fatalf("unexpected InstallOutcome: %+v", out)
				}
				got, rErr := os.ReadFile(destPath) // #nosec G304
				if rErr != nil || !bytes.Equal(got, mxtpBin) {
					t.Fatalf("installed binary mismatch: got %q (err=%v)", got, rErr)
				}
				return
			}

			if instErr == nil {
				t.Fatalf("expected error, got nil")
			}
			if tc.wantErr != nil && !errors.Is(instErr, tc.wantErr) {
				t.Fatalf("err = %v, want errors.Is(%v)", instErr, tc.wantErr)
			}
			if tc.wantSubstr != "" && !strings.Contains(instErr.Error(), tc.wantSubstr) {
				t.Fatalf("err %q missing expected phrase %q", instErr.Error(), tc.wantSubstr)
			}
			if !tc.expectBinFetch && binFetched.Load() {
				t.Fatal("mxtp binary must NEVER be downloaded when signature or manifest validation fails")
			}
			if _, statErr := os.Lstat(destPath); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("mxtp should not be installed on failure (statErr=%v)", statErr)
			}
		})
	}
}
