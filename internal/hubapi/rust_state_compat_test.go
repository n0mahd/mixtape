package hubapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/internal/core/cookies"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
)

func TestClientsRust32AndLegacy64TokenHashCompat(t *testing.T) {
	dir := t.TempDir()
	rustTok := strings.Repeat("a", 64)
	legacyTok := strings.Repeat("b", 64)
	malformedTok := strings.Repeat("c", 64)

	hash32 := sha256Hex16(rustTok)
	hash64 := sha256HexString(legacyTok)
	if len(hash32) != 32 {
		t.Fatalf("sha256Hex16 len = %d, want 32", len(hash32))
	}
	if len(hash64) != 64 {
		t.Fatalf("sha256HexString len = %d, want 64", len(hash64))
	}

	malformedHash := sha256HexString(malformedTok)
	seed := []Client{
		{ID: "rust-32", Machine: "rust-box", User: "dev", TokenHash: hash32, Paired: 1700000001},
		{ID: "legacy-64", Machine: "legacy-box", User: "dev", TokenHash: hash64, Paired: 1700000002},
		{ID: "bad-empty", Machine: "bad-0", User: "dev", TokenHash: "", Paired: 1700000003},
		{ID: "bad-31", Machine: "bad-31", User: "dev", TokenHash: malformedHash[:31], Paired: 1700000004},
		{ID: "bad-33", Machine: "bad-33", User: "dev", TokenHash: malformedHash[:33], Paired: 1700000005},
		{ID: "bad-63", Machine: "bad-63", User: "dev", TokenHash: malformedHash[:63], Paired: 1700000006},
		{ID: "bad-65", Machine: "bad-65", User: "dev", TokenHash: malformedHash + "0", Paired: 1700000007},
		{ID: "bad-upper", Machine: "bad-upper", User: "dev", TokenHash: strings.ToUpper(sha256Hex16(malformedTok)), Paired: 1700000008},
	}
	raw, err := json.Marshal(seed)
	if err != nil {
		t.Fatal(err)
	}
	if wErr := os.WriteFile(filepath.Join(dir, "clients.json"), raw, 0o600); wErr != nil {
		t.Fatal(wErr)
	}

	clients := OpenClients(dir)

	// Authenticate 32-char Rust hash.
	gotRust, ok := clients.Authenticate(http.Header{"Authorization": []string{"Bearer " + rustTok}})
	if !ok || gotRust.ID != "rust-32" {
		t.Fatalf("Authenticate(32-char Rust hash) = (%+v, %v), want rust-32", gotRust, ok)
	}

	// Authenticate 64-char legacy SHA-256 hash.
	gotLegacy, ok := clients.Authenticate(http.Header{"Authorization": []string{"Bearer " + legacyTok}})
	if !ok || gotLegacy.ID != "legacy-64" {
		t.Fatalf("Authenticate(64-char legacy hash) = (%+v, %v), want legacy-64", gotLegacy, ok)
	}

	// Malformed/empty/wrong-length/uppercase stored hashes must fail closed.
	if _, ok := clients.Authenticate(http.Header{"Authorization": []string{"Bearer " + malformedTok}}); ok {
		t.Fatal("Authenticate unexpectedly matched malformed/wrong-length stored hash")
	}

	// Pair must persist a 32-char Rust-compatible token_hash and replace both 32-char and 64-char old tokens.
	pairedFromRust, err := clients.Pair("rust-box", "dev", rustTok)
	if err != nil {
		t.Fatalf("Pair replacing 32-char client: %v", err)
	}
	if _, ok := clients.Authenticate(http.Header{"Authorization": []string{"Bearer " + rustTok}}); ok {
		t.Fatal("replaced 32-char Rust token still authenticated")
	}
	if cl, ok := clients.Authenticate(http.Header{"Authorization": []string{"Bearer " + pairedFromRust.Token}}); !ok || cl.ID != pairedFromRust.ID {
		t.Fatalf("newly paired token failed auth: (%+v, %v)", cl, ok)
	}

	pairedFromLegacy, err := clients.Pair("legacy-box", "dev", legacyTok)
	if err != nil {
		t.Fatalf("Pair replacing 64-char client: %v", err)
	}
	if _, ok := clients.Authenticate(http.Header{"Authorization": []string{"Bearer " + legacyTok}}); ok {
		t.Fatal("replaced 64-char legacy token still authenticated")
	}

	diskBytes, err := os.ReadFile(filepath.Join(dir, "clients.json")) // #nosec G304 -- temp test dir
	if err != nil {
		t.Fatal(err)
	}
	var persisted []Client
	if err := json.Unmarshal(diskBytes, &persisted); err != nil {
		t.Fatal(err)
	}
	for _, cl := range persisted {
		if cl.ID == pairedFromRust.ID || cl.ID == pairedFromLegacy.ID {
			if len(cl.TokenHash) != 32 {
				t.Fatalf("newly persisted client %s has TokenHash len=%d, want 32 (Rust content_hash)", cl.ID, len(cl.TokenHash))
			}
		}
		if cl.ID == "rust-32" || cl.ID == "legacy-64" {
			t.Fatalf("replaced client %s was not removed from clients.json", cl.ID)
		}
	}
}

func TestCookieHubRustBinaryVaultRoundTripPruneAndSameOptimization(t *testing.T) {
	dir := t.TempDir()
	ch, err := OpenCookieHub(dir, "https://hub.example.test", nil)
	if err != nil {
		t.Fatalf("OpenCookieHub: %v", err)
	}

	// 1. domainVaultKey must exactly match mcrypto.CookieVaultEntryName (Rust entry_name).
	if got, want := domainVaultKey("Example.Test"), mcrypto.CookieVaultEntryName("example.test"); got != want {
		t.Fatalf("domainVaultKey = %q, want %q", got, want)
	}

	// Enable policy and roles: src pushes, snk pulls.
	if onErr := ch.On(); onErr != nil {
		t.Fatalf("On: %v", onErr)
	}
	if keepErr := ch.Keep("example.test", nil); keepErr != nil {
		t.Fatalf("Keep: %v", keepErr)
	}
	if roleErr := ch.SetRole("src", cookies.RoleSource, nil); roleErr != nil {
		t.Fatalf("SetRole src: %v", roleErr)
	}
	if roleErr := ch.SetRole("snk", cookies.RoleSink, nil); roleErr != nil {
		t.Fatalf("SetRole snk: %v", roleErr)
	}

	future := time.Now().Unix() + 3600
	pushCookies := []cookies.WireCookie{
		{
			Meta: cookies.CookieMeta{
				CookieKey: cookies.CookieKey{Domain: "example.test", Name: "sid", Path: "/"},
				Expires:   &future,
				Secure:    true,
				HTTPOnly:  true,
			},
			Value: kernel.NewSecretString("val-one"),
		},
		{
			Meta: cookies.CookieMeta{
				CookieKey: cookies.CookieKey{Domain: "example.test", Name: "prefs", Path: "/app"},
				Expires:   &future,
				Secure:    true,
			},
			Value: kernel.NewSecretString("val-two"),
		},
	}

	// 2. Push stores Rust binary "mixtape-cookies 1\n" framing under CookieVaultEntryName(domain).
	pushReq := cookies.SyncRequest{
		Protocol: cookies.Protocol,
		Consent:  cookies.Consent{Source: true},
		Cookies:  &pushCookies,
	}
	ans1, err := ch.Sync("src", true, pushReq)
	if err != nil {
		t.Fatalf("first Sync push: %v", err)
	}
	if ans1.Accepted != 2 || ans1.Dropped != 0 {
		t.Fatalf("first push accepted=%d dropped=%d, want 2/0", ans1.Accepted, ans1.Dropped)
	}

	vkey := mcrypto.CookieVaultEntryName("example.test")
	vaultFile := filepath.Join(dir, "cookies", "vault", vkey+".age")
	rawCipher1, err := os.ReadFile(vaultFile) // #nosec G304 -- temp test dir
	if err != nil {
		t.Fatalf("expected Rust-named vault file %s: %v", vaultFile, err)
	}

	// Verify decrypted bytes match mcrypto.DecodeCookieVault exact Rust binary format.
	sec, ok, err := ch.vault.Get(vkey)
	if err != nil || !ok || sec == nil {
		t.Fatalf("vault.Get(%s) = (%v, %v, %v)", vkey, sec != nil, ok, err)
	}
	if !bytes.HasPrefix(sec.Bytes(), []byte(mcrypto.CookieVaultMagic)) {
		sec.Zero()
		t.Fatalf("vault plaintext missing Rust binary magic header")
	}
	decoded, err := mcrypto.DecodeCookieVault("example.test", sec.Bytes())
	sec.Zero()
	if err != nil {
		t.Fatalf("DecodeCookieVault: %v", err)
	}
	if len(decoded) != 2 {
		zeroCookieVaultEntries(decoded)
		t.Fatalf("decoded count = %d, want 2", len(decoded))
	}
	zeroCookieVaultEntries(decoded)

	// 3. Re-pushing identical cookies hits sameSealedBundle optimization (no rewrite, no gen bump).
	genBefore := ans1.Generation
	ans2, err := ch.Sync("src", true, pushReq)
	if err != nil {
		t.Fatalf("second identical Sync push: %v", err)
	}
	if ans2.Generation != genBefore {
		t.Fatalf("identical push bumped generation from %d to %d", genBefore, ans2.Generation)
	}
	rawCipher2, err := os.ReadFile(vaultFile) // #nosec G304 -- temp test dir
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(rawCipher1, rawCipher2) {
		t.Fatal("identical push unnecessarily re-encrypted vault file")
	}

	// 4. Sink pull decodes binary vault cleanly and returns both cookie values.
	pullAns, err := ch.Sync("snk", true, cookies.SyncRequest{Protocol: cookies.Protocol, Since: 0})
	if err != nil {
		t.Fatalf("Sync pull: %v", err)
	}
	if len(pullAns.Cookies) != 2 {
		t.Fatalf("pull cookies = %d, want 2", len(pullAns.Cookies))
	}
	vals := map[string]string{}
	for _, wc := range pullAns.Cookies {
		vals[wc.Meta.Name+"@"+wc.Meta.Path] = wc.Value.Expose()
	}
	if vals["sid@/"] != "val-one" || vals["prefs@/app"] != "val-two" {
		t.Fatalf("unexpected pulled cookie values: %+v", vals)
	}

	// 5. Revoking one cookie prunes only that cookie from the binary vault entry.
	if revErr := ch.Revoke("example.test", &cookies.CookieTarget{Name: "prefs", Path: "/app"}); revErr != nil {
		t.Fatalf("Revoke single cookie: %v", revErr)
	}
	secAfterPrune, ok, err := ch.vault.Get(vkey)
	if err != nil || !ok || secAfterPrune == nil {
		t.Fatalf("vault.Get after single revoke failed: ok=%v err=%v", ok, err)
	}
	remaining, err := mcrypto.DecodeCookieVault("example.test", secAfterPrune.Bytes())
	secAfterPrune.Zero()
	if err != nil {
		t.Fatalf("DecodeCookieVault after prune: %v", err)
	}
	if len(remaining) != 1 || remaining[0].Name != "sid" || string(remaining[0].Value.Bytes()) != "val-one" {
		zeroCookieVaultEntries(remaining)
		t.Fatalf("unexpected vault entries after prune: %+v", remaining)
	}
	zeroCookieVaultEntries(remaining)

	// 6. Pruning the last remaining cookie deletes the vault file rather than writing an empty bundle.
	ch.mu.Lock()
	ch.pruneVaultEntryLocked("example.test", cookies.CookieKey{Domain: "example.test", Name: "sid", Path: "/"})
	ch.mu.Unlock()
	if _, statErr := os.Stat(vaultFile); !os.IsNotExist(statErr) {
		t.Fatalf("expected vault file %s to be deleted after pruning last cookie, statErr=%v", vaultFile, statErr)
	}

	// 7. Domain-mismatch rejection: a bundle encoded for another.test stored under example.test's key must be rejected on pull.
	wrongBundle, err := mcrypto.EncodeCookieVault("another.test", []mcrypto.CookieVaultEntry{
		{Name: "sid", Path: "/", Value: mcrypto.NewSecretBytes([]byte("wrong-domain-secret"))},
	})
	if err != nil {
		t.Fatalf("EncodeCookieVault wrong domain: %v", err)
	}
	if putErr := ch.vault.Put(vkey, wrongBundle); putErr != nil {
		wrongBundle.Zero()
		t.Fatalf("vault.Put wrong domain: %v", putErr)
	}
	wrongBundle.Zero()

	mismatchPull, err := ch.Sync("snk", true, cookies.SyncRequest{Protocol: cookies.Protocol, Since: 0})
	if err != nil {
		t.Fatalf("Sync pull on domain-mismatch vault: %v", err)
	}
	if len(mismatchPull.Cookies) != 0 {
		t.Fatalf("expected domain-mismatch vault bundle to be rejected, got %d cookies", len(mismatchPull.Cookies))
	}
}
