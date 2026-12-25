package hubapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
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

func TestClientsRetiredGeminiCompat(t *testing.T) {
	// 1. Legacy clients.json containing retired "gemini" / "gemini-cli" in report.harnesses
	// and report.outside must load all paired machines cleanly with retired entries stripped.
	dir := t.TempDir()
	tokA := strings.Repeat("1", 64)
	tokB := strings.Repeat("2", 64)
	legacyClientsJSON := `[
  {
    "id": "client-a",
    "machine": "laptop",
    "user": "dev",
    "token_hash": "` + sha256Hex16(tokA) + `",
    "paired": 1700000001,
    "last_seen": 1700000100,
    "report": {
      "release": 5,
      "at": 1700000100,
      "harnesses": [
        {
          "kind": "claude-code",
          "present": true,
          "skills_from_mixtape": 3,
          "skills_outside": 0,
          "broken": 0,
          "instructions": "linked",
          "hooks_managed": 1
        },
        {
          "kind": "gemini",
          "present": true,
          "skills_from_mixtape": 2,
          "skills_outside": 1,
          "broken": 0,
          "instructions": "linked",
          "hooks_managed": 1,
          "hooks_outside": [{"event": "BeforeTool", "command": "echo old", "config": "~/.gemini/settings.json"}],
          "mcp_outside": [{"name": "legacy-mcp", "file": "~/.gemini/settings.json", "shown": "legacy-mcp"}]
        },
        {
          "kind": "gemini-cli",
          "present": true,
          "skills_from_mixtape": 0,
          "skills_outside": 0,
          "broken": 0,
          "instructions": "missing"
        },
        {
          "kind": "antigravity",
          "present": true,
          "skills_from_mixtape": 4,
          "skills_outside": 0,
          "broken": 0,
          "instructions": "linked",
          "hooks_managed": 2
        }
      ],
      "problems": [],
      "outside": [
        {
          "name": "gemini-only-skill",
          "path": "~/.gemini/skills/gemini-only-skill",
          "kind": "folder",
          "agents": ["gemini"]
        },
        {
          "name": "shared-skill",
          "path": "~/.agents/skills/shared-skill",
          "kind": "folder",
          "agents": ["codex", "gemini"]
        }
      ]
    }
  },
  {
    "id": "client-b",
    "machine": "workstation",
    "user": "dev",
    "token_hash": "` + sha256Hex16(tokB) + `",
    "paired": 1700000002,
    "last_seen": 1700000200,
    "report": null
  }
]`
	if err := os.WriteFile(filepath.Join(dir, "clients.json"), []byte(legacyClientsJSON), 0o600); err != nil {
		t.Fatal(err)
	}

	clients := OpenClients(dir)
	list := clients.List()
	if len(list) != 2 {
		t.Fatalf("OpenClients loaded %d clients, want 2", len(list))
	}
	if _, ok := clients.Authenticate(http.Header{"Authorization": []string{"Bearer " + tokA}}); !ok {
		t.Fatal("client-a token failed auth after loading legacy clients.json")
	}
	if _, ok := clients.Authenticate(http.Header{"Authorization": []string{"Bearer " + tokB}}); !ok {
		t.Fatal("client-b token failed auth after loading legacy clients.json")
	}
	repA := list[0].Report
	if repA == nil {
		t.Fatal("client-a report is nil")
	}
	var gotKinds []kernel.HarnessKind
	for _, hr := range repA.Harnesses {
		gotKinds = append(gotKinds, hr.Kind)
	}
	wantKinds := []kernel.HarnessKind{kernel.HarnessClaudeCode, kernel.HarnessAntigravity}
	if !slices.Equal(gotKinds, wantKinds) {
		t.Fatalf("loaded harnesses = %v, want %v", gotKinds, wantKinds)
	}
	if len(repA.Outside) != 1 || repA.Outside[0].Name != "shared-skill" ||
		!slices.Equal(repA.Outside[0].Agents, []kernel.HarnessKind{kernel.HarnessCodex}) {
		t.Fatalf("loaded outside skills = %+v, want only shared-skill with [codex]", repA.Outside)
	}

	// 2. POST /api/report with retired "gemini" returns 2xx (204) and strips "gemini" from persisted state.
	hub := newTestHub(t, PasskeyOnlyAccess())
	paired, err := hub.state.Writer.Clients.Pair("older-client", "dev", "")
	if err != nil {
		t.Fatalf("Pair: %v", err)
	}
	legacyReportBody := `{
  "release": 3,
  "at": 1700000500,
  "harnesses": [
    {"kind": "codex", "present": true, "skills_from_mixtape": 1, "skills_outside": 0, "broken": 0, "instructions": "linked"},
    {"kind": "gemini", "present": true, "skills_from_mixtape": 1, "skills_outside": 0, "broken": 0, "instructions": "linked", "hooks_outside": [{"event": "BeforeTool", "command": "echo hi", "config": "~/.gemini/settings.json"}]},
    {"kind": "antigravity", "present": true, "skills_from_mixtape": 2, "skills_outside": 0, "broken": 0, "instructions": "linked"}
  ],
  "problems": [],
  "outside": [
    {"name": "only-gem", "path": "~/.gemini/skills/only-gem", "kind": "folder", "agents": ["gemini"]},
    {"name": "both-sk", "path": "~/.agents/skills/both-sk", "kind": "folder", "agents": ["codex", "gemini"]}
  ]
}`
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/report", strings.NewReader(legacyReportBody))
	req.Header.Set("Authorization", "Bearer "+paired.Token)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	hub.handler.ServeHTTP(rec, req)
	if rec.Code < 200 || rec.Code >= 300 {
		t.Fatalf("POST /api/report with retired gemini status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var persisted Client
	for _, cl := range hub.state.Writer.Clients.List() {
		if cl.ID == paired.ID {
			persisted = cl
			break
		}
	}
	if persisted.Report == nil {
		t.Fatal("expected persisted report after POST /api/report")
	}
	var gotPostedKinds []kernel.HarnessKind
	for _, hr := range persisted.Report.Harnesses {
		gotPostedKinds = append(gotPostedKinds, hr.Kind)
	}
	wantPostedKinds := []kernel.HarnessKind{kernel.HarnessCodex, kernel.HarnessAntigravity}
	if !slices.Equal(gotPostedKinds, wantPostedKinds) {
		t.Fatalf("persisted harnesses = %v, want %v", gotPostedKinds, wantPostedKinds)
	}
	if len(persisted.Report.Outside) != 1 || persisted.Report.Outside[0].Name != "both-sk" ||
		!slices.Equal(persisted.Report.Outside[0].Agents, []kernel.HarnessKind{kernel.HarnessCodex}) {
		t.Fatalf("persisted outside = %+v, want only both-sk with [codex]", persisted.Report.Outside)
	}
	diskClients, err := os.ReadFile(filepath.Join(hub.stateDir, "clients.json")) // #nosec G304 -- temp test dir
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(diskClients), `"gemini"`) {
		t.Fatalf("clients.json still contains retired gemini after report: %s", string(diskClients))
	}

	// 3. Truly unknown harness names like "vim" must still be rejected with 400.
	unknownBody := `{"release": 3, "at": 1700000501, "harnesses": [{"kind": "vim", "present": true}], "problems": []}`
	badReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/report", strings.NewReader(unknownBody))
	badReq.Header.Set("Authorization", "Bearer "+paired.Token)
	badReq.Header.Set("Content-Type", "application/json")
	badRec := httptest.NewRecorder()
	hub.handler.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/report with unknown harness vim status = %d, want 400", badRec.Code)
	}
}

func TestRetiredSubagentsRollingUpgradeCompat(t *testing.T) {
	// 1. Legacy settings.json with "subagents": true loads cleanly and strips "subagents" on next save,
	//    and PATCH /api/admin/settings with legacy "subagents": false succeeds and strips it from disk.
	hub := newTestHub(t, PasskeyOnlyAccess())
	settingsPath := filepath.Join(hub.stateDir, "settings.json")
	if err := os.WriteFile(settingsPath, []byte(`{"push_after_save":true,"cookies":false,"subagents":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	reloaded, err := OpenWriter("https://hub.example", hub.stateDir, 15*time.Minute)
	if err != nil {
		t.Fatalf("OpenWriter with legacy settings.json: %v", err)
	}
	if !reloaded.Settings().PushAfterSave || reloaded.Settings().Cookies {
		t.Fatalf("unexpected reloaded settings: %+v", reloaded.Settings())
	}
	if err = reloaded.SaveSettings(reloaded.Settings()); err != nil {
		t.Fatalf("SaveSettings: %v", err)
	}
	rawSettings, err := os.ReadFile(settingsPath) // #nosec G304 -- temp test dir
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawSettings), "subagents") {
		t.Fatalf("settings.json still contains retired subagents after save: %s", string(rawSettings))
	}

	patchReq := httptest.NewRequestWithContext(t.Context(), http.MethodPatch, "/api/admin/settings",
		strings.NewReader(`{"subagents":true,"push_after_save":true}`))
	patchReq.Header.Set("Authorization", "Bearer "+hub.cliToken)
	patchReq.Header.Set("Content-Type", "application/json")
	patchRec := httptest.NewRecorder()
	hub.handler.ServeHTTP(patchRec, patchReq)
	if patchRec.Code != http.StatusOK {
		t.Fatalf("PATCH /api/admin/settings with legacy subagents status = %d, body = %s", patchRec.Code, patchRec.Body.String())
	}
	if strings.Contains(patchRec.Body.String(), "subagents") {
		t.Fatalf("PATCH /api/admin/settings response leaked retired subagents: %s", patchRec.Body.String())
	}
	rawSettings, err = os.ReadFile(settingsPath) // #nosec G304 -- temp test dir
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawSettings), "subagents") {
		t.Fatalf("settings.json still contains retired subagents after PATCH: %s", string(rawSettings))
	}

	// 2. Legacy clients.json containing agents_from_mixtape and subagents_outside loads cleanly,
	//    and live POST /api/report with those fields returns 2xx and strips them from disk.
	clientsDir := t.TempDir()
	tok := strings.Repeat("3", 64)
	legacyClients := `[
  {
    "id": "client-sub",
    "machine": "workstation",
    "user": "dev",
    "token_hash": "` + sha256Hex16(tok) + `",
    "paired": 1700000001,
    "last_seen": 1700000100,
    "report": {
      "release": 8,
      "at": 1700000100,
      "harnesses": [
        {
          "kind": "claude-code",
          "present": true,
          "skills_from_mixtape": 4,
          "skills_outside": 0,
          "broken": 0,
          "instructions": "linked",
          "hooks_managed": 1,
          "agents_from_mixtape": 2,
          "subagents_outside": [
            {"key": "subagent:~/.claude/agents/reviewer.md", "name": "reviewer", "shown": "~/.claude/agents/reviewer.md"}
          ]
        }
      ],
      "problems": []
    }
  }
]`
	if err = os.WriteFile(filepath.Join(clientsDir, "clients.json"), []byte(legacyClients), 0o600); err != nil {
		t.Fatal(err)
	}
	openedClients := OpenClients(clientsDir)
	if len(openedClients.List()) != 1 || openedClients.List()[0].Report == nil || len(openedClients.List()[0].Report.Harnesses) != 1 {
		t.Fatalf("OpenClients failed to load legacy clients.json: %+v", openedClients.List())
	}

	paired, err := hub.state.Writer.Clients.Pair("older-box", "dev", "")
	if err != nil {
		t.Fatalf("Pair: %v", err)
	}
	legacyReport := `{
  "release": 9,
  "at": 1700000600,
  "harnesses": [
    {
      "kind": "claude-code",
      "present": true,
      "skills_from_mixtape": 2,
      "skills_outside": 0,
      "broken": 0,
      "instructions": "linked",
      "agents_from_mixtape": 3,
      "subagents_outside": [{"key": "subagent:~/.claude/agents/a.md", "name": "a", "shown": "~/.claude/agents/a.md"}]
    }
  ],
  "problems": []
}`
	repReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/report", strings.NewReader(legacyReport))
	repReq.Header.Set("Authorization", "Bearer "+paired.Token)
	repReq.Header.Set("Content-Type", "application/json")
	repRec := httptest.NewRecorder()
	hub.handler.ServeHTTP(repRec, repReq)
	if repRec.Code < 200 || repRec.Code >= 300 {
		t.Fatalf("POST /api/report with legacy subagent fields status = %d, body = %s", repRec.Code, repRec.Body.String())
	}
	diskClients, err := os.ReadFile(filepath.Join(hub.stateDir, "clients.json")) // #nosec G304 -- temp test dir
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(diskClients), "subagents_outside") || strings.Contains(string(diskClients), "agents_from_mixtape") {
		t.Fatalf("clients.json still contains retired subagent fields after report: %s", string(diskClients))
	}

	// 3. OpenProposals skips legacy "kind":"subagent" entries on boot without dropping valid proposals,
	//    while live POST /api/proposals rejects "kind":"subagent" with 400.
	propDir := t.TempDir()
	legacyProposals := `[
  {
    "id": "p-legacy-sub",
    "client_id": "client-1",
    "machine": "laptop",
    "user": "dev",
    "received_at": 1700000001,
    "state": "waiting",
    "proposal": {
      "key": "0123456789abcdef0123456789abcdef",
      "kind": "subagent",
      "name": "reviewer",
      "found": "~/.claude/agents/reviewer.md",
      "files": [{"path": "reviewer.md", "content": "aGk=", "executable": false}]
    }
  },
  {
    "id": "p-valid-note",
    "client_id": "client-1",
    "machine": "laptop",
    "user": "dev",
    "received_at": 1700000002,
    "state": "waiting",
    "proposal": {
      "key": "fedcba9876543210fedcba9876543210",
      "kind": "note",
      "name": "valid-note",
      "found": "~/.claude/projects/-tmp-x/memory/valid-note.md",
      "files": [{"path": "valid-note.md", "content": "IyBOb3RlCg==", "executable": false}]
    }
  }
]`
	if err := os.WriteFile(filepath.Join(propDir, ProposalsFile), []byte(legacyProposals), 0o600); err != nil {
		t.Fatal(err)
	}
	openedProps := OpenProposals(propDir)
	waiting := openedProps.Waiting()
	if len(waiting) != 1 || waiting[0].ID != "p-valid-note" {
		t.Fatalf("OpenProposals waiting = %+v, want only p-valid-note", waiting)
	}

	badPropBody := `{
  "key": "0123456789abcdef0123456789abcdef",
  "kind": "subagent",
  "name": "reviewer",
  "found": "~/.claude/agents/reviewer.md",
  "files": [{"path": "reviewer.md", "content": "aGk=", "executable": false}]
}`
	propReq := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/proposals", strings.NewReader(badPropBody))
	propReq.Header.Set("Authorization", "Bearer "+paired.Token)
	propReq.Header.Set("Content-Type", "application/json")
	propRec := httptest.NewRecorder()
	hub.handler.ServeHTTP(propRec, propReq)
	if propRec.Code != http.StatusBadRequest {
		t.Fatalf("POST /api/proposals with retired kind subagent status = %d, want 400 (body=%s)", propRec.Code, propRec.Body.String())
	}
}
