package hubapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/signer"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/tailscale"
	"github.com/n0mahd/mixtape/internal/webauth"
)

const (
	testOrigin   = "https://hub.example.test"
	testProxyUID = uint32(4242)
	testLogin    = "owner@example.test"
)

type testHub struct {
	t         *testing.T
	dir       string
	home      string
	knowledge string
	stateDir  string
	state     *State
	handler   http.Handler
	passkey   *webauth.TestPasskey
	cliToken  string
	cliID     string
	session   string
	csrf      string
}

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(context.Background(), "git", args...) // #nosec G204 -- test-only git invocation
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=n0mahd",
		"GIT_AUTHOR_EMAIL=n0mahd@users.noreply.github.com",
		"GIT_COMMITTER_NAME=n0mahd",
		"GIT_COMMITTER_EMAIL=n0mahd@users.noreply.github.com",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v in %s failed: %v\n%s", args, dir, err, string(out))
	}
	return string(bytes.TrimSpace(out))
}

func initTestGitRepo(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	runGitTest(t, dir, "init", "-q", "-b", "main")
	runGitTest(t, dir, "config", "user.name", "n0mahd")
	runGitTest(t, dir, "config", "user.email", "n0mahd@users.noreply.github.com")
	if err := os.WriteFile(filepath.Join(dir, "AGENTS.md"), []byte("# Global Instructions\n\nKeep changes minimal.\n"), 0o600); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}
	runGitTest(t, dir, "add", "-A")
	runGitTest(t, dir, "commit", "-q", "-m", "Initial knowledge commit")
}

func newTestHub(t *testing.T, access Access) *testHub {
	t.Helper()
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	knowledge := filepath.Join(dir, "knowledge")
	stateDir := filepath.Join(dir, "state")
	if err := os.MkdirAll(home, 0o750); err != nil {
		t.Fatalf("mkdir home: %v", err)
	}
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		t.Fatalf("mkdir state: %v", err)
	}
	initTestGitRepo(t, knowledge)

	writer, err := OpenWriter(testOrigin, stateDir, 15*time.Minute)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	sources := store.Sources{
		Home:      home,
		Knowledge: knowledge,
	}
	st := NewState(sources, "hub-box", nil, writer)
	artStore, err := store.OpenFSArtifactStore(stateDir, 100<<20)
	if err != nil {
		t.Fatalf("OpenFSArtifactStore: %v", err)
	}
	st.WithArtifacts(artStore)

	// Enrol deterministic ES256 test passkey.
	tp, err := webauth.NewTestPasskey(7, webauth.TestPasskeyES256, testOrigin)
	if err != nil {
		t.Fatalf("NewTestPasskey: %v", err)
	}
	chal, regState, err := writer.Signer.StartEnrol()
	if err != nil {
		t.Fatalf("StartEnrol: %v", err)
	}
	waOpts := &webauth.CreationChallengeResponse{
		PublicKey: webauth.PublicKeyCredentialCreationOptions{
			Challenge: chal.PublicKey.Challenge,
		},
	}
	regCred, err := tp.Register(waOpts)
	if err != nil {
		t.Fatalf("TestPasskey.Register: %v", err)
	}
	if _, ferr := writer.Signer.FinishEnrol(signer.RegisterPublicKeyCredential{
		ID:    regCred.ID,
		RawID: regCred.RawID,
		Type:  regCred.Type,
		Response: signer.AuthenticatorAttestationResp{
			AttestationObject: regCred.Response.AttestationObject,
			ClientDataJSON:    regCred.Response.ClientDataJSON,
		},
	}, regState, "test-passkey", ""); ferr != nil {
		t.Fatalf("FinishEnrol: %v", ferr)
	}

	// Create a CLI admin token.
	cliRec, cliSecret, err := writer.Tokens.Create("test-cli")
	if err != nil {
		t.Fatalf("CLITokens.Create: %v", err)
	}

	// Create an owner session cookie + CSRF secret.
	sessTok := writer.Auth.SignIn(tp.ID(), "")
	cookieHdr := writer.Auth.CookieName() + "=" + sessTok.Expose()
	tmpH := http.Header{}
	tmpH.Set("Cookie", cookieHdr)
	sess, ok := writer.Auth.Session(tmpH)
	if !ok {
		t.Fatalf("failed to resolve created session")
	}

	h := NewRouter(st, access)
	th := &testHub{
		t:         t,
		dir:       dir,
		home:      home,
		knowledge: knowledge,
		stateDir:  stateDir,
		state:     st,
		handler:   h,
		passkey:   tp,
		cliToken:  cliSecret.Expose(),
		cliID:     cliRec.ID,
		session:   cookieHdr,
		csrf:      sess.CSRF.Expose(),
	}
	t.Cleanup(func() {
		st.Close()
	})
	return th
}

func (th *testHub) activateHybridDelegation() {
	th.t.Helper()
	cid, chal, _, err := th.state.Writer.Delegation.StartCeremony(testOrigin, th.csrf, nowUnix(), nil)
	if err != nil {
		th.t.Fatalf("StartCeremony: %v", err)
	}
	assertCred, err := th.passkey.AssertChallenge(chal[:])
	if err != nil {
		th.t.Fatalf("AssertChallenge: %v", err)
	}
	assertion := mcrypto.Assertion{
		CredentialID:      assertCred.ID,
		AuthenticatorData: assertCred.Response.AuthenticatorData,
		ClientDataJSON:    assertCred.Response.ClientDataJSON,
		Signature:         assertCred.Response.Signature,
	}
	res, err := th.state.Writer.Delegation.FinishCeremony(
		cid, th.csrf, assertion, testOrigin, th.state.Writer.Signer, nowUnix(), true,
	)
	if err != nil || !res.Activated {
		th.t.Fatalf("FinishCeremony failed: activated=%v err=%v", res.Activated, err)
	}
}

func (th *testHub) do(req *http.Request) *httptest.ResponseRecorder {
	th.t.Helper()
	if req.Host == "" {
		req.Host = "hub.example.test"
	}
	rec := httptest.NewRecorder()
	th.handler.ServeHTTP(rec, req)
	return rec
}

func (th *testHub) doTailscale(req *http.Request) *httptest.ResponseRecorder {
	th.t.Helper()
	req = req.WithContext(tailscale.ContextWithPeer(req.Context(), tailscale.PeerWithUID(testProxyUID)))
	req.Header.Set(tailscale.LoginHeader, testLogin)
	return th.do(req)
}

func newReq(method, target string, body *bytes.Reader) *http.Request {
	if body == nil {
		return httptest.NewRequestWithContext(context.Background(), method, target, nil)
	}
	return httptest.NewRequestWithContext(context.Background(), method, target, body)
}

func mustMarshalJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	return b
}

func mustMap(t *testing.T, v any, label string) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("expected map for %s, got %T (%+v)", label, v, v)
	}
	return m
}

func mustSlice(t *testing.T, v any, label string) []any {
	t.Helper()
	s, ok := v.([]any)
	if !ok {
		t.Fatalf("expected slice for %s, got %T (%+v)", label, v, v)
	}
	return s
}

func mustString(t *testing.T, v any, label string) string {
	t.Helper()
	s, ok := v.(string)
	if !ok {
		t.Fatalf("expected string for %s, got %T (%+v)", label, v, v)
	}
	return s
}

func (th *testHub) mcpCall(endpoint, bearer, method string, params any) (*httptest.ResponseRecorder, map[string]any) {
	th.t.Helper()
	payload := map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  method,
		"params":  params,
	}
	raw := mustMarshalJSON(th.t, payload)
	req := httptest.NewRequestWithContext(context.Background(), http.MethodPost, endpoint, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	rec := th.do(req)
	var out map[string]any
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			th.t.Fatalf("unmarshal mcp response: %v", err)
		}
	}
	return rec, out
}
