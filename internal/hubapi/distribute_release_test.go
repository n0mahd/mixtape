package hubapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/webauth"
)

func setupKnowledgeWithBareRemote(t *testing.T, th *testHub) string {
	t.Helper()
	bare := filepath.Join(th.dir, "remote.git")
	runGitTest(t, th.dir, "init", "--bare", "-q", bare)
	runGitTest(t, th.knowledge, "remote", "add", "origin", bare)
	runGitTest(t, th.knowledge, "push", "-q", "-u", "origin", "main")
	return bare
}

func TestReleaseSigningRefusesMCPKeysAtHeadAndInUnpushedHistory(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	th.activateHybridDelegation()
	_ = setupKnowledgeWithBareRemote(t, th)

	// 1. Commit a leaked secret key in mcp.toml at HEAD.
	fakeKey := "sk-ant-" + "api03-" + strings.Repeat("A", 64)
	secretTOML := "[servers.bad]\nkind = \"remote\"\nurl = \"https://mcp.example.test\"\n[servers.bad.env]\nAPI_KEY = \"" + fakeKey + "\"\n"
	if err := os.WriteFile(filepath.Join(th.knowledge, "mcp.toml"), []byte(secretTOML), 0o600); err != nil {
		t.Fatalf("write mcp.toml: %v", err)
	}
	runGitTest(t, th.knowledge, "add", "mcp.toml")
	runGitTest(t, th.knowledge, "commit", "-q", "-m", "Add secret to mcp.toml")

	// Auto release MUST refuse.
	out := TryAutoRelease(context.Background(), th.state)
	if out.Status != AutoReleaseFailed || !strings.Contains(out.Err, "mcp.toml") {
		t.Fatalf("expected AutoReleaseFailed mentioning mcp.toml, got %+v", out)
	}
	if len(th.state.Writer.Releases.Numbers()) != 0 {
		t.Fatalf("no release must be stored when mcp.toml has a secret")
	}

	// HandleSendStart MUST also refuse.
	startReq := newReq(http.MethodPost, "/send/start", bytes.NewReader([]byte(`{}`)))
	startReq.Header.Set("Cookie", th.session)
	startReq.Header.Set("Origin", testOrigin)
	startReq.Header.Set("X-Mixtape-CSRF", webauth.MaskCSRF(th.csrf))
	startRec := th.do(startReq)
	if startRec.Code != http.StatusBadRequest || !strings.Contains(startRec.Body.String(), "mcp.toml") {
		t.Fatalf("HandleSendStart must refuse leaked key in mcp.toml, got %d body=%s", startRec.Code, startRec.Body.String())
	}

	// 2. Remove the secret in a follow-up commit WITHOUT rewriting the unpushed history.
	cleanTOML := "[servers.good]\nkind = \"remote\"\nurl = \"https://mcp.example.test\"\nkey = \"good_key\"\n"
	if err := os.WriteFile(filepath.Join(th.knowledge, "mcp.toml"), []byte(cleanTOML), 0o600); err != nil {
		t.Fatalf("write clean mcp.toml: %v", err)
	}
	runGitTest(t, th.knowledge, "add", "mcp.toml")
	runGitTest(t, th.knowledge, "commit", "-q", "-m", "Remove secret from HEAD (still in unpushed history)")

	out = TryAutoRelease(context.Background(), th.state)
	if out.Status != AutoReleaseFailed || !strings.Contains(out.Err, "unpushed commit") {
		t.Fatalf("expected AutoReleaseFailed for earlier unpushed secret commit, got %+v", out)
	}
	startReq2 := newReq(http.MethodPost, "/send/start", bytes.NewReader([]byte(`{}`)))
	startReq2.Header.Set("Cookie", th.session)
	startReq2.Header.Set("Origin", testOrigin)
	startReq2.Header.Set("X-Mixtape-CSRF", webauth.MaskCSRF(th.csrf))
	startRec2 := th.do(startReq2)
	if startRec2.Code != http.StatusBadRequest || !strings.Contains(startRec2.Body.String(), "unpushed commit") {
		t.Fatalf("HandleSendStart must refuse earlier unpushed secret commit, got %d body=%s", startRec2.Code, startRec2.Body.String())
	}
}

func TestHandleSendFinishPushesPinnedCommitBeforeSavingRelease(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	bare := setupKnowledgeWithBareRemote(t, th)

	// Make a clean unpushed commit in Knowledge.
	if err := os.WriteFile(filepath.Join(th.knowledge, "AGENTS.md"), []byte("# Updated\n"), 0o600); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}
	runGitTest(t, th.knowledge, "add", "AGENTS.md")
	runGitTest(t, th.knowledge, "commit", "-q", "-m", "Clean update")
	headCommit := runGitTest(t, th.knowledge, "rev-parse", "HEAD")

	// Start owner send.
	startReq := newReq(http.MethodPost, "/send/start", bytes.NewReader([]byte(`{}`)))
	startReq.Header.Set("Cookie", th.session)
	startReq.Header.Set("Origin", testOrigin)
	startReq.Header.Set("X-Mixtape-CSRF", webauth.MaskCSRF(th.csrf))
	startRec := th.do(startReq)
	if startRec.Code != http.StatusOK {
		t.Fatalf("POST /send/start status=%d body=%s", startRec.Code, startRec.Body.String())
	}
	var startResp map[string]any
	if err := json.Unmarshal(startRec.Body.Bytes(), &startResp); err != nil {
		t.Fatalf("decode send/start: %v", err)
	}
	pendingID := mustString(t, startResp["id"], "id")
	chalB64 := mustString(t, startResp["challenge"], "challenge")
	chalBytes, err := mcrypto.DecodeBase64URL(chalB64)
	if err != nil {
		t.Fatalf("DecodeBase64URL challenge: %v", err)
	}
	assertCred, err := th.passkey.AssertChallenge(chalBytes)
	if err != nil {
		t.Fatalf("AssertChallenge: %v", err)
	}
	finishBody := mustMarshalJSON(t, map[string]any{
		"id": pendingID,
		"signature": mcrypto.Assertion{
			CredentialID:      assertCred.ID,
			AuthenticatorData: assertCred.Response.AuthenticatorData,
			ClientDataJSON:    assertCred.Response.ClientDataJSON,
			Signature:         assertCred.Response.Signature,
		},
	})
	finReq := newReq(http.MethodPost, "/send/finish", bytes.NewReader(finishBody))
	finReq.Header.Set("Cookie", th.session)
	finReq.Header.Set("Origin", testOrigin)
	finReq.Header.Set("X-Mixtape-CSRF", webauth.MaskCSRF(th.csrf))
	finRec := th.do(finReq)
	if finRec.Code != http.StatusOK {
		t.Fatalf("POST /send/finish status=%d body=%s", finRec.Code, finRec.Body.String())
	}

	// Verify bare remote received the exact pinned commit AND release 1 was stored.
	remoteHead := runGitTest(t, bare, "rev-parse", "refs/heads/main")
	if remoteHead != headCommit {
		t.Fatalf("expected HandleSendFinish to push pinned commit %s to remote, got %s", headCommit, remoteHead)
	}
	if len(th.state.Writer.Releases.Numbers()) != 1 {
		t.Fatalf("expected release 1 saved after push, got %v", th.state.Writer.Releases.Numbers())
	}
}

func TestHandleSendFinishDoesNotSaveReleaseWhenPushFails(t *testing.T) {
	th := newTestHub(t, PasskeyOnlyAccess())
	bare := setupKnowledgeWithBareRemote(t, th)

	if err := os.WriteFile(filepath.Join(th.knowledge, "AGENTS.md"), []byte("# Unpushable\n"), 0o600); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}
	runGitTest(t, th.knowledge, "add", "AGENTS.md")
	runGitTest(t, th.knowledge, "commit", "-q", "-m", "Update before remote dies")

	startReq := newReq(http.MethodPost, "/send/start", bytes.NewReader([]byte(`{}`)))
	startReq.Header.Set("Cookie", th.session)
	startReq.Header.Set("Origin", testOrigin)
	startReq.Header.Set("X-Mixtape-CSRF", webauth.MaskCSRF(th.csrf))
	startRec := th.do(startReq)
	if startRec.Code != http.StatusOK {
		t.Fatalf("POST /send/start status=%d body=%s", startRec.Code, startRec.Body.String())
	}
	var startResp map[string]any
	if err := json.Unmarshal(startRec.Body.Bytes(), &startResp); err != nil {
		t.Fatalf("decode send/start: %v", err)
	}
	pendingID := mustString(t, startResp["id"], "id")
	chalBytes, decErr := mcrypto.DecodeBase64URL(mustString(t, startResp["challenge"], "challenge"))
	if decErr != nil {
		t.Fatalf("DecodeBase64URL: %v", decErr)
	}
	assertCred, assErr := th.passkey.AssertChallenge(chalBytes)
	if assErr != nil {
		t.Fatalf("AssertChallenge: %v", assErr)
	}

	// Break the remote before /send/finish runs.
	if err := os.RemoveAll(bare); err != nil {
		t.Fatalf("remove bare remote: %v", err)
	}

	finishBody := mustMarshalJSON(t, map[string]any{
		"id": pendingID,
		"signature": mcrypto.Assertion{
			CredentialID:      assertCred.ID,
			AuthenticatorData: assertCred.Response.AuthenticatorData,
			ClientDataJSON:    assertCred.Response.ClientDataJSON,
			Signature:         assertCred.Response.Signature,
		},
	})
	finReq := newReq(http.MethodPost, "/send/finish", bytes.NewReader(finishBody))
	finReq.Header.Set("Cookie", th.session)
	finReq.Header.Set("Origin", testOrigin)
	finReq.Header.Set("X-Mixtape-CSRF", webauth.MaskCSRF(th.csrf))
	finRec := th.do(finReq)
	if finRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when push fails, got %d body=%s", finRec.Code, finRec.Body.String())
	}
	if len(th.state.Writer.Releases.Numbers()) != 0 {
		t.Fatalf("release must NOT be saved when push fails")
	}
}

func TestClientBuildsHashesAfreshEvenWithSameMtimeAndSize(t *testing.T) {
	distDir := t.TempDir()
	binPath := filepath.Join(distDir, "mxtp-linux-x86_64")
	v1 := []byte("AAAAAAAA-payload-1")
	v2 := []byte("BBBBBBBB-payload-2")
	if err := os.WriteFile(binPath, v1, 0o600); err != nil {
		t.Fatalf("write v1: %v", err)
	}
	info, err := os.Stat(binPath)
	if err != nil {
		t.Fatalf("stat v1: %v", err)
	}
	origTime := info.ModTime()

	sum1 := sha256.Sum256(v1)
	if got := ClientBuilds(distDir)["linux-x86_64"].SHA256; got != hex.EncodeToString(sum1[:]) {
		t.Fatalf("first hash mismatch: %q", got)
	}

	// Overwrite with identical size AND restore identical mtime!
	if err := os.WriteFile(binPath, v2, 0o600); err != nil {
		t.Fatalf("write v2: %v", err)
	}
	if err := os.Chtimes(binPath, origTime, origTime); err != nil {
		t.Fatalf("chtimes: %v", err)
	}
	sum2 := sha256.Sum256(v2)
	if got := ClientBuilds(distDir)["linux-x86_64"].SHA256; got != hex.EncodeToString(sum2[:]) {
		t.Fatalf("ClientBuilds MUST hash afresh even when (mtime, size) is unchanged: got %q want %q", got, hex.EncodeToString(sum2[:]))
	}
}
