package web_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/hubapi"
)

func saveNextTestRelease(t *testing.T, env *testHubEnv) uint64 {
	t.Helper()
	wr := env.state.Writer
	num := uint64(1)
	if latest := wr.Releases.Latest(); latest != nil {
		num = latest.Number + 1
	}
	now := time.Now().Unix()
	if now < 0 {
		now = 0
	}
	manifest, _, err := hubapi.BuildManifest(env.state.Sources, wr.Repo, num, env.origin, wr.Signer.OwnerKeys(), uint64(now))
	if err != nil {
		t.Fatalf("BuildManifest(%d): %v", num, err)
	}
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatalf("json.Marshal(%d): %v", num, err)
	}
	digest := sha256.Sum256(raw)
	assertCred, err := env.passkey.AssertChallenge(digest[:])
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
	verified, err := mcrypto.VerifyRelease(signed, wr.Signer.OwnerKeys(), env.origin, wr.RPID())
	if err != nil {
		t.Fatalf("VerifyRelease(%d): %v", num, err)
	}
	if err := wr.Releases.Save(verified); err != nil {
		t.Fatalf("Releases.Save(%d): %v", num, err)
	}
	return num
}

func TestUnsentChangeCountMemoizationAndInvalidation(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()
	saveNextTestRelease(t, env)

	getSettings := func() string {
		t.Helper()
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, env.origin+"/settings", http.NoBody)
		if err != nil {
			t.Fatalf("NewRequest: %v", err)
		}
		req.Header.Set("Cookie", env.cookie)
		resp, err := env.client.Do(req)
		if err != nil {
			t.Fatalf("GET /settings: %v", err)
		}
		defer func() {
			if cErr := resp.Body.Close(); cErr != nil {
				t.Errorf("close body: %v", cErr)
			}
		}()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET /settings status = %d, want 200", resp.StatusCode)
		}
		body, rErr := io.ReadAll(resp.Body)
		if rErr != nil {
			t.Fatalf("ReadAll: %v", rErr)
		}
		return string(body)
	}

	// Warm hit: 0 unsent changes right after release.
	const oneWaiting = "1 change isn&#39;t on your machines yet."
	const oneWaitingRaw = "1 change isn't on your machines yet."
	hasWaiting := func(body string) bool {
		return strings.Contains(body, oneWaiting) || strings.Contains(body, oneWaitingRaw)
	}
	body1 := getSettings()
	if hasWaiting(body1) {
		t.Fatalf("expected 0 unsent changes right after release")
	}
	// Second warm hit should match identically (served from memoized cache).
	body2 := getSettings()
	if hasWaiting(body2) {
		t.Fatalf("expected 0 unsent changes on warm cache hit")
	}

	// Commit a new file directly in Knowledge -> invalidates unsentChangeCount cache!
	notePath := filepath.Join(env.state.Sources.Knowledge, "memory", "fresh.md")
	if err := os.MkdirAll(filepath.Dir(notePath), 0o750); err != nil {
		t.Fatalf("mkdir memory: %v", err)
	}
	if err := os.WriteFile(notePath, []byte("# Fresh note\n"), 0o600); err != nil {
		t.Fatalf("write fresh.md: %v", err)
	}
	repo, err := git.Open(env.state.Sources.Knowledge)
	if err != nil {
		t.Fatalf("git.Open: %v", err)
	}
	if _, err := repo.CommitPaths([]string{"memory/fresh.md"}, "Add fresh note", ""); err != nil {
		if cErr := repo.Close(); cErr != nil {
			t.Errorf("repo.Close: %v", cErr)
		}
		t.Fatalf("CommitPaths: %v", err)
	}
	if cErr := repo.Close(); cErr != nil {
		t.Fatalf("repo.Close: %v", cErr)
	}

	bodyAfterCommit := getSettings()
	if !hasWaiting(bodyAfterCommit) {
		t.Fatalf("expected %q after new commit", oneWaitingRaw)
	}

	// Saving the next release invalidates cache back to 0 unsent changes.
	saveNextTestRelease(t, env)
	bodyAfterRelease := getSettings()
	if hasWaiting(bodyAfterRelease) {
		t.Fatalf("expected 0 unsent changes after saving next release")
	}
}

func TestMCPHTMLCompressesWhileRemoteMCPNeverCompresses(t *testing.T) {
	env := newTestHub(t)
	env.enrolAndSignIn()

	// Use a transport with DisableCompression so we inspect raw Content-Encoding.
	tr := &http.Transport{DisableCompression: true}
	defer tr.CloseIdleConnections()
	rawClient := &http.Client{Transport: tr}

	// 1. HTML GET /mcp with Sec-Fetch-Site: same-origin MUST compress with gzip.
	reqHTML, err := http.NewRequestWithContext(context.Background(), http.MethodGet, env.origin+"/mcp", http.NoBody)
	if err != nil {
		t.Fatalf("NewRequest HTML /mcp: %v", err)
	}
	reqHTML.Header.Set("Cookie", env.cookie)
	reqHTML.Header.Set("Accept", "text/html,application/xhtml+xml")
	reqHTML.Header.Set("Accept-Encoding", "gzip")
	reqHTML.Header.Set("Sec-Fetch-Site", "same-origin")
	respHTML, err := rawClient.Do(reqHTML)
	if err != nil {
		t.Fatalf("GET /mcp HTML: %v", err)
	}
	rawCompressed, rErr := io.ReadAll(respHTML.Body)
	if cErr := respHTML.Body.Close(); cErr != nil {
		t.Fatalf("close HTML body: %v", cErr)
	}
	if rErr != nil {
		t.Fatalf("read HTML body: %v", rErr)
	}
	if respHTML.StatusCode != http.StatusOK {
		t.Fatalf("GET /mcp HTML status = %d, want 200", respHTML.StatusCode)
	}
	if ce := respHTML.Header.Get("Content-Encoding"); ce != "gzip" {
		t.Fatalf("GET /mcp HTML Content-Encoding = %q, want gzip", ce)
	}
	if cc := respHTML.Header.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("GET /mcp HTML Cache-Control = %q, want no-store", cc)
	}
	zr, err := gzip.NewReader(bytes.NewReader(rawCompressed))
	if err != nil {
		t.Fatalf("gzip.NewReader on /mcp HTML: %v", err)
	}
	decoded, err := io.ReadAll(zr)
	if cErr := zr.Close(); cErr != nil {
		t.Fatalf("gzip.Reader Close: %v", cErr)
	}
	if err != nil || !strings.Contains(string(decoded), "MCP") {
		t.Fatalf("decompressed /mcp HTML mismatch: err=%v len=%d", err, len(decoded))
	}

	// 2. Cross-site GET /mcp MUST stay uncompressed (BREACH invariant).
	reqCross, err := http.NewRequestWithContext(context.Background(), http.MethodGet, env.origin+"/mcp", http.NoBody)
	if err != nil {
		t.Fatalf("NewRequest cross-site /mcp: %v", err)
	}
	reqCross.Header.Set("Cookie", env.cookie)
	reqCross.Header.Set("Accept", "text/html")
	reqCross.Header.Set("Accept-Encoding", "gzip")
	reqCross.Header.Set("Sec-Fetch-Site", "cross-site")
	respCross, err := rawClient.Do(reqCross)
	if err != nil {
		t.Fatalf("GET /mcp cross-site: %v", err)
	}
	if cErr := respCross.Body.Close(); cErr != nil {
		t.Fatalf("close cross-site body: %v", cErr)
	}
	if ce := respCross.Header.Get("Content-Encoding"); ce != "" {
		t.Fatalf("cross-site GET /mcp must not compress, got %q", ce)
	}

	// 3. Remote MCP POST /mcp (JSON-RPC) MUST NEVER compress even with same-origin + gzip.
	reqRPC, err := http.NewRequestWithContext(
		context.Background(),
		http.MethodPost,
		env.origin+"/mcp",
		strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`),
	)
	if err != nil {
		t.Fatalf("NewRequest POST /mcp: %v", err)
	}
	reqRPC.Header.Set("Content-Type", "application/json")
	reqRPC.Header.Set("Accept", "application/json, text/event-stream")
	reqRPC.Header.Set("Accept-Encoding", "gzip")
	reqRPC.Header.Set("Sec-Fetch-Site", "same-origin")
	respRPC, err := rawClient.Do(reqRPC)
	if err != nil {
		t.Fatalf("POST /mcp: %v", err)
	}
	if cErr := respRPC.Body.Close(); cErr != nil {
		t.Fatalf("close RPC body: %v", cErr)
	}
	if ce := respRPC.Header.Get("Content-Encoding"); ce != "" {
		t.Fatalf("POST /mcp Remote MCP must never compress, got %q", ce)
	}

	// 4. Remote MCP GET /mcp with Accept: text/event-stream MUST NEVER compress.
	reqSSE, err := http.NewRequestWithContext(context.Background(), http.MethodGet, env.origin+"/mcp", http.NoBody)
	if err != nil {
		t.Fatalf("NewRequest SSE /mcp: %v", err)
	}
	reqSSE.Header.Set("Accept", "text/event-stream")
	reqSSE.Header.Set("Accept-Encoding", "gzip")
	reqSSE.Header.Set("Sec-Fetch-Site", "same-origin")
	respSSE, err := rawClient.Do(reqSSE)
	if err != nil {
		t.Fatalf("GET /mcp SSE: %v", err)
	}
	if cErr := respSSE.Body.Close(); cErr != nil {
		t.Fatalf("close SSE body: %v", cErr)
	}
	if ce := respSSE.Header.Get("Content-Encoding"); ce != "" {
		t.Fatalf("GET /mcp text/event-stream must never compress, got %q", ce)
	}

	// 5. Remote MCP GET /mcp with Mcp-Session-Id and Accept: */* MUST NEVER compress.
	reqSess, err := http.NewRequestWithContext(context.Background(), http.MethodGet, env.origin+"/mcp", http.NoBody)
	if err != nil {
		t.Fatalf("NewRequest session /mcp: %v", err)
	}
	reqSess.Header.Set("Cookie", env.cookie)
	reqSess.Header.Set("Mcp-Session-Id", "session-abc-123")
	reqSess.Header.Set("Accept", "*/*")
	reqSess.Header.Set("Accept-Encoding", "gzip")
	reqSess.Header.Set("Sec-Fetch-Site", "same-origin")
	respSess, err := rawClient.Do(reqSess)
	if err != nil {
		t.Fatalf("GET /mcp with Mcp-Session-Id: %v", err)
	}
	if cErr := respSess.Body.Close(); cErr != nil {
		t.Fatalf("close session /mcp body: %v", cErr)
	}
	if ce := respSess.Header.Get("Content-Encoding"); ce != "" {
		t.Fatalf("GET /mcp with Mcp-Session-Id and Accept: */* must never compress, got %q", ce)
	}
}
