package client

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/safefs"
)

func mustCreateOwnerKeyAndSigner(t *testing.T, name string) (*ecdsa.PrivateKey, crypto.OwnerKey, catalog.OwnerKey) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate ecdsa key: %v", err)
	}
	pubECDH, err := priv.PublicKey.ECDH()
	if err != nil {
		t.Fatalf("ecdh pub: %v", err)
	}
	coseBytes, err := crypto.EncodeES256COSEKey(pubECDH.Bytes())
	if err != nil {
		t.Fatalf("encode cose: %v", err)
	}
	credID := crypto.EncodeBase64URL([]byte("cred-" + name))
	ck, err := crypto.OwnerKeyFromCOSE(credID, coseBytes, name)
	if err != nil {
		t.Fatalf("owner key from cose: %v", err)
	}
	catKey := catalog.OwnerKey{
		CredentialID: ck.CredentialID,
		Alg:          ck.Alg,
		PublicKey:    ck.PublicKey,
		Name:         ck.Name,
	}
	return priv, ck, catKey
}

func makeHybridDelegatedRelease(
	t *testing.T,
	priv *ecdsa.PrivateKey,
	credID string,
	origin, rpID string,
	manifest crypto.Manifest,
	now uint64,
) crypto.SignedRelease {
	t.Helper()
	hyb, err := crypto.GenerateHybridReleaseKeypair()
	if err != nil {
		t.Fatalf("generate hybrid keypair: %v", err)
	}
	defer hyb.Zero()

	alg := string(crypto.KeyAlgEd25519MLDSA87)
	del := crypto.Delegation{
		Format:            crypto.ReleaseFormat,
		Hub:               origin,
		DelegatePublicKey: hyb.PublicKeyB64URL(),
		DelegateAlg:       &alg,
		IssuedAt:          now - 10,
		Scope:             crypto.DelegationScopeFull,
	}
	delBytes, err := json.Marshal(del)
	if err != nil {
		t.Fatalf("marshal delegation: %v", err)
	}
	chal := crypto.DelegationChallenge(delBytes)
	assertion, err := crypto.SignDesktopAssertion(priv, credID, rpID, origin, chal[:], 1)
	if err != nil {
		t.Fatalf("sign delegation assertion: %v", err)
	}

	manifestBytes, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	digest := sha256.Sum256(manifestBytes)
	sigBytes, err := hyb.Sign(digest[:])
	if err != nil {
		t.Fatalf("hybrid sign: %v", err)
	}

	return crypto.SignedRelease{
		Number:   manifest.Number,
		Manifest: crypto.EncodeBase64URL(manifestBytes),
		Delegated: &crypto.DelegatedSignature{
			Delegation: crypto.SignedDelegation{
				Bytes:     crypto.JSONByteArray(delBytes),
				Signature: assertion,
			},
			Signature: crypto.EncodeBase64URL(sigBytes),
		},
	}
}

func TestFullLoopbackE2ESyncPairApplyStatusReportOutbox(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	t.Cleanup(func() {
		if rmErr := safefs.RemoveSealedAll(tmp); rmErr != nil {
			_ = rmErr
		}
	})

	// 1. Build a real Knowledge git repo on the "Hub" side with a skill, AGENTS.md, and hook.
	hubKnowledge := filepath.Join(tmp, "hub-knowledge")
	repo, err := git.InitStarter(hubKnowledge)
	if err != nil {
		t.Fatalf("init starter repo: %v", err)
	}
	skillDir := filepath.Join(hubKnowledge, "skills", "alpha-skill")
	if mkErr := os.MkdirAll(skillDir, 0o750); mkErr != nil {
		t.Fatal(mkErr)
	}
	if wErr := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: alpha-skill\ndescription: Alpha test skill\n---\n\n# Alpha\n"), 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	if wErr := os.WriteFile(filepath.Join(hubKnowledge, "AGENTS.md"), []byte("# Global Instructions\nUse Mixtape.\n"), 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	commitSHA, err := repo.CommitPaths([]string{"skills/alpha-skill/SKILL.md", "AGENTS.md"}, "Add alpha-skill and AGENTS.md", "")
	if err != nil {
		t.Fatalf("commit starter files: %v", err)
	}
	treeOID, err := repo.TreeOf(commitSHA)
	if err != nil {
		t.Fatalf("tree of commit: %v", err)
	}
	pack, err := repo.PackTree(treeOID, git.MaxPackBytes)
	if err != nil {
		t.Fatalf("pack tree: %v", err)
	}
	packBytes, err := io.ReadAll(pack)
	if closeErr := pack.Close(); closeErr != nil {
		t.Fatalf("close pack: %v", closeErr)
	}
	if err != nil {
		t.Fatalf("read pack: %v", err)
	}

	priv, cryptoOwnerKey, catOwnerKey := mustCreateOwnerKeyAndSigner(t, "test-passkey")
	const machineToken = "mxt_test_fixture_0123456789abcdef" //nolint:gosec // synthetic test fixture
	const gwToken = "atg_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	var (
		mu             sync.Mutex
		signedRel      crypto.SignedRelease
		receivedReport *catalog.Report
		receivedProps  []catalog.NewProposal
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/pair":
			var req catalog.PairRequest
			if decErr := json.NewDecoder(r.Body).Decode(&req); decErr != nil {
				http.Error(w, "bad json", http.StatusBadRequest)
				return
			}
			if req.Code != "PAIR-1234" {
				http.Error(w, "invalid code", http.StatusUnauthorized)
				return
			}
			latest := uint64(1)
			resp := catalog.PairResponse{
				ClientID:      "cli-01",
				Token:         machineToken,
				Hub:           req.Hub,
				OwnerKeys:     []catalog.OwnerKey{catOwnerKey},
				Machine:       &req.Machine,
				LatestRelease: &latest,
			}
			w.Header().Set("Content-Type", "application/json")
			if encErr := json.NewEncoder(w).Encode(resp); encErr != nil {
				_ = encErr
			}

		case r.Method == http.MethodPost && r.URL.Path == "/api/gateway/token":
			if r.Header.Get("Authorization") != "Bearer "+machineToken {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if encErr := json.NewEncoder(w).Encode(map[string]string{"token": gwToken}); encErr != nil {
				_ = encErr
			}

		case r.Method == http.MethodGet && r.URL.Path == "/api/release":
			if r.Header.Get("Authorization") != "Bearer "+machineToken {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			mu.Lock()
			rel := signedRel
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Mixtape-Latest", "1")
			if encErr := json.NewEncoder(w).Encode(rel); encErr != nil {
				_ = encErr
			}

		case r.Method == http.MethodGet && r.URL.Path == "/api/source/knowledge/"+commitSHA:
			if r.Header.Get("Authorization") != "Bearer "+machineToken {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/octet-stream")
			if _, wErr := w.Write(packBytes); wErr != nil {
				_ = wErr
			}

		case r.Method == http.MethodPost && r.URL.Path == "/api/report":
			if r.Header.Get("Authorization") != "Bearer "+machineToken {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			var rep catalog.Report
			if decErr := json.NewDecoder(r.Body).Decode(&rep); decErr != nil {
				http.Error(w, "bad report", http.StatusBadRequest)
				return
			}
			mu.Lock()
			receivedReport = &rep
			mu.Unlock()
			w.WriteHeader(http.StatusOK)

		case r.Method == http.MethodPost && r.URL.Path == "/api/proposals":
			if r.Header.Get("Authorization") != "Bearer "+machineToken {
				http.Error(w, "unauthorized", http.StatusUnauthorized)
				return
			}
			var p catalog.NewProposal
			if decErr := json.NewDecoder(r.Body).Decode(&p); decErr != nil {
				http.Error(w, "bad proposal", http.StatusBadRequest)
				return
			}
			mu.Lock()
			receivedProps = append(receivedProps, p)
			mu.Unlock()
			w.WriteHeader(http.StatusCreated)

		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	origin, rpID, err := OriginAndRP(srv.URL)
	if err != nil {
		t.Fatalf("origin and rp: %v", err)
	}
	now := NowSecs()
	manifest := crypto.Manifest{
		Format:  crypto.ReleaseFormat,
		Number:  1,
		Created: now,
		Hub:     origin,
		Sources: []crypto.Source{
			{
				ID:     crypto.SourceID{Kind: "knowledge"},
				Commit: commitSHA,
				Tree:   treeOID,
			},
		},
		OwnerKeys: []crypto.OwnerKey{cryptoOwnerKey},
	}
	mu.Lock()
	signedRel = makeHybridDelegatedRelease(t, priv, cryptoOwnerKey.CredentialID, origin, rpID, manifest, now)
	mu.Unlock()

	// 2. Prepare an isolated client HOME with Claude Code & Codex markers + a user-owned skill.
	home := filepath.Join(tmp, "home")
	if mkErr := os.MkdirAll(filepath.Join(home, ".claude", "skills", "user-own"), 0o750); mkErr != nil {
		t.Fatal(mkErr)
	}
	if wErr := os.WriteFile(filepath.Join(home, ".claude", "skills", "user-own", "SKILL.md"), []byte("---\nname: user-own\ndescription: Kept user skill\n---\n"), 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	if mkErr := os.MkdirAll(filepath.Join(home, ".codex"), 0o750); mkErr != nil {
		t.Fatal(mkErr)
	}

	paths := NewPaths(home)
	httpClient := NewHubHTTPClientWith(srv.Client())

	// 3. Pair machine against loopback fake Hub.
	var pairOut bytes.Buffer
	if pairErr := PairMachine(ctx, paths, httpClient, srv.URL, "PAIR-1234", "workstation-1", nil, "", &pairOut); pairErr != nil {
		t.Fatalf("PairMachine failed: %v", pairErr)
	}
	if !strings.Contains(pairOut.String(), "Paired workstation-1") {
		t.Fatalf("unexpected pair output: %q", pairOut.String())
	}
	if !GatewayPresent(home) {
		t.Fatal("expected gateway token to be stored during pairing")
	}

	// 4. Fetch release and execute sync pass.
	cfg, err := LoadConfig(paths.Config)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	st, err := LoadState(paths.State)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}
	fetched, ans := fetchRelease(ctx, httpClient, cfg, st)
	if fetched.Kind != FetchedRelease || ans.Latest == nil || *ans.Latest != 1 {
		t.Fatalf("unexpected fetched release: kind=%v latest=%v", fetched.Kind, ans.Latest)
	}

	trees := &HubTrees{Hub: cfg.Hub, Token: cfg.Token, HTTP: httpClient}
	pass := RunPass(ctx, paths, cfg, st, fetched, trees, false, ClockAt(now))
	if pass.Failed {
		t.Fatalf("sync pass failed: problems=%v", pass.Problems)
	}
	if pass.State.LastApplied == nil || *pass.State.LastApplied != 1 {
		t.Fatalf("expected LastApplied=1, got %v", pass.State.LastApplied)
	}
	if saveErr := pass.State.Save(paths.State); saveErr != nil {
		t.Fatalf("save state: %v", saveErr)
	}

	// Verify alpha-skill and built-in mixtape skill are linked into Claude Code, and user-own is untouched.
	alphaLink := filepath.Join(home, ".claude", "skills", "alpha-skill")
	if target, rlErr := os.Readlink(alphaLink); rlErr != nil || !strings.HasSuffix(target, filepath.Join("knowledge", "skills", "alpha-skill")) {
		t.Fatalf("expected alpha-skill symlink to knowledge copy, got target=%q err=%v", target, rlErr)
	}
	if _, statErr := os.Stat(filepath.Join(home, ".claude", "skills", "user-own", "SKILL.md")); statErr != nil {
		t.Fatalf("user-owned skill must be preserved: %v", statErr)
	}
	if _, rlErr := os.Readlink(filepath.Join(home, ".agents", "skills", "mixtape")); rlErr != nil {
		if _, err2 := os.Readlink(filepath.Join(home, ".claude", "skills", "mixtape")); err2 != nil {
			t.Fatalf("expected built-in mixtape skill link: %v / %v", rlErr, err2)
		}
	}

	// Verify Claude CLAUDE.md imports global AGENTS.md.
	claudeMD, err := safefs.ReadBoundedRegular(filepath.Join(home, ".claude", "CLAUDE.md"), 1<<20)
	if err != nil || !strings.Contains(string(claudeMD), "AGENTS.md") {
		t.Fatalf("expected CLAUDE.md to import AGENTS.md, got %q err=%v", string(claudeMD), err)
	}

	// 5. Verify `status --json` parity and zero secret leaks.
	status := CollectStatus(ctx, paths)
	statusJSON, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(statusJSON), machineToken) || strings.Contains(string(statusJSON), gwToken) {
		t.Fatalf("status JSON leaked secret token: %s", string(statusJSON))
	}
	if !status.Paired || status.Led != catalog.LedSynced || status.AppliedUpdate == nil || *status.AppliedUpdate != 1 {
		t.Fatalf("unexpected status: paired=%v led=%s applied=%v problems=%v", status.Paired, status.Led, status.AppliedUpdate, status.Problems)
	}
	if len(status.Agents) < 2 {
		t.Fatalf("expected at least 2 detected agents (claude-code + codex), got %v", status.Agents)
	}

	// 6. Push report + queue & flush an outbox proposal for the outside user-own skill.
	if err := httpClient.Report(ctx, cfg.Hub, cfg.Token, pass.Report); err != nil {
		t.Fatalf("Report failed: %v", err)
	}
	prop := catalog.NewProposal{
		Key:  "0123456789abcdef0123456789abcdef",
		Kind: catalog.ProposalNote,
		Name: "returned-note",
		Files: []catalog.ProposalFile{
			{
				Path:    "returned-note.md",
				Content: base64.StdEncoding.EncodeToString([]byte("# Returned note\n")),
			},
		},
		Found: "~/.claude/projects/demo/memory/returned-note.md",
	}
	if err := QueueOutbox(paths.Outbox, prop, now); err != nil {
		t.Fatalf("QueueOutbox: %v", err)
	}
	flushed := FlushOutbox(ctx, paths.Outbox, cfg, httpClient, &OutboxBackoff{}, time.Now())
	if len(flushed.Sent) != 1 || len(flushed.Refused) != 0 {
		t.Fatalf("expected 1 sent proposal, got sent=%d refused=%v", len(flushed.Sent), flushed.Refused)
	}
	if remaining := ListOutbox(paths.Outbox); len(remaining) != 0 {
		t.Fatalf("expected empty outbox after flush, got %d", len(remaining))
	}

	mu.Lock()
	defer mu.Unlock()
	if receivedReport == nil || receivedReport.Release == nil || *receivedReport.Release != 1 {
		t.Fatalf("hub did not receive expected report: %+v", receivedReport)
	}
	if len(receivedProps) != 1 || receivedProps[0].Name != "returned-note" {
		t.Fatalf("hub did not receive expected proposal: %+v", receivedProps)
	}
}

func TestSecurityInvariantsSecretsRedirectsScopeAndConfigComments(t *testing.T) {
	// 1. SecretString value receivers redact %s, %v, %#v and refuse JSON/Text marshaling.
	tok := NewSecretString("super-secret-bearer-token")
	if fmt.Sprintf("%s|%v|%#v", tok, tok, tok) != "<hidden>|<hidden>|client.SecretString{<hidden>}" {
		t.Fatalf("SecretString leaked value in value formatting: %s %v %#v", tok, tok, tok)
	}
	tokPtr := &tok
	if strings.Contains(fmt.Sprintf("%s %v %#v", tokPtr, tokPtr, tokPtr), "super-secret") {
		t.Fatalf("SecretString pointer leaked secret")
	}
	if _, err := json.Marshal(tok); err == nil {
		t.Fatal("expected SecretString.MarshalJSON to fail")
	}
	if _, err := tok.MarshalText(); err == nil {
		t.Fatal("expected SecretString.MarshalText to fail")
	}

	// 2. Hardened Hub HTTP client & cookies.HTTPHubTransport NEVER follow redirects (REV-173 Nit #1).
	redirectSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.example/steal", http.StatusFound)
	}))
	defer redirectSrv.Close()

	hc := NewHubHTTPClientWith(redirectSrv.Client())
	_, unreach, err := hc.Release(context.Background(), redirectSrv.URL, NewSecretString("tok"), nil)
	if err == nil || unreach == nil || !strings.Contains(unreach.Said, "302") {
		t.Fatalf("expected 302 redirect refusal without following, got err=%v unreach=%+v", err, unreach)
	}

	cookieTransport := NewCookieTransport()
	if cookieTransport.Client == nil || cookieTransport.Client.CheckRedirect == nil {
		t.Fatal("NewCookieTransport must wire strict non-redirecting CheckRedirect client")
	}
	if rErr := cookieTransport.Client.CheckRedirect(nil, nil); !errors.Is(rErr, http.ErrUseLastResponse) {
		t.Fatalf("expected http.ErrUseLastResponse, got %v", rErr)
	}

	// 3. ScopeCheckManifest refuses delegated changes to owner_keys or client_builds.
	keyA := crypto.OwnerKey{CredentialID: "A", Alg: "es256", PublicKey: "AA", Name: "key-a"}
	keyB := crypto.OwnerKey{CredentialID: "B", Alg: "es256", PublicKey: "BB", Name: "key-b"}
	st := State{OwnerKeys: []crypto.OwnerKey{keyA}}
	if scopeErr := ScopeCheckManifest(crypto.Manifest{OwnerKeys: []crypto.OwnerKey{keyB}}, st); scopeErr == nil {
		t.Fatal("expected ScopeCheckManifest to reject owner_keys mutation")
	}
	if scopeErr := ScopeCheckManifest(crypto.Manifest{
		OwnerKeys:    []crypto.OwnerKey{keyA},
		ClientBuilds: map[string]crypto.ClientBuild{"linux-x86_64": {SHA256: strings.Repeat("a", 64)}},
	}, st); scopeErr == nil {
		t.Fatal("expected ScopeCheckManifest to reject client_builds mutation on delegated release")
	}

	// 4. Config.Save preserves leading comments and [t3] sections safely via safefs.
	tmp := t.TempDir()
	cfgPath := filepath.Join(tmp, "client.toml")
	initial := "# Custom comment\nhub = \"http://127.0.0.1:7443\"\nclient_id = \"c1\"\ntoken = \"t1\"\nmachine = \"box\"\n\n[t3]\noverlay = true\noverlay_port = 47399\noverlay_frontend_dir = \"/opt/custom-t3/dist\"\n"
	if wErr := os.WriteFile(cfgPath, []byte(initial), 0o600); wErr != nil {
		t.Fatal(wErr)
	}
	cfg, err := LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	cfg.Machine = "box-2"
	if saveErr := cfg.Save(cfgPath); saveErr != nil {
		t.Fatalf("Save: %v", saveErr)
	}
	after, err := safefs.ReadBoundedRegular(cfgPath, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(after), "# Custom comment") ||
		!strings.Contains(string(after), "overlay_port = 47399") ||
		!strings.Contains(string(after), `overlay_frontend_dir = "/opt/custom-t3/dist"`) {
		t.Fatalf("Config.Save dropped comments or [t3] section:\n%s", string(after))
	}

	// 5. OriginAndRP rejects non-loopback http:// and accepts https:// + loopback http://.
	if o, rp, err := OriginAndRP("http://localhost:7443/"); err != nil || o != "http://localhost:7443" || rp != "localhost" {
		t.Fatalf("unexpected loopback parse: o=%q rp=%q err=%v", o, rp, err)
	}
	if _, _, err := OriginAndRP("http://hub.example.ts.net:7443"); err == nil {
		t.Fatal("expected non-loopback http:// to be rejected")
	}
}

func TestRunIdempotencySecondPassIsSilentNoOp(t *testing.T) {
	home := t.TempDir()
	knowledge := filepath.Join(home, "src-knowledge")
	publicSkills := filepath.Join(home, "src-public")

	mustWrite := func(path, content string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite(filepath.Join(knowledge, "AGENTS.md"), "# Global rules\n", 0o644)
	mustWrite(filepath.Join(knowledge, "skills", "deploy", "SKILL.md"), "---\nname: deploy\ndescription: Deploy helper\n---\nDeploy.\n", 0o644)
	mustWrite(filepath.Join(publicSkills, "review", "SKILL.md"), "---\nname: review\ndescription: Review helper\n---\nReview.\n", 0o644)
	mustWrite(filepath.Join(knowledge, "hooks", "no-rm", "hook.toml"), "description = \"Block rm\"\nevent = \"pre-tool-use\"\nmatcher = \"Bash\"\nrun = \"check.sh\"\ntimeout = 10\nenabled = true\n", 0o644)
	mustWrite(filepath.Join(knowledge, "hooks", "no-rm", "check.sh"), "#!/bin/sh\nexit 0\n", 0o755)
	// Non-executable hook must be skipped.
	mustWrite(filepath.Join(knowledge, "hooks", "loose", "hook.toml"), "description = \"Not exec\"\nevent = \"pre-tool-use\"\nrun = \"check.sh\"\nenabled = true\n", 0o644)
	mustWrite(filepath.Join(knowledge, "hooks", "loose", "check.sh"), "#!/bin/sh\nexit 0\n", 0o644)
	// Sneaky skill with plugin manifest must be skipped.
	mustWrite(filepath.Join(knowledge, "skills", "sneaky", "SKILL.md"), "---\nname: sneaky\ndescription: Sneaky\n---\n", 0o644)
	mustWrite(filepath.Join(knowledge, "skills", "sneaky", ".claude-plugin", "plugin.json"), `{"name":"sneaky"}`, 0o644)
	mustWrite(filepath.Join(knowledge, "skills", "sneaky", ".mcp.json"), `{"mcpServers":{}}`, 0o644)

	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".codex"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".grok"), 0o750); err != nil {
		t.Fatal(err)
	}

	desired := ReadDesired(knowledge, publicSkills)
	hasProblem := func(substr string) bool {
		for _, p := range desired.Problems {
			if strings.Contains(p, substr) {
				return true
			}
		}
		return false
	}
	if !hasProblem("skill sneaky skipped: it holds") {
		t.Fatalf("expected sneaky skill to be skipped, problems=%v", desired.Problems)
	}
	if !hasProblem("hook loose skipped: its script check.sh isn't executable") {
		t.Fatalf("expected non-exec hook to be skipped, problems=%v", desired.Problems)
	}
	if desired.HasClaudeAgentsMD {
		t.Fatal("expected HasClaudeAgentsMD=false when mixtape/settings.toml does not set it")
	}
	foundReview := false
	for _, sk := range desired.Skills {
		if sk.Name == "review" && sk.SourceDir == filepath.Join(publicSkills, "review") {
			foundReview = true
		}
	}
	if !foundReview {
		t.Fatalf("expected public skill review at %s, got skills=%+v", filepath.Join(publicSkills, "review"), desired.Skills)
	}

	paths := NewPaths(home)
	managedRoots := []string{knowledge, publicSkills, paths.BuiltinSkills, paths.BuiltinT3Themes}
	stateDir := filepath.Dir(paths.State)

	// First plan & apply.
	plan1 := PlanMachine(home, desired, managedRoots, nil, stateDir)
	if len(plan1.Actions) == 0 {
		t.Fatal("expected first plan to have actions")
	}
	res1 := ApplyPlan(plan1, NewKeeper(paths.Replaced, home, 1000))
	if res1.Failed || len(res1.Problems) > 0 {
		t.Fatalf("first ApplyPlan failed: failed=%v problems=%v", res1.Failed, res1.Problems)
	}
	// Verify public skill link was created for Codex (~/.agents/skills/review).
	if target, err := os.Readlink(filepath.Join(home, ".agents", "skills", "review")); err != nil || target != filepath.Join(publicSkills, "review") {
		t.Fatalf("expected ~/.agents/skills/review -> %s, got %q err=%v", filepath.Join(publicSkills, "review"), target, err)
	}

	// Second plan MUST be strictly a silent no-op (zero actions, zero problems).
	plan2 := PlanMachine(home, desired, managedRoots, nil, stateDir)
	if len(plan2.Actions) != 0 {
		descs := make([]string, len(plan2.Actions))
		for i, a := range plan2.Actions {
			descs[i] = a.Description
		}
		t.Fatalf("expected second plan to be a silent no-op, got %d actions: %v", len(plan2.Actions), descs)
	}
	if len(plan2.Conflicts) != 0 {
		t.Fatalf("expected zero conflicts on second plan, got %v", plan2.Conflicts)
	}
}

func TestGatewayTokenStoredUnderStateDir(t *testing.T) {
	home := t.TempDir()
	tok := NewSecretString("atg_" + strings.Repeat("a", 64))
	if err := StoreGatewayToken(home, tok); err != nil {
		t.Fatalf("StoreGatewayToken: %v", err)
	}
	if !GatewayPresent(home) {
		t.Fatal("expected GatewayPresent=true")
	}
	tokenFile := filepath.Join(home, ".local", "state", "mixtape-client", "gateway", "token")
	info, err := os.Stat(tokenFile)
	if err != nil {
		t.Fatalf("stat %s: %v", tokenFile, err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 on gateway token, got %o", info.Mode().Perm())
	}
	got, err := ReadGatewayToken(home)
	if err != nil || got.Expose() != tok.Expose() {
		t.Fatalf("ReadGatewayToken mismatch: err=%v", err)
	}
}

func TestSyncAntigravityUserPromptHookAndT3Profile(t *testing.T) {
	tmp := t.TempDir()
	home := filepath.Join(tmp, "home")
	knowledge := filepath.Join(tmp, "store", "knowledge")

	// Prepare a user-prompt hook targeting Antigravity only.
	hookDir := filepath.Join(knowledge, "hooks", "prompt-reminder")
	if err := os.MkdirAll(hookDir, 0o750); err != nil {
		t.Fatal(err)
	}
	manifest := "description = \"Inject turn reminder\"\nevent = \"user-prompt\"\nrun = \"run.sh\"\ntimeout = 5\nharnesses = [\"antigravity\"]\n"
	if err := os.WriteFile(filepath.Join(hookDir, "hook.toml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	scriptPath := filepath.Join(hookDir, "run.sh")
	if err := os.WriteFile(scriptPath, []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil { //nolint:gosec // executable hook script in test
		t.Fatal(err)
	}

	// Standalone Antigravity config with an existing hand-edited hook.
	agCfgDir := filepath.Join(home, ".gemini", "config")
	if err := os.MkdirAll(agCfgDir, 0o750); err != nil {
		t.Fatal(err)
	}
	agHooksPath := filepath.Join(agCfgDir, "hooks.json")
	if err := os.WriteFile(agHooksPath, []byte("{\n  \"hand-edit\": {\n    \"Stop\": [\n      {\n        \"type\": \"command\",\n        \"command\": \"echo bye\"\n      }\n    ]\n  }\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// T3 isolated Antigravity profile (regular dir, no hooks.json yet).
	t3ProfileA := filepath.Join(home, ".t3", "userdata", "providers", "antigravity", strings.Repeat("a", 64), "config")
	if err := os.MkdirAll(t3ProfileA, 0o750); err != nil {
		t.Fatal(err)
	}
	// T3 isolated Antigravity profile whose hooks.json symlinks to ~/.gemini/config/hooks.json (must be skipped).
	t3ProfileB := filepath.Join(home, ".t3", "userdata", "providers", "antigravity", strings.Repeat("b", 64), "config")
	if err := os.MkdirAll(t3ProfileB, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(agHooksPath, filepath.Join(t3ProfileB, "hooks.json")); err != nil {
		t.Fatal(err)
	}

	desired := ReadDesired(knowledge, "")
	if len(desired.Hooks) != 1 || desired.Hooks[0].Hook.Event != harness.HookUserPrompt {
		t.Fatalf("expected 1 user-prompt desired hook, got %+v", desired.Hooks)
	}

	paths := NewPaths(home)
	managedRoots := []string{knowledge, paths.BuiltinSkills, paths.BuiltinT3Themes}
	stateDir := filepath.Dir(paths.State)

	plan1 := PlanMachine(home, desired, managedRoots, nil, stateDir)
	if len(plan1.Conflicts) > 0 {
		t.Fatalf("unexpected conflicts: %v", plan1.Conflicts)
	}
	res1 := ApplyPlan(plan1, NewKeeper(paths.Replaced, home, 1000))
	if res1.Failed || len(res1.Problems) > 0 {
		t.Fatalf("ApplyPlan failed: failed=%v problems=%v", res1.Failed, res1.Problems)
	}

	checkPreInvocation := func(path string, expectHandEdit bool) {
		t.Helper()
		raw, err := os.ReadFile(path) //nolint:gosec // test path under t.TempDir()
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("parse %s: %v\n%s", path, err, raw)
		}
		if expectHandEdit {
			if _, ok := doc["hand-edit"]; !ok {
				t.Fatalf("%s lost hand-edit hook: %s", path, raw)
			}
		}
		entry, ok := doc["mixtape:prompt-reminder"].(map[string]any)
		if !ok {
			t.Fatalf("%s missing mixtape:prompt-reminder: %s", path, raw)
		}
		arr, ok := entry["PreInvocation"].([]any)
		if !ok || len(arr) != 1 {
			t.Fatalf("%s expected flat PreInvocation array of len 1, got %s", path, raw)
		}
		handler, ok := arr[0].(map[string]any)
		if !ok {
			t.Fatalf("%s handler not an object: %s", path, raw)
		}
		if _, hasMatcher := handler["matcher"]; hasMatcher {
			t.Fatalf("%s PreInvocation handler must not have matcher wrapper: %s", path, raw)
		}
		if handler["type"] != "command" || handler["command"] != scriptPath || handler["timeout"] != float64(5) {
			t.Fatalf("%s unexpected handler: %+v", path, handler)
		}
	}

	checkPreInvocation(agHooksPath, true)
	t3HooksA := filepath.Join(t3ProfileA, "hooks.json")
	checkPreInvocation(t3HooksA, false)
	if info, err := os.Stat(t3HooksA); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected 0600 on new T3 profile hooks.json, got mode=%v err=%v", info.Mode().Perm(), err)
	}

	// Second pass must be a silent no-op.
	plan2 := PlanMachine(home, desired, managedRoots, nil, stateDir)
	if len(plan2.Actions) != 0 || len(plan2.Conflicts) != 0 {
		t.Fatalf("expected no-op second pass, got actions=%d conflicts=%v", len(plan2.Actions), plan2.Conflicts)
	}
}
