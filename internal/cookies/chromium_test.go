//go:build unix

package cookies

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/crypto"
)

const (
	// PBKDF2-HMAC-SHA1("peanuts", "saltysalt", 1, 16)
	peanutsKeyHex = "fd621fe5a2b402539dfa147ca9272778"
	// PBKDF2-HMAC-SHA1("fake-keychain-password-0001", "saltysalt", 1003, 16)
	macKeyHex = "76988fb38b15370c803f0d035072ec09"
	//nolint:gosec // G101: synthetic test vector matching crates/mixtape-client/tests/suite/cookies_chromium.rs.
	macPassword = "fake-keychain-password-0001"
	// "linux-v10-value-not-real" under the peanuts key.
	linuxV10Hex = "047d398e93a0363126b93b0ce566647bf5a056af0d38252aa82bd2c48a39bf5a"
	// "mac-v10-value-not-real" under the macOS key.
	macV10Hex = "038e3abeeed161c01525cdb345988fb6181779831441d1ae33eb241671ba82a4"
	// SHA-256(".example.com") || "v24-value-not-real" under the peanuts key.
	v24Hex = "1bb654833fa6f8a731528db92d657dc37c87544a81ba7875d0681273543b4e4f9ed06fec0f29b079ec3d647b475d94382d63e10cfb1f7055ed98efdacef0ea05"
)

func mustUnhex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatalf("DecodeString(%q): %v", s, err)
	}
	return b
}

func makeV10Blob(t *testing.T, ctHex string) []byte {
	t.Helper()
	out := append([]byte("v10"), mustUnhex(t, ctHex)...)
	return out
}

func TestKeysDeriveAsChromiumDerivesThem(t *testing.T) {
	pwLinux := crypto.NewSecretBytes([]byte("peanuts"))
	defer pwLinux.Zero()
	linuxKey := DeriveChromiumKey(pwLinux, 1)
	defer linuxKey.Zero()
	if got := hex.EncodeToString(linuxKey.Bytes()); got != peanutsKeyHex {
		t.Fatalf("linux key = %s, want %s", got, peanutsKeyHex)
	}

	pwMac := crypto.NewSecretBytes([]byte(macPassword))
	defer pwMac.Zero()
	macKey := DeriveChromiumKey(pwMac, 1003)
	defer macKey.Zero()
	if got := hex.EncodeToString(macKey.Bytes()); got != macKeyHex {
		t.Fatalf("mac key = %s, want %s", got, macKeyHex)
	}
}

func TestLinuxV10DecryptsWithPeanuts(t *testing.T) {
	pw := crypto.NewSecretBytes([]byte("peanuts"))
	defer pw.Zero()
	key := DeriveChromiumKey(pw, 1)
	defer key.Zero()

	plain, ok := DecryptChromiumValue(key, mustUnhex(t, linuxV10Hex))
	if !ok {
		t.Fatal("expected decryption to succeed")
	}
	if string(plain.Bytes()) != "linux-v10-value-not-real" {
		t.Fatalf("got %q", string(plain.Bytes()))
	}
	plain.Zero()

	keys := NewKeys(BrowserChrome, OSLinux)
	defer keys.Zero()
	kind, plain2 := Plaintext(context.Background(), keys, makeV10Blob(t, linuxV10Hex), ".example.com", 23)
	if kind != KindV10 || plain2 == nil || string(plain2.Bytes()) != "linux-v10-value-not-real" {
		t.Fatalf("Plaintext failed: kind=%v plain=%v", kind, plain2 != nil)
	}
	plain2.Zero()

	wrongPW := crypto.NewSecretBytes([]byte("not-peanuts"))
	defer wrongPW.Zero()
	wrongKey := DeriveChromiumKey(wrongPW, 1)
	defer wrongKey.Zero()
	if wp, okW := DecryptChromiumValue(wrongKey, mustUnhex(t, linuxV10Hex)); okW {
		if string(wp.Bytes()) == "linux-v10-value-not-real" {
			t.Fatal("wrong key should not produce valid plaintext")
		}
		wp.Zero()
	}

	if _, okShort := DecryptChromiumValue(key, mustUnhex(t, linuxV10Hex[:30])); okShort {
		t.Fatal("non-block-aligned ciphertext must fail")
	}
}

func TestMacOSV10DecryptsWithKeychainPassword(t *testing.T) {
	pw := crypto.NewSecretBytes([]byte(macPassword))
	defer pw.Zero()
	key := DeriveChromiumKey(pw, 1003)
	defer key.Zero()

	keys := FixedKeys(OSMacOS, key, nil)
	defer keys.Zero()
	kind, plain := Plaintext(context.Background(), keys, makeV10Blob(t, macV10Hex), "example.com", 0)
	if kind.Label(OSMacOS) != "keychain" {
		t.Fatalf("label=%q, want keychain", kind.Label(OSMacOS))
	}
	if plain == nil || string(plain.Bytes()) != "mac-v10-value-not-real" {
		t.Fatalf("unexpected mac plaintext")
	}
	plain.Zero()

	noKeys := FixedKeys(OSMacOS, nil, nil)
	defer noKeys.Zero()
	if _, p := Plaintext(context.Background(), noKeys, makeV10Blob(t, macV10Hex), "example.com", 0); p != nil {
		p.Zero()
		t.Fatal("expected nil without keychain key")
	}
}

func TestVersion24ValuesStartWithHostDigest(t *testing.T) {
	keys := NewKeys(BrowserChrome, OSLinux)
	defer keys.Zero()

	_, plain := Plaintext(context.Background(), keys, makeV10Blob(t, v24Hex), ".example.com", 24)
	if plain == nil || string(plain.Bytes()) != "v24-value-not-real" {
		t.Fatalf("expected stripped v24 plaintext, got %v", plain != nil)
	}
	plain.Zero()

	if _, bad := Plaintext(context.Background(), keys, makeV10Blob(t, v24Hex), ".evil.example", 24); bad != nil {
		bad.Zero()
		t.Fatal("wrong host digest must be refused")
	}

	_, v23 := Plaintext(context.Background(), keys, makeV10Blob(t, v24Hex), ".example.com", 23)
	if v23 == nil || v23.Len() != 32+len("v24-value-not-real") {
		t.Fatalf("v23 must keep leading 32 bytes")
	}
	v23.Zero()
}

func TestChromiumStoreReadWhole(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "Cookies")
	row := func(host, top, name, value, encHex string, same int) string {
		return fmt.Sprintf(
			"INSERT INTO cookies VALUES (13300000000000000, '%s', '%s', '%s', '%s', X'%s', '/', 13411699200000000, 1, 1, 13300000000000000, 1, 1, 1, %d, 2, 443, 13300000000000000, 0, 0);",
			host, top, name, value, encHex, same,
		)
	}
	v24BlobHex := hex.EncodeToString(makeV10Blob(t, v24Hex))
	sql := strings.Join([]string{
		"CREATE TABLE meta(key LONGVARCHAR NOT NULL UNIQUE PRIMARY KEY, value LONGVARCHAR);",
		"INSERT INTO meta VALUES ('version', '24'), ('last_compatible_version', '24');",
		"CREATE TABLE cookies(creation_utc INTEGER NOT NULL, host_key TEXT NOT NULL, top_frame_site_key TEXT NOT NULL, name TEXT NOT NULL, value TEXT NOT NULL, encrypted_value BLOB NOT NULL, path TEXT NOT NULL, expires_utc INTEGER NOT NULL, is_secure INTEGER NOT NULL, is_httponly INTEGER NOT NULL, last_access_utc INTEGER NOT NULL, has_expires INTEGER NOT NULL, is_persistent INTEGER NOT NULL, priority INTEGER NOT NULL, samesite INTEGER NOT NULL, source_scheme INTEGER NOT NULL, source_port INTEGER NOT NULL, last_update_utc INTEGER NOT NULL, source_type INTEGER NOT NULL, has_cross_site_ancestor INTEGER NOT NULL, UNIQUE (host_key, top_frame_site_key, name, path, source_scheme, source_port));",
		row(".example.com", "", "sid", "", v24BlobHex, 1),
		row("plain.example.com", "", "plain", "plain-value-not-real", "", -1),
		row(".example.com", "https://other.example", "partitioned", "", v24BlobHex, 0),
		row(".example.com", "", "v11", "", "763131aabbccddeeff00112233445566", 2),
		row("evil.example", "", "moved", "", v24BlobHex, 2),
		row(".google.com", "", "__Secure-1PSIDTS", "bound-value-not-real", "", 0),
	}, "\n")
	runSQLite3(t, dbPath, sql)

	pw := crypto.NewSecretBytes([]byte("peanuts"))
	defer pw.Zero()
	v10Key := DeriveChromiumKey(pw, 1)
	defer v10Key.Zero()
	keys := FixedKeys(OSLinux, v10Key, nil)
	defer keys.Zero()

	h, err := ReadChromium(context.Background(), dbPath, keys)
	if err != nil {
		t.Fatalf("ReadChromium: %v", err)
	}
	defer h.Zero()

	if h.Schema != 24 || h.Skipped != 1 || h.Undecryptable != 2 {
		t.Fatalf("schema=%d skipped=%d undecryptable=%d", h.Schema, h.Skipped, h.Undecryptable)
	}
	var names []string
	for _, c := range h.Cookies {
		names = append(names, c.Meta.Key.Name)
	}
	if !slices.Equal(names, []string{"sid", "plain", "__Secure-1PSIDTS"}) {
		t.Fatalf("names=%v", names)
	}
	sid := h.Cookies[0]
	if string(sid.Value.Bytes()) != "v24-value-not-real" ||
		sid.Meta.Key.Domain != "example.com" ||
		sid.Meta.HostOnly || !sid.Meta.Secure || !sid.Meta.HTTPOnly ||
		sid.Meta.SameSite != SameSiteLax ||
		sid.Meta.Expires == nil || *sid.Meta.Expires != 1_767_225_600 ||
		sid.Meta.SourceScheme != SourceSchemeSecure {
		t.Fatalf("unexpected sid: %+v", sid.Meta)
	}
	plain := h.Cookies[1]
	if !plain.Meta.HostOnly || plain.Meta.SameSite != SameSiteUnspecified || string(plain.Value.Bytes()) != "plain-value-not-real" {
		t.Fatalf("unexpected plain cookie: %+v", plain.Meta)
	}
	if !h.Cookies[2].Meta.BoundHint {
		t.Fatal("Google __Secure-1PSIDTS must have BoundHint=true")
	}
	if got := KindsLabel(h.Kinds, OSLinux); got != "plain 2, v10 2, v11 keyring 1" {
		t.Fatalf("KindsLabel=%q", got)
	}
}

func TestChromiumReadMatchingSkipsNonAllowlistedBeforeDecryption(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "Cookies")
	sql := `
CREATE TABLE meta (key LONGVARCHAR NOT NULL UNIQUE PRIMARY KEY, value LONGVARCHAR);
INSERT INTO meta VALUES ('version', '24');
CREATE TABLE cookies (host_key TEXT, top_frame_site_key TEXT, name TEXT, value TEXT, encrypted_value BLOB, path TEXT, expires_utc INTEGER, has_expires INTEGER, is_secure INTEGER, is_httponly INTEGER, samesite INTEGER);
INSERT INTO cookies VALUES ('.github.com', '', 'sid', 'ok', X'', '/', 13411699200000000, 1, 1, 1, 1);
INSERT INTO cookies VALUES ('.private-bank.example', '', 'vault', '', X'76313100112233445566778899aabbccddeeff', '/', 13411699200000000, 1, 1, 1, 1);`
	runSQLite3(t, dbPath, sql)

	keys := FixedKeys(OSLinux, nil, nil)
	defer keys.Zero()
	h, err := ReadChromiumMatching(context.Background(), dbPath, keys, func(d string) bool { return d == "github.com" })
	if err != nil {
		t.Fatalf("ReadChromiumMatching: %v", err)
	}
	defer h.Zero()

	if len(h.Cookies) != 1 || h.Cookies[0].Meta.Key.Domain != "github.com" {
		t.Fatalf("unexpected cookies: %d", len(h.Cookies))
	}
	if h.Undecryptable != 0 {
		t.Fatalf("non-allowlisted encrypted row was decrypted: undecryptable=%d", h.Undecryptable)
	}
	if _, hasV11 := h.Kinds[KindV11]; hasV11 {
		t.Fatal("non-allowlisted v11 row should not appear in kinds")
	}
	if h.Skipped != 1 || h.Cookies[0].Meta.SourceScheme != SourceSchemeUnspecified {
		t.Fatalf("skipped=%d sourceScheme=%v", h.Skipped, h.Cookies[0].Meta.SourceScheme)
	}
}

func TestChromiumReadsSourceSchemeColumn(t *testing.T) {
	tmp := t.TempDir()
	dbPath := filepath.Join(tmp, "Cookies")
	sql := `
CREATE TABLE meta (key LONGVARCHAR NOT NULL UNIQUE PRIMARY KEY, value LONGVARCHAR);
INSERT INTO meta VALUES ('version', '24');
CREATE TABLE cookies (host_key TEXT, top_frame_site_key TEXT, name TEXT, value TEXT, encrypted_value BLOB, path TEXT, expires_utc INTEGER, has_expires INTEGER, is_secure INTEGER, is_httponly INTEGER, samesite INTEGER, source_scheme INTEGER);
INSERT INTO cookies VALUES ('.google.com', '', 'SID', 'v1', X'', '/', 13411699200000000, 1, 0, 0, -1, 2);
INSERT INTO cookies VALUES ('plain.example', '', 'http_id', 'v2', X'', '/', 13411699200000000, 1, 0, 0, -1, 1);
INSERT INTO cookies VALUES ('legacy.example', '', 'old', 'v3', X'', '/', 13411699200000000, 1, 0, 0, -1, 0);`
	runSQLite3(t, dbPath, sql)

	keys := FixedKeys(OSLinux, nil, nil)
	defer keys.Zero()
	h, err := ReadChromium(context.Background(), dbPath, keys)
	if err != nil {
		t.Fatalf("ReadChromium: %v", err)
	}
	defer h.Zero()

	if len(h.Cookies) != 3 {
		t.Fatalf("got %d cookies, want 3", len(h.Cookies))
	}
	byName := make(map[string]SourceScheme)
	for _, c := range h.Cookies {
		byName[c.Meta.Key.Name] = c.Meta.SourceScheme
	}
	if byName["SID"] != SourceSchemeSecure || byName["http_id"] != SourceSchemeNonSecure || byName["old"] != SourceSchemeUnspecified {
		t.Fatalf("unexpected source schemes: %+v", byName)
	}
}

func TestKeyringCommandOutcomesAndArdiaFallback(t *testing.T) {
	ctx := context.Background()
	if res := secretFromCommand(ctx, "false"); res.kind != toolEmptyOrFailed {
		t.Fatalf("false: got %v, want toolEmptyOrFailed", res.kind)
	}
	if res := secretFromCommand(ctx, "true"); res.kind != toolEmptyOrFailed {
		t.Fatalf("true: got %v, want toolEmptyOrFailed", res.kind)
	}
	res := secretFromCommand(ctx, "printf", "not-a-real-password\n")
	if res.kind != toolFound || res.secret == nil || string(res.secret.Bytes()) != "not-a-real-password" {
		t.Fatalf("printf failed: kind=%v", res.kind)
	}
	res.secret.Zero()

	if missing := secretFromCommand(ctx, "/nonexistent/tool"); missing.kind != toolNotInstalled {
		t.Fatalf("missing tool: got %v, want toolNotInstalled", missing.kind)
	}

	kr, ok := BrowserKeyring(BrowserArdia)
	if !ok {
		t.Fatal("Ardia must have Chromium keyring")
	}
	if !slices.Equal(kr.LinuxApps, []string{"ardia", "chromium"}) {
		t.Fatalf("Ardia linux apps=%v", kr.LinuxApps)
	}
	if kr.MacOS[0] != [2]string{"Ardia Safe Storage", "Ardia"} || kr.MacOS[1] != [2]string{"Chromium Safe Storage", "Chromium"} {
		t.Fatalf("Ardia macOS keyring=%v", kr.MacOS)
	}
	if kr.KWallet[0] != [2]string{"Ardia Keys", "Ardia Safe Storage"} || kr.KWallet[1] != [2]string{"Chromium Keys", "Chromium Safe Storage"} {
		t.Fatalf("Ardia kwallet=%v", kr.KWallet)
	}
}

func touchFile(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
}

func TestDiscoverProfilesAndBinaryCookies(t *testing.T) {
	home := t.TempDir()
	ffRoot := filepath.Join(home, ".mozilla/firefox")
	touchFile(t, filepath.Join(ffRoot, "abc.default-release/cookies.sqlite"))
	touchFile(t, filepath.Join(ffRoot, "xyz.work/cookies.sqlite"))
	if err := os.MkdirAll(filepath.Join(ffRoot, "nothing.here"), 0o700); err != nil {
		t.Fatal(err)
	}
	ini := "[Install4F96D1932A9F858E]\nDefault=abc.default-release\nLocked=1\n\n[Profile1]\nName=work\nIsRelative=1\nPath=xyz.work\n\n[Profile0]\nName=default-release\nIsRelative=1\nPath=abc.default-release\n\n[Profile2]\nName=empty\nIsRelative=1\nPath=nothing.here\nDefault=1\n"
	if err := os.WriteFile(filepath.Join(ffRoot, "profiles.ini"), []byte(ini), 0o600); err != nil {
		t.Fatal(err)
	}
	found := ProfilesOf(home, BrowserFirefox, OSLinux)
	if len(found) != 2 || found[0].Name != "work" || found[1].Name != "default-release" || !found[1].Default || found[0].Default {
		t.Fatalf("unexpected firefox profiles: %+v", found)
	}
	picked, err := SelectProfiles(home, OSLinux, []string{"firefox"}, nil)
	if err != nil || len(picked) != 1 || picked[0].Name != "default-release" {
		t.Fatalf("select firefox: %+v err=%v", picked, err)
	}
	picked, err = SelectProfiles(home, OSLinux, []string{"firefox:work"}, nil)
	if err != nil || len(picked) == 0 || picked[0].Spec() != "firefox:work" {
		t.Fatalf("select firefox:work: %+v err=%v", picked, err)
	}
	if _, err = SelectProfiles(home, OSLinux, []string{"firefox:nope"}, nil); err == nil {
		t.Fatal("expected error for unknown profile")
	}
	if _, err = SelectProfiles(home, OSLinux, []string{"netscape"}, nil); err == nil {
		t.Fatal("expected error for unknown browser")
	}
	if !slices.Equal(InstalledBrowsers(home, OSLinux), []Browser{BrowserFirefox}) {
		t.Fatalf("installed=%v", InstalledBrowsers(home, OSLinux))
	}

	// Chromium profiles via Local State (with ../escape filtered out).
	braveRoot := filepath.Join(home, "Library/Application Support/BraveSoftware/Brave-Browser")
	touchFile(t, filepath.Join(braveRoot, "Default/Network/Cookies"))
	touchFile(t, filepath.Join(braveRoot, "Profile 1/Cookies"))
	if err = os.WriteFile(filepath.Join(braveRoot, "Local State"), []byte(`{"profile":{"info_cache":{"Default":{},"Profile 1":{},"../escape":{}}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	braveFound := ProfilesOf(home, BrowserBrave, OSMacOS)
	if len(braveFound) != 2 {
		t.Fatalf("brave profiles=%+v", braveFound)
	}
	if len(ProfilesOf(home, BrowserBrave, OSLinux)) != 0 {
		t.Fatal("Linux should not see macOS Brave path")
	}

	// Every Chromium browser has a keyring entry.
	for _, b := range AllBrowsers {
		_, hasKR := BrowserKeyring(b)
		if hasKR != (b.Family() == BrowserFamilyChromium) {
			t.Fatalf("BrowserKeyring(%s)=%v mismatch family %s", b, hasKR, b.Family())
		}
	}
}

func buildTestBinaryCookies(records [][3]string) []byte {
	var page []byte
	page = append(page, 0x00, 0x00, 0x01, 0x00)
	var nb [4]byte
	//nolint:gosec // G115: small test slice length.
	binary.LittleEndian.PutUint32(nb[:], uint32(len(records)))
	page = append(page, nb[:]...)

	headerSize := 8 + len(records)*4 + 4
	var cookiesBuf []byte
	var offsets []uint32
	for _, rec := range records {
		domain, name, value := rec[0], rec[1], rec[2]
		//nolint:gosec // G115: small test buffer offset.
		offsets = append(offsets, uint32(headerSize+len(cookiesBuf)))
		urlOff := uint32(48)
		//nolint:gosec // G115: small test string lengths.
		nameOff := urlOff + uint32(len(domain)) + 1
		//nolint:gosec // G115: small test string lengths.
		pathOff := nameOff + uint32(len(name)) + 1
		valOff := pathOff + 2
		//nolint:gosec // G115: small test string lengths.
		size := valOff + uint32(len(value)) + 1

		var r []byte
		put := func(v uint32) {
			var b [4]byte
			binary.LittleEndian.PutUint32(b[:], v)
			r = append(r, b[:]...)
		}
		put(size)
		put(0)
		put(0)
		put(0)
		put(urlOff)
		put(nameOff)
		put(pathOff)
		put(valOff)
		r = append(r, make([]byte, 16)...)
		r = append(r, domain...)
		r = append(r, 0)
		r = append(r, name...)
		r = append(r, 0)
		r = append(r, '/', 0)
		r = append(r, value...)
		r = append(r, 0)
		cookiesBuf = append(cookiesBuf, r...)
	}
	for _, off := range offsets {
		var b [4]byte
		binary.LittleEndian.PutUint32(b[:], off)
		page = append(page, b[:]...)
	}
	page = append(page, 0, 0, 0, 0)
	page = append(page, cookiesBuf...)

	var out []byte
	out = append(out, "cook"...)
	var b4 [4]byte
	binary.BigEndian.PutUint32(b4[:], 1)
	out = append(out, b4[:]...)
	//nolint:gosec // G115: small test page size.
	binary.BigEndian.PutUint32(b4[:], uint32(len(page)))
	out = append(out, b4[:]...)
	out = append(out, page...)
	return out
}

func TestDiscoverDomainsZeroDecryptionAndRefusesSymlinks(t *testing.T) {
	home := t.TempDir()

	// 1. Chromium DB with encrypted v11 blobs (no keyring!), sensitive/blocked/partitioned/localhost rows.
	chromeDir := filepath.Join(home, ".config/google-chrome/Default/Network")
	if err := os.MkdirAll(chromeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	chromeSQL := `
CREATE TABLE cookies (host_key TEXT, top_frame_site_key TEXT, name TEXT, value TEXT, encrypted_value BLOB, path TEXT);
INSERT INTO cookies VALUES ('.github.com', '', 'sid', '', X'763131deadbeefcafebabe0011223344', '/');
INSERT INTO cookies VALUES ('api.github.com', '', 'api', '', X'76313100112233445566778899aabbcc', '/');
INSERT INTO cookies VALUES ('www.linear.app', '', 'lin', '', X'76313100112233445566778899aabbcc', '/');
INSERT INTO cookies VALUES ('.chase.com', '', 'bnk', '', X'76313100112233445566778899aabbcc', '/');
INSERT INTO cookies VALUES ('.1password.com', '', 'pw', '', X'76313100112233445566778899aabbcc', '/');
INSERT INTO cookies VALUES ('.blocked-by-hub.example', '', 'x', '', X'76313100112233445566778899aabbcc', '/');
INSERT INTO cookies VALUES ('partitioned.example', 'https://other.example', 'p', '', X'76313100112233445566778899aabbcc', '/');
INSERT INTO cookies VALUES ('localhost', '', 'l', 'v', X'', '/');
INSERT INTO cookies VALUES ('127.0.0.1', '', 'i', 'v', X'', '/');`
	runSQLite3(t, filepath.Join(chromeDir, "Cookies"), chromeSQL)

	// 2. Firefox DB.
	ffRoot := filepath.Join(home, ".mozilla/firefox")
	ffProf := filepath.Join(ffRoot, "abc.default-release")
	if err := os.MkdirAll(ffProf, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ffRoot, "profiles.ini"), []byte("[Profile0]\nName=default-release\nIsRelative=1\nPath=abc.default-release\nDefault=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ffSQL := `
CREATE TABLE moz_cookies (originAttributes TEXT, name TEXT, value TEXT, host TEXT, path TEXT);
INSERT INTO moz_cookies VALUES ('', 'sid', 'secret-plain-value', '.github.com', '/');
INSERT INTO moz_cookies VALUES ('', 'tok', 'another-secret', 'www.notion.so', '/');
INSERT INTO moz_cookies VALUES ('^userContextId=1', 'c', 'x', 'container.example', '/');
INSERT INTO moz_cookies VALUES ('', 'b', 'x', 'private-bank.example', '/');`
	runSQLite3(t, filepath.Join(ffProf, "cookies.sqlite"), ffSQL)

	// 3. Symlinked Brave DB pointing outside must be refused.
	outside := t.TempDir()
	outsideDB := filepath.Join(outside, "Cookies")
	runSQLite3(t, outsideDB, "CREATE TABLE cookies (host_key TEXT, top_frame_site_key TEXT, name TEXT, value TEXT, encrypted_value BLOB); INSERT INTO cookies VALUES ('symlink-escaped.example', '', 's', 'v', X'');")
	braveDir := filepath.Join(home, ".config/BraveSoftware/Brave-Browser/Default/Network")
	if err := os.MkdirAll(braveDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideDB, filepath.Join(braveDir, "Cookies")); err != nil {
		t.Fatal(err)
	}

	discovered := DiscoverDomains(home, OSLinux, []string{"blocked-by-hub.example"})
	got := make(map[string][]Browser)
	for _, d := range discovered {
		got[d.Domain] = d.Browsers
	}
	if len(got) != 3 {
		t.Fatalf("expected 3 discovered domains, got %+v", got)
	}
	if !slices.Equal(got["github.com"], []Browser{BrowserFirefox, BrowserChrome}) ||
		!slices.Equal(got["linear.app"], []Browser{BrowserChrome}) ||
		!slices.Equal(got["notion.so"], []Browser{BrowserFirefox}) {
		t.Fatalf("unexpected discovered map: %+v", got)
	}

	// 4. Safari .binarycookies domain-only parsing on macOS.
	safariPath := filepath.Join(home, "Library/Cookies/Cookies.binarycookies")
	if err := os.MkdirAll(filepath.Dir(safariPath), 0o700); err != nil {
		t.Fatal(err)
	}
	bc := buildTestBinaryCookies([][3]string{
		{".reddit.com", "sid", "secret-safari-val"},
		{".chase.com", "bnk", "secret-bank-val"},
	})
	if err := os.WriteFile(safariPath, bc, 0o600); err != nil {
		t.Fatal(err)
	}
	macDiscovered := DiscoverDomains(home, OSMacOS, nil)
	if len(macDiscovered) != 1 || macDiscovered[0].Domain != "reddit.com" || !slices.Equal(macDiscovered[0].Browsers, []Browser{BrowserSafari}) {
		t.Fatalf("unexpected macOS Safari discovery: %+v", macDiscovered)
	}
}

func TestDomainNormalizationValidationPolicyAndWireShapes(t *testing.T) {
	okDomains := [][2]string{
		{".GitHub.com", "github.com"},
		{"github.com", "github.com"},
		{"a-b.example.co.uk", "a-b.example.co.uk"},
		{"xn--bcher-kva.example", "xn--bcher-kva.example"},
		{"intranet", "intranet"},
		{"1password.com", "1password.com"},
	}
	for _, tc := range okDomains {
		got, err := NormalizeDomain(tc[0])
		if err != nil || got != tc[1] {
			t.Fatalf("NormalizeDomain(%q) = (%q, %v), want %q", tc[0], got, err, tc[1])
		}
	}
	for _, ip := range []string{"127.0.0.1", "10.0.0.8", ".192.168.1.1", "127.1", "[::1]", "::1", "fe80::1", "localhost", "app.localhost"} {
		if _, err := NormalizeDomain(ip); !errors.Is(err, ErrIPLiteral) {
			t.Fatalf("NormalizeDomain(%q) err=%v, want ErrIPLiteral", ip, err)
		}
	}
	for _, bad := range []string{"", ".", "..github.com", "github..com", "github.com.", "-github.com", "github-.com", "git hub.com", "git_hub.com", "bücher.example", "github.com/path"} {
		if _, err := NormalizeDomain(bad); !errors.Is(err, ErrBadDomain) {
			t.Fatalf("NormalizeDomain(%q) err=%v, want ErrBadDomain", bad, err)
		}
	}

	// Policy decision order & allowlist observation rules.
	hardHosts := []string{"hub.example.ts.net"}
	hardNames := []string{HubCookie}
	p := Policy{
		Mode: ModeAllowlist,
		Rules: []Rule{
			{Pattern: "google.com", Verdict: VerdictKeep},
			{Pattern: "ads.google.com", Verdict: VerdictRevoke},
		},
		Revoked: []CookieKey{{Domain: "google.com", Name: "NID", Path: "/"}},
	}
	if p.Decides(CookieKey{Domain: "mail.google.com", Name: "SID", Path: "/"}, hardHosts, hardNames) != VerdictKeep {
		t.Fatal("expected mail.google.com/SID keep")
	}
	if p.Decides(CookieKey{Domain: "x.ads.google.com", Name: "s", Path: "/"}, hardHosts, hardNames) != VerdictRevoke {
		t.Fatal("expected ads.google.com revoke")
	}
	if p.Decides(CookieKey{Domain: "google.com", Name: "NID", Path: "/"}, hardHosts, hardNames) != VerdictRevoke {
		t.Fatal("expected single revoked cookie NID revoke")
	}
	if p.Decides(CookieKey{Domain: "google.com", Name: "__host-MIXTAPE", Path: "/"}, hardHosts, hardNames) != VerdictRevoke {
		t.Fatal("expected hard-blocked cookie name revoke")
	}

	// Legacy CookieMeta JSON without source_scheme defaults to SourceSchemeUnspecified.
	legacyJSON := `{"domain":"google.com","name":"SID","path":"/","host_only":false,"secure":false,"http_only":false,"same_site":"unspecified","expires":2000000000,"bound_hint":false}`
	var m CookieMeta
	if err := json.Unmarshal([]byte(legacyJSON), &m); err != nil {
		t.Fatalf("Unmarshal legacy CookieMeta: %v", err)
	}
	if m.SourceScheme != SourceSchemeUnspecified {
		t.Fatalf("SourceScheme=%q, want unspecified", m.SourceScheme)
	}

	// Tombstone wire shapes.
	rawAll, err := json.Marshal(Tombstone{Kind: TombstoneAll})
	if err != nil || string(rawAll) != `"all"` {
		t.Fatalf("TombstoneAll JSON = %s, err=%v", rawAll, err)
	}
	var backAll Tombstone
	if err = json.Unmarshal(rawAll, &backAll); err != nil || backAll.Kind != TombstoneAll {
		t.Fatalf("Unmarshal TombstoneAll: %+v err=%v", backAll, err)
	}

	// Discovered domain sanitization (including secret-shaped rejections).
	for _, rejected := range []string{
		"127.0.0.1", "localhost", "printer.local", "hub.example.ts.net",
		"chase.com", "1password.com", "irs.gov", "service.gov.uk",
		"private-bank.example", "sk-ant-api03-secretvalue12345678901234567890.com",
		"ghp_1234567890abcdefghijklmnopqrstuvwxyz.com",
	} {
		if got, ok := NormalizeDiscoveredCookieDomain(rejected); ok {
			t.Fatalf("NormalizeDiscoveredCookieDomain(%q) unexpectedly accepted %q", rejected, got)
		}
	}
}
