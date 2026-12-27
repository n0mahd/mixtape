//go:build unix

package signer

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/n0mahd/mixtape/internal/safefs"
)

var recoveryCodeFormatRE = regexp.MustCompile(`^[0-9A-HJKMNP-TV-Z]{5}-[0-9A-HJKMNP-TV-Z]{5}-[0-9A-HJKMNP-TV-Z]{5}-[0-9A-HJKMNP-TV-Z]{5}-[0-9A-HJKMNP-TV-Z]{6}$`)

func TestRecoveryCodeFormatAndNormalization(t *testing.T) {
	// Bijection / bit-packing boundary checks for 128-bit encoding.
	zeros := encodeRecoveryCode128(make([]byte, RecoveryCodeEntropyBytes))
	if string(zeros) != strings.Repeat("0", recoveryCodeChars) {
		t.Fatalf("encode(0x00*16) = %q, want 26 zeros", string(zeros))
	}
	ones := encodeRecoveryCode128(bytes.Repeat([]byte{0xff}, RecoveryCodeEntropyBytes))
	// 128 ones -> 25 * 'Z' (11111) + final 3 bits '111' shifted left by 2 = '11100' (28 -> 'W')
	if string(ones) != strings.Repeat("Z", 25)+"W" {
		t.Fatalf("encode(0xff*16) = %q, want 25*Z + W", string(ones))
	}
	if bytes.Equal(zeros, ones) {
		t.Fatal("distinct 128-bit inputs collided")
	}

	// Normalization: lowercase, spaces, tabs, newlines, missing/extra hyphens, I/L->1, O->0.
	base := "01234-56789-ABCDE-FGHJK-MNPQRS"
	canon, ok := NormalizeRecoveryCode([]byte(base))
	if !ok {
		t.Fatalf("NormalizeRecoveryCode(%q) failed", base)
	}
	wantCanon := "0123456789ABCDEFGHJKMNPQRS"
	if string(canon) != wantCanon {
		t.Fatalf("NormalizeRecoveryCode(%q) = %q, want %q", base, string(canon), wantCanon)
	}

	variants := []string{
		strings.ToLower(base),
		"  o1234 56789\tabcde\nfghjk-mnpqrs  ",
		"O123456789ABCDEFGHJKMNPQRS",
		"0i234-56789-abcde-fghjk-mnpqrs",
		"0l234-56789-abcde-fghjk-mnpqrs",
		"0L234--56789--ABCDE--FGHJK--MNPQRS",
		"0I234 56789 ABCDE FGHJK MNPQRS",
	}
	for _, v := range variants {
		got, ok := NormalizeRecoveryCode([]byte(v))
		if !ok {
			t.Errorf("NormalizeRecoveryCode(%q) = false, want true", v)
			continue
		}
		if string(got) != wantCanon {
			t.Errorf("NormalizeRecoveryCode(%q) = %q, want %q", v, string(got), wantCanon)
		}
		clear(got)
	}

	invalids := []string{
		"",
		"   ---  ",
		"01234-56789-ABCDE-FGHJK-MNPQR",   // 25 chars (too short)
		"01234-56789-ABCDE-FGHJK-MNPQRST", // 27 chars (too long)
		"01234-56789-ABCDE-FGHJK-MNPQRU",  // 'U' is excluded from Crockford Base32
		"01234-56789-ABCDE-FGHJK-MNPQR!",  // invalid punctuation
		"01234-56789-ABCDE-FGHJK-MNPQRé",  // non-ASCII
		strings.Repeat("0", 300),          // oversized
	}
	for _, bad := range invalids {
		if got, ok := NormalizeRecoveryCode([]byte(bad)); ok || got != nil {
			t.Errorf("NormalizeRecoveryCode(%q) = (%q, %v), want (nil, false)", bad, string(got), ok)
		}
	}
}

func TestGenerateStatusRedeemReplaceAndRevoke(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")

	// Unconfigured state: Status returns empty, Redeem returns (false, nil) without creating stateDir.
	st, err := RecoveryCodeStatus(stateDir)
	if err != nil {
		t.Fatalf("RecoveryCodeStatus(missing): %v", err)
	}
	if st.Configured || st.Remaining != 0 || st.Total != 0 || st.CreatedAt != 0 {
		t.Fatalf("unexpected initial status: %+v", st)
	}
	badCandidate := []byte("01234-56789-ABCDE-FGHJK-MNPQRS")
	redeemed, err := RedeemRecoveryCode(stateDir, badCandidate)
	if err != nil || redeemed {
		t.Fatalf("RedeemRecoveryCode(missing) = (%v, %v), want (false, nil)", redeemed, err)
	}
	assertBufferZeroed(t, badCandidate, "unconfigured candidate")
	if _, statErr := os.Lstat(stateDir); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("RedeemRecoveryCode on missing stateDir should not create stateDir, statErr=%v", statErr)
	}

	// Generate 6 recovery codes.
	codes, err := GenerateRecoveryCodes(stateDir)
	if err != nil {
		t.Fatalf("GenerateRecoveryCodes: %v", err)
	}
	defer WipeRecoveryCodes(codes)

	if len(codes) != RecoveryCodeCount {
		t.Fatalf("len(codes) = %d, want %d", len(codes), RecoveryCodeCount)
	}
	seen := make(map[string]struct{}, len(codes))
	for i, c := range codes {
		s := string(c)
		if !recoveryCodeFormatRE.MatchString(s) {
			t.Errorf("code[%d] = %q does not match expected Crockford format", i, s)
		}
		if _, dup := seen[s]; dup {
			t.Errorf("duplicate generated recovery code: %q", s)
		}
		seen[s] = struct{}{}
	}

	// Verify file mode (0600), dir mode (0700), schema, and zero plaintext on disk.
	dirInfo, err := os.Lstat(stateDir)
	if err != nil {
		t.Fatalf("Lstat(stateDir): %v", err)
	}
	if perm := dirInfo.Mode().Perm(); perm != 0o700 {
		t.Fatalf("stateDir perm = %04o, want 0700", perm)
	}
	filePath := filepath.Join(stateDir, RecoveryCodesFile)
	fileInfo, err := os.Lstat(filePath)
	if err != nil {
		t.Fatalf("Lstat(recovery-codes.json): %v", err)
	}
	if perm := fileInfo.Mode().Perm(); perm != 0o600 {
		t.Fatalf("recovery-codes.json perm = %04o, want 0600", perm)
	}

	rawDisk, err := os.ReadFile(filePath) // #nosec G304 -- test reads temp stateDir file
	if err != nil {
		t.Fatalf("ReadFile(recovery-codes.json): %v", err)
	}
	for i, c := range codes {
		if bytes.Contains(rawDisk, c) {
			t.Fatalf("plaintext formatted code[%d] leaked onto disk", i)
		}
		canon, ok := NormalizeRecoveryCode(c)
		if !ok {
			t.Fatalf("NormalizeRecoveryCode(code[%d]) failed", i)
		}
		if bytes.Contains(rawDisk, canon) {
			clear(canon)
			t.Fatalf("plaintext canonical code[%d] leaked onto disk", i)
		}
		clear(canon)
	}

	var stored recoveryFile
	if uErr := json.Unmarshal(rawDisk, &stored); uErr != nil {
		t.Fatalf("unmarshal recovery-codes.json: %v", uErr)
	}
	if stored.CreatedAt == 0 || len(stored.Codes) != RecoveryCodeCount {
		t.Fatalf("unexpected stored file metadata: created_at=%d len=%d", stored.CreatedAt, len(stored.Codes))
	}
	salts := make(map[string]struct{}, len(stored.Codes))
	for i, entry := range stored.Codes {
		if len(entry.ID) != recoveryIDBytes*2 || len(entry.Salt) != recoverySaltBytes*2 || len(entry.Hash) != 64 || entry.UsedAt != nil {
			t.Fatalf("unexpected stored entry[%d]: %+v", i, entry)
		}
		if _, dup := salts[entry.Salt]; dup {
			t.Fatalf("duplicate per-code salt at index %d", i)
		}
		salts[entry.Salt] = struct{}{}
	}

	// Status reports 6 of 6 remaining.
	st, err = RecoveryCodeStatus(stateDir)
	if err != nil {
		t.Fatalf("RecoveryCodeStatus: %v", err)
	}
	if !st.Configured || st.Remaining != 6 || st.Total != 6 || st.CreatedAt == 0 {
		t.Fatalf("unexpected status after generate: %+v", st)
	}

	// Redeem code[0] in lowercase with spaces and lookalike swaps ('0'->'o', '1'->'l').
	mangled := strings.ToLower(strings.ReplaceAll(string(codes[0]), "-", " "))
	mangled = strings.ReplaceAll(mangled, "0", "o")
	mangled = strings.ReplaceAll(mangled, "1", "l")
	cand := []byte("  " + mangled + "\n")
	redeemed, err = RedeemRecoveryCode(stateDir, cand)
	if err != nil || !redeemed {
		t.Fatalf("RedeemRecoveryCode(code[0] mangled) = (%v, %v), want (true, nil)", redeemed, err)
	}
	assertBufferZeroed(t, cand, "redeemed candidate")

	// Status decrements to 5 of 6.
	st, err = RecoveryCodeStatus(stateDir)
	if err != nil {
		t.Fatalf("RecoveryCodeStatus after 1 redeem: %v", err)
	}
	if !st.Configured || st.Remaining != 5 || st.Total != 6 {
		t.Fatalf("status after 1 redeem = %+v, want remaining=5 total=6", st)
	}

	// Replaying code[0] returns (false, nil) — identical to wrong code.
	replay := append([]byte(nil), codes[0]...)
	redeemed, err = RedeemRecoveryCode(stateDir, replay)
	if err != nil || redeemed {
		t.Fatalf("RedeemRecoveryCode(replay) = (%v, %v), want (false, nil)", redeemed, err)
	}
	assertBufferZeroed(t, replay, "replayed candidate")

	// Wrong code returns (false, nil).
	wrong := []byte("00000-00000-00000-00000-000000")
	redeemed, err = RedeemRecoveryCode(stateDir, wrong)
	if err != nil || redeemed {
		t.Fatalf("RedeemRecoveryCode(wrong) = (%v, %v), want (false, nil)", redeemed, err)
	}
	assertBufferZeroed(t, wrong, "wrong candidate")

	// Regenerating replaces previous set atomically (old unused code[1] no longer works).
	oldUnused := append([]byte(nil), codes[1]...)
	codes2, err := GenerateRecoveryCodes(stateDir)
	if err != nil {
		t.Fatalf("GenerateRecoveryCodes(2): %v", err)
	}
	defer WipeRecoveryCodes(codes2)

	redeemed, err = RedeemRecoveryCode(stateDir, oldUnused)
	if err != nil || redeemed {
		t.Fatalf("old unused code should fail after regenerate: (%v, %v)", redeemed, err)
	}
	st, err = RecoveryCodeStatus(stateDir)
	if err != nil {
		t.Fatalf("RecoveryCodeStatus after regenerate: %v", err)
	}
	if !st.Configured || st.Remaining != 6 || st.Total != 6 {
		t.Fatalf("status after regenerate = %+v, want 6/6", st)
	}

	// RevokeAll removes recovery-codes.json and invalidates new codes.
	if err = RevokeAllRecoveryCodes(stateDir); err != nil {
		t.Fatalf("RevokeAllRecoveryCodes: %v", err)
	}
	if _, statErr := os.Lstat(filePath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected recovery-codes.json removed, statErr=%v", statErr)
	}
	st, err = RecoveryCodeStatus(stateDir)
	if err != nil || st.Configured || st.Remaining != 0 || st.Total != 0 {
		t.Fatalf("status after revoke = (%+v, %v), want unconfigured", st, err)
	}
	revokedCand := append([]byte(nil), codes2[0]...)
	if redeemed, rErr := RedeemRecoveryCode(stateDir, revokedCand); rErr != nil || redeemed {
		t.Fatalf("redeem after revoke = (%v, %v), want (false, nil)", redeemed, rErr)
	}
	// Idempotent second revoke.
	if err = RevokeAllRecoveryCodes(stateDir); err != nil {
		t.Fatalf("second RevokeAllRecoveryCodes: %v", err)
	}
}

func TestRedeemRecoveryCodeConcurrentSingleUse(t *testing.T) {
	stateDir := filepath.Join(t.TempDir(), "state")
	codes, err := GenerateRecoveryCodes(stateDir)
	if err != nil {
		t.Fatalf("GenerateRecoveryCodes: %v", err)
	}
	defer WipeRecoveryCodes(codes)

	const goroutines = 10
	start := make(chan struct{})
	var successes atomic.Int32
	var failures atomic.Int32
	var errCount atomic.Int32
	var wg sync.WaitGroup
	wg.Add(goroutines)

	for range goroutines {
		cand := append([]byte(nil), codes[2]...)
		go func(buf []byte) {
			defer wg.Done()
			<-start
			ok, rErr := RedeemRecoveryCode(stateDir, buf)
			if rErr != nil {
				errCount.Add(1)
				return
			}
			if ok {
				successes.Add(1)
			} else {
				failures.Add(1)
			}
		}(cand)
	}

	close(start)
	wg.Wait()

	if errCount.Load() != 0 {
		t.Fatalf("unexpected errors during concurrent redeem: %d", errCount.Load())
	}
	if successes.Load() != 1 || failures.Load() != goroutines-1 {
		t.Fatalf("concurrent redeem outcomes: successes=%d failures=%d, want 1 and %d",
			successes.Load(), failures.Load(), goroutines-1)
	}

	st, err := RecoveryCodeStatus(stateDir)
	if err != nil {
		t.Fatalf("RecoveryCodeStatus: %v", err)
	}
	if st.Remaining != RecoveryCodeCount-1 {
		t.Fatalf("remaining = %d, want %d", st.Remaining, RecoveryCodeCount-1)
	}
}

func TestRecoveryCodesSymlinkAndLoosePermissionRefusal(t *testing.T) {
	tmp := t.TempDir()

	// 1. Symlinked stateDir refused for Generate, Status, Redeem, and RevokeAll.
	realState := filepath.Join(tmp, "real-state")
	if err := os.Mkdir(realState, 0o700); err != nil {
		t.Fatalf("mkdir real-state: %v", err)
	}
	linkState := filepath.Join(tmp, "link-state")
	if err := os.Symlink(realState, linkState); err != nil {
		t.Fatalf("symlink stateDir: %v", err)
	}

	if _, err := GenerateRecoveryCodes(linkState); !errors.Is(err, safefs.ErrSymlink) {
		t.Fatalf("GenerateRecoveryCodes(symlink dir) err = %v, want safefs.ErrSymlink", err)
	}
	if _, err := RecoveryCodeStatus(linkState); !errors.Is(err, safefs.ErrSymlink) {
		t.Fatalf("RecoveryCodeStatus(symlink dir) err = %v, want safefs.ErrSymlink", err)
	}
	if _, err := RedeemRecoveryCode(linkState, []byte("01234-56789-ABCDE-FGHJK-MNPQRS")); !errors.Is(err, safefs.ErrSymlink) {
		t.Fatalf("RedeemRecoveryCode(symlink dir) err = %v, want safefs.ErrSymlink", err)
	}
	if err := RevokeAllRecoveryCodes(linkState); !errors.Is(err, safefs.ErrSymlink) {
		t.Fatalf("RevokeAllRecoveryCodes(symlink dir) err = %v, want safefs.ErrSymlink", err)
	}

	// 2. Symlinked recovery-codes.json refused for Generate, Status, Redeem, and RevokeAll.
	target := filepath.Join(tmp, "outside.json")
	if err := os.WriteFile(target, []byte(`{"created_at":1,"codes":[]}`), 0o600); err != nil {
		t.Fatalf("write target: %v", err)
	}
	linkFile := filepath.Join(realState, RecoveryCodesFile)
	if err := os.Symlink(target, linkFile); err != nil {
		t.Fatalf("symlink recovery-codes.json: %v", err)
	}

	if _, err := GenerateRecoveryCodes(realState); !errors.Is(err, safefs.ErrSymlink) {
		t.Fatalf("GenerateRecoveryCodes(symlink file) err = %v, want safefs.ErrSymlink", err)
	}
	if _, err := RecoveryCodeStatus(realState); !errors.Is(err, safefs.ErrSymlink) {
		t.Fatalf("RecoveryCodeStatus(symlink file) err = %v, want safefs.ErrSymlink", err)
	}
	if _, err := RedeemRecoveryCode(realState, []byte("01234-56789-ABCDE-FGHJK-MNPQRS")); !errors.Is(err, safefs.ErrSymlink) {
		t.Fatalf("RedeemRecoveryCode(symlink file) err = %v, want safefs.ErrSymlink", err)
	}
	if err := RevokeAllRecoveryCodes(realState); !errors.Is(err, safefs.ErrSymlink) {
		t.Fatalf("RevokeAllRecoveryCodes(symlink file) err = %v, want safefs.ErrSymlink", err)
	}

	// 3. Loose permissions (0644) on recovery-codes.json refused for Status and Redeem.
	if err := os.Remove(linkFile); err != nil {
		t.Fatalf("remove symlink: %v", err)
	}
	if err := os.WriteFile(linkFile, []byte(`{"created_at":1,"codes":[]}`), 0o644); err != nil { // #nosec G306 -- intentional insecure mode test
		t.Fatalf("write 0644 recovery-codes.json: %v", err)
	}
	if _, err := RecoveryCodeStatus(realState); !errors.Is(err, ErrInsecurePermissions) {
		t.Fatalf("RecoveryCodeStatus(0644) err = %v, want ErrInsecurePermissions", err)
	}
	if _, err := RedeemRecoveryCode(realState, []byte("01234-56789-ABCDE-FGHJK-MNPQRS")); !errors.Is(err, ErrInsecurePermissions) {
		t.Fatalf("RedeemRecoveryCode(0644) err = %v, want ErrInsecurePermissions", err)
	}
}

func assertBufferZeroed(t *testing.T, buf []byte, label string) {
	t.Helper()
	for i, b := range buf {
		if b != 0 {
			t.Fatalf("%s byte[%d] = 0x%02x, want 0x00 (buffer was not wiped)", label, i, b)
		}
	}
}
