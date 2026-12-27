//go:build unix

package nativeui

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gioui.org/f32"
	"gioui.org/io/input"
	"gioui.org/io/key"
	"gioui.org/io/pointer"
	"gioui.org/layout"
	"gioui.org/op"
	"gioui.org/unit"

	"github.com/n0mahd/mixtape/desktop/internal/ipc"
	"github.com/n0mahd/mixtape/desktop/internal/passkey"
	"github.com/n0mahd/mixtape/desktop/internal/policy"
	coreui "github.com/n0mahd/mixtape/internal/core/ui"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
)

func TestFormatSendVerificationCode(t *testing.T) {
	cases := map[string]string{
		"a1b2c3d4":     "A1B2 C3D4",
		" A1B2-c3d4 ":  "A1B2 C3D4",
		"00ff11ee":     "00FF 11EE",
		"a1b2c3d4e5f6": "A1B2 C3D4 E5F6",
		"short":        "SHORT",
		"   ":          "",
	}
	for in, want := range cases {
		if got := formatSendVerificationCode(in); got != want {
			t.Errorf("formatSendVerificationCode(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSendReviewIDAndPathValidatorsFailClosed(t *testing.T) {
	badPaths := []string{
		"",
		"/",
		"/send/review/",
		"/send/review/short",
		"/send/review/../../etc/passwd",
		"/send/review/abcdefghij/../secret",
		"/send/review/abcdefghij/extra",
		"/send/review/abcdefghij?foo=bar",
		"/send/review/abcdefghij#frag",
		"/send/review/abcdefghij%2fextra",
		"/send/review/abcdefghij\n",
		"/send/review/abcdefghij\r",
		"https://evil.example/send/review/abcdefghij1234",
		"https://hub.example/send/review/abcdefghij1234",
		"//evil.example/send/review/abcdefghij1234",
		"/settings#updates",
		" /send/review/abcdefghij1234",
	}
	for _, raw := range badPaths {
		if id, err := ExtractSendReviewID(raw); err == nil {
			t.Errorf("ExtractSendReviewID(%q) = %q, want error", raw, id)
		}
	}

	goodID := "AbCdEfGh_1234-5678"
	if got, err := ExtractSendReviewID("/send/review/" + goodID); err != nil || got != goodID {
		t.Fatalf("ExtractSendReviewID(valid) = (%q, %v), want (%q, nil)", got, err, goodID)
	}

	badIDs := []string{
		"",
		"abc",
		"../abcdefghij",
		"abcdefghij/other",
		"abcdefghij?x=1",
		"abcdefghij#frag",
		"abcdefghij%2e%2e",
		"https://evil.example/abcdefghij",
		"abcdefghij\x00",
	}
	var reqCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqCount.Add(1)
		switch r.URL.Path {
		case "/api/ui/csrf":
			writeTestJSON(t, w, map[string]any{"csrf": "csrf-bad-review"})
		case "/send/start":
			writeTestJSON(t, w, map[string]any{
				"review": "https://evil.example/send/review/abcdefghij1234",
			})
		case "/api/ui/send/review/valid-token-1234":
			writeTestJSON(t, w, map[string]any{
				"id": "../../etc/passwd",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	hc, err := NewHubClient(srv.URL, "c1", nil)
	if err != nil {
		t.Fatalf("NewHubClient: %v", err)
	}
	defer hc.Close()

	for _, badID := range badIDs {
		if _, err := hc.FetchSendReview(context.Background(), badID); err == nil {
			t.Errorf("FetchSendReview(%q) succeeded, want fail-closed error", badID)
		}
	}
	if reqCount.Load() != 0 {
		t.Fatalf("FetchSendReview made %d HTTP requests for invalid IDs, want 0", reqCount.Load())
	}

	// FetchSendReview must also fail closed when the Hub returns a malformed non-empty payload.ID.
	if _, err := hc.FetchSendReview(context.Background(), "valid-token-1234"); err == nil {
		t.Fatal("FetchSendReview accepted malformed response payload.ID, want fail-closed error")
	}

	// StartSend must fail closed when Hub returns a cross-origin review path.
	if _, err := hc.StartSend(context.Background(), "/settings", "/settings", ""); err == nil {
		t.Fatal("StartSend accepted cross-origin review URL, want error")
	}
}

// setupVaultPasskeyForTest enrolls a real ES256 credential inside a temporary passkey.Store
// using passkey.OpenVaultOnly and returns the IPC bridge, enrolled OwnerKey, and credential ID.
func setupVaultPasskeyForTest(t *testing.T, hubOrigin string) (*mockPasskeyIPC, mcrypto.OwnerKey, string) {
	t.Helper()
	u, err := url.Parse(hubOrigin)
	if err != nil {
		t.Fatalf("parse hubOrigin: %v", err)
	}
	rpID := u.Hostname()
	const testPIN = "send-update-test-pin-42"

	vaultPath := filepath.Join(t.TempDir(), "passkeys.json")
	fastKDF := mcrypto.KDFParams{MCostKiB: 1024, TCost: 1, PCost: 1}
	store, err := passkey.OpenVaultOnly(vaultPath, fastKDF)
	if err != nil {
		t.Fatalf("OpenVaultOnly: %v", err)
	}
	pinProv := staticTestPinProvider{pin: testPIN}

	bridge := &mockPasskeyIPC{
		handler: func(method, pageURL string, params json.RawMessage) (json.RawMessage, error) {
			origin, ok := policy.ParseOriginString(pageURL)
			if !ok {
				return nil, passkey.ErrSecurity("invalid origin")
			}
			switch method {
			case "passkey_status":
				var p struct {
					AllowIDs []string `json:"allowIds"`
				}
				if len(params) > 0 {
					if uErr := json.Unmarshal(params, &p); uErr != nil {
						return nil, uErr
					}
				}
				return json.Marshal(store.StatusFor(rpID, p.AllowIDs))
			case "passkey_create":
				var w struct {
					Options passkey.CreateOptions `json:"options"`
				}
				if uErr := json.Unmarshal(params, &w); uErr != nil {
					return nil, uErr
				}
				res, cErr := store.Create(origin, w.Options, pinProv)
				if cErr != nil {
					return nil, cErr
				}
				return json.Marshal(res)
			case "passkey_get":
				var w struct {
					Options passkey.GetOptions `json:"options"`
				}
				if uErr := json.Unmarshal(params, &w); uErr != nil {
					return nil, uErr
				}
				res, gErr := store.Get(origin, w.Options, pinProv)
				if gErr != nil {
					return nil, gErr
				}
				return json.Marshal(res)
			default:
				return nil, errors.New("unsupported method: " + method)
			}
		},
	}

	pkClient := NewPasskeyClient(bridge, hubOrigin)
	createChal := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, createChal); err != nil {
		t.Fatal(err)
	}
	created, err := pkClient.Create("/settings", PasskeyCreateOptions{
		Challenge: mcrypto.EncodeBase64URL(createChal),
		RP:        PasskeyRPEntity{ID: rpID, Name: "Mixtape"},
		User:      &PasskeyUserEntity{ID: mcrypto.EncodeBase64URL([]byte("owner-1")), Name: "owner", DisplayName: "Owner"},
		PubKeyCredParams: []PasskeyPubKeyCredParam{
			{Type: "public-key", Alg: -7},
		},
	})
	if err != nil {
		t.Fatalf("enroll vault passkey: %v", err)
	}

	var vaultFile mcrypto.DesktopVaultFile
	vaultRaw, err := os.ReadFile(vaultPath) // #nosec G304 -- test temp vault
	if err != nil {
		t.Fatalf("read vault: %v", err)
	}
	if err := json.Unmarshal(vaultRaw, &vaultFile); err != nil {
		t.Fatalf("unmarshal vault: %v", err)
	}
	ecKey, pkcs8Secret, err := mcrypto.DecryptDesktopCredentialKey(vaultFile.Credentials[0], testPIN)
	if err != nil {
		t.Fatalf("DecryptDesktopCredentialKey: %v", err)
	}
	defer pkcs8Secret.Zero()
	ecdhPub, err := ecKey.PublicKey.ECDH()
	if err != nil {
		t.Fatalf("ECDH pub: %v", err)
	}
	ownerKey := mcrypto.OwnerKey{
		CredentialID: created.ID,
		Name:         "Desktop Vault",
		PublicKey:    mcrypto.EncodeBase64URL(ecdhPub.Bytes()),
		Alg:          string(mcrypto.KeyAlgES256),
	}
	return bridge, ownerKey, created.ID
}

// 1 & 2. Full fake-Hub + real passkey.OpenVaultOnly ES256 round-trip with needsLook() enforcement:
//   - POST /send/finish fails 403 if GET /api/ui/send/review/{id} hasn't set pr.shown = true.
//   - Full in-app flow calls GET /api/ui/send/review/{id} first, displays structured review cards,
//     signs with real vault ES256 passkey, and passes mcrypto.VerifyRelease!
func TestSendReviewInAppRealCryptoNeedsLookRoundTrip(t *testing.T) {
	const (
		pendingToken = "review-token-real-crypto-001"
		updateNumber = uint64(42)
	)
	var (
		mu             sync.Mutex
		shown          bool
		finishVerified bool
		reviewCalls    atomic.Int32
		startCalls     atomic.Int32
		finishCalls    atomic.Int32
		ownerKey       mcrypto.OwnerKey
		manifestBytes  []byte
		manifestDigest [32]byte
		srvOrigin      string
		srvRPID        string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ui/csrf":
			writeTestJSON(t, w, map[string]any{"csrf": "csrf-send-rt"})
		case "/api/ui/action":
			w.WriteHeader(http.StatusForbidden)
			writeTestJSON(t, w, map[string]any{
				"error":           "passkey_required",
				"summary":         "A new mxtp build is ready and must be signed with your passkey.",
				"send_review_url": srvOrigin + "/settings#updates",
			})
		case "/send/start":
			startCalls.Add(1)
			var req struct {
				Next    string `json:"next"`
				Back    string `json:"back"`
				Pending string `json:"pending"`
			}
			decodeTestJSON(t, r, &req)
			mu.Lock()
			isShown := shown
			mu.Unlock()
			if req.Pending == "" || !isShown {
				writeTestJSON(t, w, map[string]any{
					"review": "/send/review/" + pendingToken,
				})
				return
			}
			if req.Pending != pendingToken {
				w.WriteHeader(http.StatusForbidden)
				writeTestJSON(t, w, map[string]string{"error": "That request expired. Send again."})
				return
			}
			writeTestJSON(t, w, map[string]any{
				"id":        pendingToken,
				"pending":   pendingToken,
				"number":    updateNumber,
				"challenge": mcrypto.EncodeBase64URL(manifestDigest[:]),
				"rpId":      srvRPID,
				"allowCredentials": []map[string]string{
					{"type": "public-key", "id": ownerKey.CredentialID},
				},
				"userVerification": "required",
				"timeout":          120000,
				"summary":          "Update 42 · 1 hook changed, 1 client build",
				"next":             "/settings",
			})
		case "/api/ui/send/review/" + pendingToken:
			if r.Header.Get("Origin") != srvOrigin {
				w.WriteHeader(http.StatusForbidden)
				writeTestJSON(t, w, map[string]string{"error": "invalid_origin"})
				return
			}
			reviewCalls.Add(1)
			mu.Lock()
			shown = true
			mu.Unlock()
			writeTestJSON(t, w, SendReviewPayload{
				ID:        pendingToken,
				Number:    updateNumber,
				Code:      fmt.Sprintf("%x", manifestDigest[:4]),
				Summary:   "Update 42 · 1 hook changed, 1 client build",
				Note:      "Machines update automatically after signing.",
				NeedsLook: true,
				Trusted:   []string{ownerKey.Name},
				Builds: []SendReviewBuildRow{
					{Target: "linux-x86_64", Text: "sha256:abcdef0123456789"},
				},
				Hooks: []SendReviewHookRow{
					{
						New:         true,
						Name:        "pre-commit-lint",
						When:        "PreToolUse",
						NotRunnable: true,
						Diff: []SendReviewDiffLine{
							{Class: "hunk", Text: "@@ -0,0 +1,2 @@"},
							{Class: "add", Text: "+#!/usr/bin/env bash"},
							{Class: "add", Text: "+echo lint-ok"},
						},
					},
				},
				MCP: []SendReviewMCPRow{
					{New: true, Name: "docs-search", Description: "Remote docs search"},
				},
				Flagged: []SendReviewFlaggedFile{
					{
						Name: "skills/deploy/SKILL.md",
						Risk: SendReviewRisk{
							Summary: "1 warning",
							Items: []SendReviewRiskLine{
								{Place: "line 14", Label: "Shell command", Reason: "Contains curl pipe"},
							},
						},
					},
				},
				Others: &SendReviewOthers{
					Line:  "2 memory notes",
					Names: []string{"memory/release.md", "memory/deploy.md"},
				},
			})
		case "/send/finish":
			finishCalls.Add(1)
			var req struct {
				ID         string            `json:"id"`
				Pending    string            `json:"pending"`
				Next       string            `json:"next"`
				Credential mcrypto.Assertion `json:"credential"`
			}
			decodeTestJSON(t, r, &req)
			mu.Lock()
			isShown := shown
			mu.Unlock()
			if !isShown {
				w.WriteHeader(http.StatusForbidden)
				writeTestJSON(t, w, map[string]string{"error": "Review the changes before sending."})
				return
			}
			signed := mcrypto.SignedRelease{
				Number:    updateNumber,
				Manifest:  mcrypto.EncodeBase64URL(manifestBytes),
				Signature: &req.Credential,
			}
			verified, vErr := mcrypto.VerifyRelease(signed, []mcrypto.OwnerKey{ownerKey}, srvOrigin, srvRPID)
			if vErr != nil {
				w.WriteHeader(http.StatusForbidden)
				writeTestJSON(t, w, map[string]string{"error": "verify failed: " + vErr.Error()})
				return
			}
			if verified.Manifest().Number != updateNumber {
				w.WriteHeader(http.StatusForbidden)
				writeTestJSON(t, w, map[string]string{"error": "manifest number mismatch"})
				return
			}
			mu.Lock()
			finishVerified = true
			mu.Unlock()
			writeTestJSON(t, w, map[string]any{
				"ok":     true,
				"number": updateNumber,
				"next":   "/settings",
			})
		case "/api/ui/screen":
			writeTestJSON(t, w, coreui.Screen{Route: "/settings", Title: "Settings"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	srvOrigin = strings.Replace(srv.URL, "http://127.0.0.1:", "http://localhost:", 1)
	parsedURL, err := url.Parse(srvOrigin)
	if err != nil {
		t.Fatal(err)
	}
	srvRPID = parsedURL.Hostname()

	bridge, keyInfo, _ := setupVaultPasskeyForTest(t, srvOrigin)
	ownerKey = keyInfo

	manifest := mcrypto.Manifest{
		Format:    mcrypto.ReleaseFormat,
		Number:    updateNumber,
		Created:   uint64(time.Now().Unix()),
		Hub:       srvOrigin,
		OwnerKeys: []mcrypto.OwnerKey{ownerKey},
		Sources: []mcrypto.Source{
			{
				ID:     mcrypto.SourceID{Kind: "knowledge"},
				Commit: strings.Repeat("a", 40),
				Tree:   strings.Repeat("b", 40),
			},
		},
		ClientBuilds: map[string]mcrypto.ClientBuild{
			"linux-x86_64": {SHA256: strings.Repeat("c", 64)},
		},
	}
	manifestBytes, err = json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	manifestDigest = sha256.Sum256(manifestBytes)

	// Sub-check: calling FinishSend directly BEFORE FetchSendReview must fail 403 because pr.shown == false.
	hcDirect, err := NewHubClient(srvOrigin, "c-direct", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer hcDirect.Close()
	if _, finErr := hcDirect.FinishSend(context.Background(), pendingToken, "/settings", mcrypto.Assertion{}); finErr == nil {
		t.Fatal("FinishSend succeeded before GET /api/ui/send/review/{id} set pr.shown=true, want 403")
	}

	// Now run the full DesktopApp in-app Send Update ceremony!
	d, openCount, _ := newTestDesktopAppForPasskey(t, srvOrigin, bridge)
	d.executeMutation(coreui.Action{ID: "send_update", Label: "Send update", Kind: coreui.ActionMutate}, "", nil, "")

	waitUntil(t, 4*time.Second, "send review payload loaded", func() bool {
		d.mu.RLock()
		defer d.mu.RUnlock()
		return d.modalMode == authModalSendReview && d.sendReview != nil && !d.sendReview.loading && d.sendReview.review != nil
	})

	d.mu.RLock()
	sr := d.sendReview.clone()
	d.mu.RUnlock()
	if !sr.hasLocalCredential {
		t.Fatal("expected hasLocalCredential=true after enrolling vault passkey")
	}
	if sr.number != updateNumber {
		t.Fatalf("sr.number = %d, want %d", sr.number, updateNumber)
	}
	wantCode := fmt.Sprintf("%x", manifestDigest[:4])
	if sr.code != wantCode {
		t.Fatalf("sr.code = %q, want %q", sr.code, wantCode)
	}
	if reviewCalls.Load() != 1 {
		t.Fatalf("GET /api/ui/send/review calls = %d, want 1", reviewCalls.Load())
	}

	// Trigger Sign & Send -> StartSend(pending) -> passkey_get -> FinishSend -> VerifyRelease!
	d.startSendReviewSign(sr.gen)

	waitUntil(t, 5*time.Second, "signed update completed and modal closed", func() bool {
		d.mu.RLock()
		defer d.mu.RUnlock()
		return d.modalMode == authModalNone && d.toastText != ""
	})

	d.mu.RLock()
	toast := d.toastText
	toastErr := d.toastIsErr
	d.mu.RUnlock()
	if toastErr || toast != "Update #42 signed and sent." {
		t.Fatalf("toast = (%q, isErr=%v), want (\"Update #42 signed and sent.\", false)", toast, toastErr)
	}
	mu.Lock()
	okVerified := finishVerified
	mu.Unlock()
	if !okVerified {
		t.Fatal("expected Hub /send/finish to verify release with mcrypto.VerifyRelease")
	}
	if openCount.Load() != 0 {
		t.Fatalf("expected 0 browser opens for local ES256 signing, got %d", openCount.Load())
	}
	if startCalls.Load() != 2 {
		t.Fatalf("POST /send/start calls = %d, want 2 (initial + fresh challenge with pending)", startCalls.Load())
	}
	if finishCalls.Load() != 2 { // 1 rejected pre-review + 1 verified post-review
		t.Fatalf("POST /send/finish calls = %d, want 2", finishCalls.Load())
	}
}

// 3. Direct-sign ready flow (review == "" and challenge != ""): no FetchSendReview needed.
func TestSendReviewDirectSignReadyRoundTrip(t *testing.T) {
	const (
		pendingToken = "direct-sign-token-99"
		updateNumber = uint64(19)
	)
	var (
		finishOK  atomic.Bool
		ownerKey  mcrypto.OwnerKey
		manifest  mcrypto.Manifest
		mBytes    []byte
		mDigest   [32]byte
		srvOrigin string
		srvRPID   string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ui/csrf":
			writeTestJSON(t, w, map[string]any{"csrf": "csrf-direct"})
		case "/send/start":
			writeTestJSON(t, w, map[string]any{
				"id":        pendingToken,
				"pending":   pendingToken,
				"number":    updateNumber,
				"challenge": mcrypto.EncodeBase64URL(mDigest[:]),
				"rpId":      srvRPID,
				"allowCredentials": []map[string]string{
					{"type": "public-key", "id": ownerKey.CredentialID},
				},
				"userVerification": "required",
				"summary":          "Update 19 · 1 memory note",
				"next":             "/settings",
			})
		case "/send/finish":
			var req struct {
				Pending    string            `json:"pending"`
				Credential mcrypto.Assertion `json:"credential"`
			}
			decodeTestJSON(t, r, &req)
			signed := mcrypto.SignedRelease{
				Number:    updateNumber,
				Manifest:  mcrypto.EncodeBase64URL(mBytes),
				Signature: &req.Credential,
			}
			if _, err := mcrypto.VerifyRelease(signed, []mcrypto.OwnerKey{ownerKey}, srvOrigin, srvRPID); err != nil {
				w.WriteHeader(http.StatusForbidden)
				writeTestJSON(t, w, map[string]string{"error": err.Error()})
				return
			}
			finishOK.Store(true)
			writeTestJSON(t, w, map[string]any{"ok": true, "number": updateNumber, "next": "/settings"})
		case "/api/ui/screen":
			writeTestJSON(t, w, coreui.Screen{Route: "/settings"})
		default:
			t.Errorf("unexpected endpoint hit: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	srvOrigin = strings.Replace(srv.URL, "http://127.0.0.1:", "http://localhost:", 1)
	parsedURL, _ := url.Parse(srvOrigin)
	srvRPID = parsedURL.Hostname()

	bridge, keyInfo, _ := setupVaultPasskeyForTest(t, srvOrigin)
	ownerKey = keyInfo
	manifest = mcrypto.Manifest{
		Format:    mcrypto.ReleaseFormat,
		Number:    updateNumber,
		Created:   uint64(time.Now().Unix()),
		Hub:       srvOrigin,
		OwnerKeys: []mcrypto.OwnerKey{ownerKey},
		Sources: []mcrypto.Source{
			{ID: mcrypto.SourceID{Kind: "knowledge"}, Commit: strings.Repeat("1", 40), Tree: strings.Repeat("2", 40)},
		},
	}
	mBytes, _ = json.Marshal(manifest)
	mDigest = sha256.Sum256(mBytes)

	d, openCount, _ := newTestDesktopAppForPasskey(t, srvOrigin, bridge)
	d.openSendReviewModal("Sign update", srvOrigin+"/settings#updates")

	waitUntil(t, 3*time.Second, "direct-sign modal ready", func() bool {
		d.mu.RLock()
		defer d.mu.RUnlock()
		return d.modalMode == authModalSendReview && d.sendReview != nil && !d.sendReview.loading
	})

	d.mu.RLock()
	sr := d.sendReview.clone()
	d.mu.RUnlock()
	if sr.code != fmt.Sprintf("%x", mDigest[:4]) {
		t.Fatalf("derived 4-byte check code = %q, want %x", sr.code, mDigest[:4])
	}
	if sr.review != nil {
		t.Fatal("expected nil structured review for direct-sign ready flow")
	}
	if !sr.hasLocalCredential {
		t.Fatal("expected hasLocalCredential=true")
	}

	d.startSendReviewSign(sr.gen)
	waitUntil(t, 4*time.Second, "direct-sign finish", func() bool {
		d.mu.RLock()
		defer d.mu.RUnlock()
		return d.modalMode == authModalNone && finishOK.Load()
	})
	if openCount.Load() != 0 {
		t.Fatalf("expected 0 browser opens, got %d", openCount.Load())
	}
}

// 4. nothing == true closes modal cleanly and toasts "Your machines already have everything."
func TestSendReviewNothingToSendClosesAndToasts(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ui/csrf":
			writeTestJSON(t, w, map[string]any{"csrf": "csrf-nothing"})
		case "/send/start":
			writeTestJSON(t, w, map[string]any{
				"nothing": true,
				"message": "Your machines already have everything.",
				"next":    "/settings",
			})
		case "/api/ui/screen":
			writeTestJSON(t, w, coreui.Screen{Route: "/settings"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	d, openCount, _ := newTestDesktopAppForPasskey(t, srv.URL, &mockPasskeyIPC{})
	d.openSendReviewModal("Sign update", srv.URL+"/settings#updates")

	waitUntil(t, 3*time.Second, "modal closed with nothing-to-send toast", func() bool {
		d.mu.RLock()
		defer d.mu.RUnlock()
		return d.modalMode == authModalNone && d.toastText != ""
	})

	d.mu.RLock()
	toast := d.toastText
	isErr := d.toastIsErr
	d.mu.RUnlock()
	if isErr || toast != "Your machines already have everything." {
		t.Fatalf("toast = (%q, isErr=%v), want (\"Your machines already have everything.\", false)", toast, isErr)
	}
	if openCount.Load() != 0 {
		t.Fatalf("expected 0 browser opens, got %d", openCount.Load())
	}
}

// 5. HasCredential == false renders "Enroll this device" + "Review & sign in browser" fallback cleanly.
func TestSendReviewNoLocalCredentialOffersEnrollAndBrowser(t *testing.T) {
	shaper, err := NewShaper()
	if err != nil {
		t.Fatal(err)
	}
	var confirmEnrolHit atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ui/csrf":
			writeTestJSON(t, w, map[string]any{"csrf": "csrf-nocred"})
		case "/send/start":
			writeTestJSON(t, w, map[string]any{
				"id":        "pending-nocred-1234",
				"pending":   "pending-nocred-1234",
				"number":    12,
				"challenge": mcrypto.EncodeBase64URL([]byte{0xde, 0xad, 0xbe, 0xef, 1, 2, 3, 4}),
				"rpId":      "127.0.0.1",
				"summary":   "Update 12 · 1 skill",
			})
		case "/auth/confirm/start":
			var req struct {
				Action string `json:"action"`
			}
			decodeTestJSON(t, r, &req)
			if req.Action == "enrol" {
				confirmEnrolHit.Store(true)
			}
			w.WriteHeader(http.StatusBadRequest)
			writeTestJSON(t, w, map[string]string{"error": "stop-here"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	mockIPC := &mockPasskeyIPC{
		handler: func(method, _ string, _ json.RawMessage) (json.RawMessage, error) {
			if method == "passkey_status" {
				return json.Marshal(PasskeyStatus{
					Available:     true,
					HasCredential: false,
					Backend:       "encrypted-vault",
				})
			}
			return nil, errors.New("unexpected method: " + method)
		},
	}

	d, openCount, lastOpened := newTestDesktopAppForPasskey(t, srv.URL, mockIPC)
	d.lightTh = NewTheme(shaper, false)
	d.darkTh = NewTheme(shaper, true)
	d.themeMode = ThemeDark
	d.screen = buildTestNavScreen("/settings")

	d.openSendReviewModal("Sign update", srv.URL+"/settings#updates")
	waitUntil(t, 3*time.Second, "no-credential modal ready", func() bool {
		d.mu.RLock()
		defer d.mu.RUnlock()
		return d.modalMode == authModalSendReview && d.sendReview != nil && !d.sendReview.loading
	})

	d.mu.RLock()
	sr := d.sendReview.clone()
	d.mu.RUnlock()
	if sr.hasLocalCredential || !sr.passkeyAvailable {
		t.Fatalf("unexpected passkey flags: available=%v hasCred=%v", sr.passkeyAvailable, sr.hasLocalCredential)
	}

	// Render frame and click secondary "Review & sign in browser" button.
	var router input.Router
	var ops op.Ops
	vp := image.Pt(1280, 760)
	render := func() {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Now:         time.Now(),
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(vp),
			Source:      router.Source(),
		}
		d.layoutFrame(gtx)
		router.Frame(&ops)
	}
	render()
	var secPt f32.Point
	for y := 340; y < 560 && secPt == (f32.Point{}); y += 6 {
		for x := 380; x < 900; x += 12 {
			pt := f32.Pt(float32(x), float32(y))
			router.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: pt})
			render()
			if d.sendReviewBrowserBtn.Hovered() {
				secPt = pt
				break
			}
		}
	}
	if secPt == (f32.Point{}) {
		t.Fatal("Review & sign in browser secondary button was not hoverable when HasCredential==false")
	}
	router.Queue(
		pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: secPt},
		pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: secPt},
	)
	render()
	if openCount.Load() != 1 || lastOpened.Load() != srv.URL+"/settings#updates" {
		t.Fatalf("browser fallback open = (%d, %v), want (1, %s/settings#updates)", openCount.Load(), lastOpened.Load(), srv.URL)
	}

	// Re-open and click primary "Enroll this device" button -> invokes startDesktopPasskeyEnrol().
	d.openSendReviewModal("Sign update", srv.URL+"/settings#updates")
	waitUntil(t, 3*time.Second, "re-opened no-credential modal ready", func() bool {
		d.mu.RLock()
		defer d.mu.RUnlock()
		return d.modalMode == authModalSendReview && d.sendReview != nil && !d.sendReview.loading
	})
	render()
	var primPt f32.Point
	for y := 340; y < 560 && primPt == (f32.Point{}); y += 6 {
		for x := 380; x < 900; x += 12 {
			pt := f32.Pt(float32(x), float32(y))
			router.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: pt})
			render()
			if d.modalPrimaryBtn.Hovered() {
				primPt = pt
				break
			}
		}
	}
	if primPt == (f32.Point{}) {
		t.Fatal("Enroll this device primary button was not hoverable when HasCredential==false")
	}
	router.Queue(
		pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: primPt},
		pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: primPt},
	)
	render()
	waitUntil(t, 3*time.Second, "enrol confirm start triggered", confirmEnrolHit.Load)
}

// 6. ErrPasskeyCancelled (including "Passkey prompt was closed.") stops signing cleanly,
// keeps modal open & responsive, shows subtle cancel note, and opens 0 browsers.
func TestSendReviewPasskeyCancelledKeepsModalUsable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ui/csrf":
			writeTestJSON(t, w, map[string]any{"csrf": "csrf-cancel"})
		case "/send/start":
			writeTestJSON(t, w, map[string]any{
				"id":        "pending-cancel-1234",
				"pending":   "pending-cancel-1234",
				"number":    21,
				"challenge": mcrypto.EncodeBase64URL([]byte{1, 2, 3, 4, 5, 6, 7, 8}),
				"rpId":      "127.0.0.1",
				"summary":   "Update 21 · 1 hook",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	mockIPC := &mockPasskeyIPC{
		handler: func(method, _ string, _ json.RawMessage) (json.RawMessage, error) {
			switch method {
			case "passkey_status":
				return json.Marshal(PasskeyStatus{Available: true, HasCredential: true, Backend: "encrypted-vault"})
			case "passkey_get":
				return nil, &ipc.RPCError{
					Code:    "not_allowed",
					DOMName: "NotAllowedError",
					Msg:     "Passkey prompt was closed.",
				}
			default:
				return nil, errors.New("unexpected method")
			}
		},
	}

	d, openCount, _ := newTestDesktopAppForPasskey(t, srv.URL, mockIPC)
	d.openSendReviewModal("Sign update", srv.URL+"/settings#updates")

	waitUntil(t, 3*time.Second, "modal loaded for cancel test", func() bool {
		d.mu.RLock()
		defer d.mu.RUnlock()
		return d.modalMode == authModalSendReview && d.sendReview != nil && !d.sendReview.loading
	})

	d.mu.RLock()
	gen := d.sendReview.gen
	d.mu.RUnlock()
	d.startSendReviewSign(gen)

	waitUntil(t, 3*time.Second, "signing cancelled cleanly", func() bool {
		d.mu.RLock()
		defer d.mu.RUnlock()
		return d.sendReview != nil && !d.sendReview.signing && d.sendReview.cancelNote != ""
	})

	d.mu.RLock()
	mode := d.modalMode
	sr := d.sendReview.clone()
	d.mu.RUnlock()
	if mode != authModalSendReview {
		t.Fatalf("modal closed unexpectedly after cancel: mode=%v", mode)
	}
	if sr.signErr != "" || !strings.Contains(strings.ToLower(sr.cancelNote), "cancelled") {
		t.Fatalf("unexpected cancel state: signErr=%q cancelNote=%q", sr.signErr, sr.cancelNote)
	}
	if openCount.Load() != 0 {
		t.Fatalf("expected 0 browser opens on cancel, got %d", openCount.Load())
	}
}

// 7. Real Gio frame rendering tests at 1280x760 and 720x760 (Light & Dark) covering
// scrollable change cards, primary Sign click, Cancel click, and Esc dismiss.
func TestSendReviewModalGioRenderAndInteractions(t *testing.T) {
	shaper, err := NewShaper()
	if err != nil {
		t.Fatal(err)
	}

	var longDiff []SendReviewDiffLine
	longDiff = append(longDiff, SendReviewDiffLine{Class: "hunk", Text: "@@ -1,3 +1,40 @@"})
	for i := 0; i < 36; i++ {
		longDiff = append(longDiff, SendReviewDiffLine{Class: "add", Text: fmt.Sprintf("+echo line-%02d", i)})
	}

	sampleReview := &SendReviewPayload{
		ID:        "render-token-1234",
		Number:    88,
		Code:      "a1b2c3d4",
		Summary:   "Update 88 · 1 client build, 1 hook, 1 MCP server",
		Note:      "Public skills reach your machines after you push them.",
		NeedsLook: true,
		Keys: []SendReviewKeyRow{
			{Added: true, Text: "Workstation (Desktop)"},
		},
		Builds: []SendReviewBuildRow{
			{Target: "linux-x86_64", Text: "sha256:0123456789abcdef0123456789abcdef"},
			{Target: "macos-aarch64", Text: "sha256:fedcba9876543210fedcba9876543210"},
		},
		Hooks: []SendReviewHookRow{
			{
				New:         true,
				Name:        "guard-secrets",
				When:        "PreToolUse",
				Matcher:     "Write|Edit",
				NotRunnable: true,
				Carries:     []string{"helper.sh"},
				Diff:        longDiff,
			},
		},
		MCP: []SendReviewMCPRow{
			{
				New:         true,
				Name:        "internal-wiki",
				Description: "Company docs over gateway",
				Flag:        "Runs on the hub.",
				Facts: []SendReviewFactPair{
					{Key: "Kind", Value: "hub: runs on the hub"},
					{Key: "Key", Value: "wiki-token from keystore"},
				},
			},
		},
		Flagged: []SendReviewFlaggedFile{
			{
				Name: "skills/deploy/SKILL.md",
				Risk: SendReviewRisk{
					Summary: "1 warning",
					Items: []SendReviewRiskLine{
						{Place: "line 9", Label: "Network fetch", Reason: "Contains curl command"},
					},
				},
			},
		},
		Others: &SendReviewOthers{
			Line:  "15 other files",
			Names: []string{"a.md", "b.md", "c.md", "d.md", "e.md", "f.md", "g.md", "h.md", "i.md", "j.md", "k.md", "l.md", "m.md", "n.md", "o.md"},
		},
	}

	var startSignHit atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ui/csrf":
			writeTestJSON(t, w, map[string]any{"csrf": "csrf-render"})
		case "/send/start":
			startSignHit.Store(true)
			writeTestJSON(t, w, map[string]any{
				"id":        "render-token-1234",
				"pending":   "render-token-1234",
				"number":    88,
				"challenge": mcrypto.EncodeBase64URL([]byte{0xa1, 0xb2, 0xc3, 0xd4, 1, 2, 3, 4}),
				"rpId":      "127.0.0.1",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	mockIPC := &mockPasskeyIPC{
		handler: func(method, _ string, _ json.RawMessage) (json.RawMessage, error) {
			switch method {
			case "passkey_status":
				return json.Marshal(PasskeyStatus{Available: true, HasCredential: true, Backend: "secure-enclave"})
			case "passkey_get":
				return nil, ErrPasskeyCancelled
			default:
				return nil, errors.New("unexpected")
			}
		},
	}

	newRenderedApp := func(mode ThemeMode) *DesktopApp {
		d, _, _ := newTestDesktopAppForPasskey(t, srv.URL, mockIPC)
		d.lightTh = NewTheme(shaper, false)
		d.darkTh = NewTheme(shaper, true)
		d.themeMode = mode
		d.screen = buildTestNavScreen("/settings")
		d.mu.Lock()
		gen := d.bumpAuthGenLocked()
		d.modalMode = authModalSendReview
		d.modalTitle = "SIGN UPDATE WITH PASSKEY"
		d.modalURL = srv.URL + "/send/review/render-token-1234"
		d.sendReview = &sendReviewState{
			gen:                gen,
			fallbackURL:        srv.URL + "/send/review/render-token-1234",
			nextRoute:          "/settings",
			backRoute:          "/settings",
			pendingID:          sampleReview.ID,
			number:             sampleReview.Number,
			code:               sampleReview.Code,
			summary:            sampleReview.Summary,
			note:               sampleReview.Note,
			needsReviewFetch:   true,
			review:             sampleReview,
			passkeyAvailable:   true,
			hasLocalCredential: true,
			backendLabel:       "Touch ID",
		}
		d.mu.Unlock()
		return d
	}

	for _, vp := range []image.Point{{X: 1280, Y: 760}, {X: 720, Y: 760}} {
		for _, mode := range []ThemeMode{ThemeLight, ThemeDark} {
			d := newRenderedApp(mode)
			var router input.Router
			var ops op.Ops
			gtx := layout.Context{
				Ops:         &ops,
				Now:         time.Now(),
				Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
				Constraints: layout.Exact(vp),
				Source:      router.Source(),
			}
			d.layoutFrame(gtx)
			router.Frame(&ops)
		}
	}

	// Test primary Sign click, Cancel click, and Esc key on 1280x760.
	d := newRenderedApp(ThemeDark)
	var router input.Router
	var ops op.Ops
	vp := image.Pt(1280, 760)
	render := func() {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Now:         time.Now(),
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(vp),
			Source:      router.Source(),
		}
		d.layoutFrame(gtx)
		router.Frame(&ops)
	}
	render()

	// Find and click Primary Sign button.
	var signPt f32.Point
	for y := 540; y < 740 && signPt == (f32.Point{}); y += 6 {
		for x := 370; x < 760; x += 14 {
			pt := f32.Pt(float32(x), float32(y))
			router.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: pt})
			render()
			if d.modalPrimaryBtn.Hovered() {
				signPt = pt
				break
			}
		}
	}
	if signPt == (f32.Point{}) {
		t.Fatal("primary Sign & Send button was not hoverable")
	}
	router.Queue(
		pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: signPt},
		pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: signPt},
	)
	render()
	waitUntil(t, 3*time.Second, "primary Sign click triggered StartSend", startSignHit.Load)
	waitUntil(t, 3*time.Second, "cancelled sign settled back to idle", func() bool {
		d.mu.RLock()
		defer d.mu.RUnlock()
		return d.sendReview != nil && !d.sendReview.signing
	})

	// Find and click Cancel button.
	render()
	var cancelPt f32.Point
	for y := 540; y < 740 && cancelPt == (f32.Point{}); y += 6 {
		for x := 760; x < 920; x += 10 {
			pt := f32.Pt(float32(x), float32(y))
			router.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: pt})
			render()
			if d.modalCancelBtn.Hovered() {
				cancelPt = pt
				break
			}
		}
	}
	if cancelPt == (f32.Point{}) {
		t.Fatal("Cancel button was not hoverable")
	}
	router.Queue(
		pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: cancelPt},
		pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: cancelPt},
	)
	render()
	d.mu.RLock()
	afterCancel := d.modalMode
	d.mu.RUnlock()
	if afterCancel != authModalNone {
		t.Fatalf("modalMode after Cancel click = %v, want authModalNone", afterCancel)
	}

	// Test Esc key closes modal cleanly.
	d2 := newRenderedApp(ThemeLight)
	var r2 input.Router
	render2 := func() {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Now:         time.Now(),
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(vp),
			Source:      r2.Source(),
		}
		d2.layoutFrame(gtx)
		r2.Frame(&ops)
	}
	render2()
	r2.Queue(key.Event{Name: key.NameEscape, State: key.Press})
	render2()
	d2.mu.RLock()
	afterEsc := d2.modalMode
	d2.mu.RUnlock()
	if afterEsc != authModalNone {
		t.Fatalf("modalMode after Esc = %v, want authModalNone", afterEsc)
	}
}

// 8. StartSend / FetchSendReview network failures fall back cleanly to offering
// "Review & sign in browser" (validated send_review_url) + "Cancel".
func TestSendReviewNetworkFailuresFallBackToBrowser(t *testing.T) {
	shaper, err := NewShaper()
	if err != nil {
		t.Fatal(err)
	}

	t.Run("fetch-send-review-500", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/ui/csrf":
				writeTestJSON(t, w, map[string]any{"csrf": "csrf-netfail"})
			case "/send/start":
				writeTestJSON(t, w, map[string]any{
					"review": "/send/review/review-netfail-token-1",
				})
			case "/api/ui/send/review/review-netfail-token-1":
				w.WriteHeader(http.StatusInternalServerError)
				writeTestJSON(t, w, map[string]string{"error": "temporary store error"})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		d, openCount, lastOpened := newTestDesktopAppForPasskey(t, srv.URL, &mockPasskeyIPC{})
		d.lightTh = NewTheme(shaper, false)
		d.darkTh = NewTheme(shaper, true)
		d.themeMode = ThemeLight
		d.screen = buildTestNavScreen("/settings")

		wantURL := srv.URL + "/settings#updates"
		d.openSendReviewModal("Sign update", wantURL)

		waitUntil(t, 3*time.Second, "fallback browser mode after FetchSendReview 500", func() bool {
			d.mu.RLock()
			defer d.mu.RUnlock()
			return d.modalMode == authModalSendReview && d.sendReview != nil && !d.sendReview.loading && d.sendReview.loadErr != ""
		})

		// Primary button in fallback mode must open validated send_review_url.
		var router input.Router
		var ops op.Ops
		vp := image.Pt(1280, 760)
		render := func() {
			ops.Reset()
			gtx := layout.Context{
				Ops:         &ops,
				Now:         time.Now(),
				Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
				Constraints: layout.Exact(vp),
				Source:      router.Source(),
			}
			d.layoutFrame(gtx)
			router.Frame(&ops)
		}
		render()
		var btnPt f32.Point
		for y := 300; y < 560 && btnPt == (f32.Point{}); y += 6 {
			for x := 380; x < 800; x += 14 {
				pt := f32.Pt(float32(x), float32(y))
				router.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: pt})
				render()
				if d.modalPrimaryBtn.Hovered() {
					btnPt = pt
					break
				}
			}
		}
		if btnPt == (f32.Point{}) {
			t.Fatal("Review & sign in browser fallback button was not hoverable")
		}
		router.Queue(
			pointer.Event{Kind: pointer.Press, Source: pointer.Mouse, Buttons: pointer.ButtonPrimary, Position: btnPt},
			pointer.Event{Kind: pointer.Release, Source: pointer.Mouse, Position: btnPt},
		)
		render()
		if openCount.Load() != 1 || lastOpened.Load() != wantURL {
			t.Fatalf("fallback open = (%d, %v), want (1, %q)", openCount.Load(), lastOpened.Load(), wantURL)
		}
		d.mu.RLock()
		closed := d.modalMode == authModalNone
		d.mu.RUnlock()
		if !closed {
			t.Fatal("expected modal closed after fallback browser open")
		}
	})
}

// 9. Concurrency test (run with -race): openSendReviewModal from a background goroutine
// concurrently with layoutSendReviewModal frames on the UI goroutine must have zero
// data races on d.sendReviewList.Position, and must reset Position on the UI goroutine
// whenever sr.gen advances.
func TestSendReviewOpenLayoutConcurrentNoRace(t *testing.T) {
	shaper, err := NewShaper()
	if err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ui/csrf":
			writeTestJSON(t, w, map[string]any{"csrf": "csrf-race"})
		case "/send/start":
			writeTestJSON(t, w, map[string]any{
				"review": "/send/review/race-token-12345",
			})
		case "/api/ui/send/review/race-token-12345":
			writeTestJSON(t, w, SendReviewPayload{
				ID:        "race-token-12345",
				Number:    7,
				Code:      "11223344",
				Summary:   "Update 7 · 1 client build",
				NeedsLook: true,
				Builds: []SendReviewBuildRow{
					{Target: "linux-x86_64", Text: "sha256:abcdef0123456789"},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	mockIPC := &mockPasskeyIPC{
		handler: func(method, _ string, _ json.RawMessage) (json.RawMessage, error) {
			if method == "passkey_status" {
				return json.Marshal(PasskeyStatus{Available: true, HasCredential: true, Backend: "encrypted-vault"})
			}
			return nil, errors.New("unexpected method")
		},
	}

	d, _, _ := newTestDesktopAppForPasskey(t, srv.URL, mockIPC)
	d.lightTh = NewTheme(shaper, false)
	d.darkTh = NewTheme(shaper, true)
	d.themeMode = ThemeDark
	d.screen = buildTestNavScreen("/settings")

	// Simulate scrolled list position before opening a new modal generation.
	d.sendReviewList.Position = layout.Position{First: 2, Offset: 48}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			d.openSendReviewModal("Sign update", srv.URL+"/settings#updates")
			time.Sleep(2 * time.Millisecond)
		}
	}()

	var router input.Router
	var ops op.Ops
	vp := image.Pt(1280, 760)
	for i := 0; i < 40; i++ {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Now:         time.Now(),
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(vp),
			Source:      router.Source(),
		}
		d.layoutFrame(gtx)
		router.Frame(&ops)
		time.Sleep(1 * time.Millisecond)
	}
	wg.Wait()

	// After a final open and one UI frame, the UI goroutine must have reset the list
	// position and tracked the new generation.
	d.sendReviewList.Position = layout.Position{First: 3, Offset: 90}
	d.openSendReviewModal("Sign update", srv.URL+"/settings#updates")
	ops.Reset()
	gtx := layout.Context{
		Ops:         &ops,
		Now:         time.Now(),
		Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
		Constraints: layout.Exact(vp),
		Source:      router.Source(),
	}
	d.layoutFrame(gtx)
	router.Frame(&ops)

	d.mu.RLock()
	wantGen := d.sendReview.gen
	d.mu.RUnlock()
	if d.sendReviewListGen != wantGen {
		t.Fatalf("sendReviewListGen = %d, want %d", d.sendReviewListGen, wantGen)
	}
	if d.sendReviewList.Position.First != 0 || d.sendReviewList.Position.Offset != 0 {
		t.Fatalf("sendReviewList.Position = %+v, want First==0 and Offset==0 after gen change", d.sendReviewList.Position)
	}
}

// 10. Retry after failed POST /send/finish (Hub unconditionally deletes s.sendReview[id]
// before verifying/pushing):
//   - Subtest 1: transient 502 on first finish deletes id1; clicking retry creates fresh
//     id2 via StartSend("") -> FetchSendReview(id2) -> StartSend(id2) -> passkey_get ->
//     FinishSend(id2) and SUCCEEDS cleanly!
//   - Subtest 2: transient 502 on first finish followed by changed manifest digest on id2
//     refreshes the review cards and pauses for user inspection instead of signing blindly.
func TestSendReviewRetryAfterFailedFinish(t *testing.T) {
	runScenario := func(t *testing.T, changeManifestOnRetry bool) {
		t.Helper()
		const updateNumber = uint64(55)

		type pendingRec struct {
			id             string
			shown          bool
			manifestBytes  []byte
			manifestDigest [32]byte
		}

		var (
			mu          sync.Mutex
			nextSeq     int
			pendingMap  = map[string]*pendingRec{}
			trace       []string
			finishCount int
			verifiedOK  bool
			ownerKey    mcrypto.OwnerKey
			srvOrigin   string
			srvRPID     string
		)
		makeManifest := func(commitChar byte) ([]byte, [32]byte) {
			m := mcrypto.Manifest{
				Format:    mcrypto.ReleaseFormat,
				Number:    updateNumber,
				Created:   1735000000,
				Hub:       srvOrigin,
				OwnerKeys: []mcrypto.OwnerKey{ownerKey},
				Sources: []mcrypto.Source{
					{
						ID:     mcrypto.SourceID{Kind: "knowledge"},
						Commit: strings.Repeat(string(commitChar), 40),
						Tree:   strings.Repeat("b", 40),
					},
				},
				ClientBuilds: map[string]mcrypto.ClientBuild{
					"linux-x86_64": {SHA256: strings.Repeat("c", 64)},
				},
			}
			raw, mErr := json.Marshal(m)
			if mErr != nil {
				t.Fatal(mErr)
			}
			return raw, sha256.Sum256(raw)
		}

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/api/ui/csrf":
				writeTestJSON(t, w, map[string]any{"csrf": "csrf-retry"})
			case r.URL.Path == "/send/start":
				var req struct {
					Next    string `json:"next"`
					Back    string `json:"back"`
					Pending string `json:"pending"`
				}
				decodeTestJSON(t, r, &req)
				mu.Lock()
				defer mu.Unlock()
				if req.Pending == "" {
					nextSeq++
					id := fmt.Sprintf("retry-pending-%02d", nextSeq)
					commitChar := byte('a')
					if changeManifestOnRetry && nextSeq > 1 {
						commitChar = 'f'
					}
					mBytes, mDigest := makeManifest(commitChar)
					pendingMap[id] = &pendingRec{
						id:             id,
						manifestBytes:  mBytes,
						manifestDigest: mDigest,
					}
					trace = append(trace, "start:new:"+id)
					writeTestJSON(t, w, map[string]any{
						"review": "/send/review/" + id,
					})
					return
				}
				rec, ok := pendingMap[req.Pending]
				if !ok {
					trace = append(trace, "start:expired:"+req.Pending)
					w.WriteHeader(http.StatusForbidden)
					writeTestJSON(t, w, map[string]string{"error": "That request expired. Send again."})
					return
				}
				if !rec.shown {
					writeTestJSON(t, w, map[string]any{
						"review": "/send/review/" + rec.id,
					})
					return
				}
				trace = append(trace, "start:challenge:"+rec.id)
				writeTestJSON(t, w, map[string]any{
					"id":        rec.id,
					"pending":   rec.id,
					"number":    updateNumber,
					"challenge": mcrypto.EncodeBase64URL(rec.manifestDigest[:]),
					"rpId":      srvRPID,
					"allowCredentials": []map[string]string{
						{"type": "public-key", "id": ownerKey.CredentialID},
					},
					"userVerification": "required",
					"timeout":          120000,
					"summary":          "Update 55 · 1 client build",
					"next":             "/settings",
				})
			case strings.HasPrefix(r.URL.Path, "/api/ui/send/review/"):
				id := strings.TrimPrefix(r.URL.Path, "/api/ui/send/review/")
				mu.Lock()
				rec, ok := pendingMap[id]
				if !ok {
					mu.Unlock()
					w.WriteHeader(http.StatusNotFound)
					writeTestJSON(t, w, map[string]string{"error": "not found"})
					return
				}
				rec.shown = true
				code := fmt.Sprintf("%x", rec.manifestDigest[:4])
				trace = append(trace, "review:"+id)
				mu.Unlock()
				writeTestJSON(t, w, SendReviewPayload{
					ID:        id,
					Number:    updateNumber,
					Code:      code,
					Summary:   "Update 55 · 1 client build",
					NeedsLook: true,
					Builds: []SendReviewBuildRow{
						{Target: "linux-x86_64", Text: "sha256:cccccc"},
					},
				})
			case r.URL.Path == "/send/finish":
				var req struct {
					Pending    string            `json:"pending"`
					Credential mcrypto.Assertion `json:"credential"`
				}
				decodeTestJSON(t, r, &req)
				mu.Lock()
				rec, ok := pendingMap[req.Pending]
				if !ok {
					mu.Unlock()
					w.WriteHeader(http.StatusForbidden)
					writeTestJSON(t, w, map[string]string{"error": "That request expired. Send again."})
					return
				}
				if !rec.shown {
					mu.Unlock()
					w.WriteHeader(http.StatusForbidden)
					writeTestJSON(t, w, map[string]string{"error": "Review the changes before sending."})
					return
				}
				// Match real handleSendFinish: unconditionally delete pending review before push/verify!
				delete(pendingMap, req.Pending)
				finishCount++
				attempt := finishCount
				trace = append(trace, fmt.Sprintf("finish:%s:attempt%d", req.Pending, attempt))
				mBytes := rec.manifestBytes
				mu.Unlock()

				if attempt == 1 {
					w.WriteHeader(http.StatusBadGateway)
					writeTestJSON(t, w, map[string]string{"error": "Update 55 couldn't be pushed: temporary git error"})
					return
				}
				signed := mcrypto.SignedRelease{
					Number:    updateNumber,
					Manifest:  mcrypto.EncodeBase64URL(mBytes),
					Signature: &req.Credential,
				}
				if _, vErr := mcrypto.VerifyRelease(signed, []mcrypto.OwnerKey{ownerKey}, srvOrigin, srvRPID); vErr != nil {
					w.WriteHeader(http.StatusForbidden)
					writeTestJSON(t, w, map[string]string{"error": "verify failed: " + vErr.Error()})
					return
				}
				mu.Lock()
				verifiedOK = true
				mu.Unlock()
				writeTestJSON(t, w, map[string]any{"ok": true, "number": updateNumber, "next": "/settings"})
			case r.URL.Path == "/api/ui/screen":
				writeTestJSON(t, w, coreui.Screen{Route: "/settings", Title: "Settings"})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		srvOrigin = strings.Replace(srv.URL, "http://127.0.0.1:", "http://localhost:", 1)
		parsedURL, err := url.Parse(srvOrigin)
		if err != nil {
			t.Fatal(err)
		}
		srvRPID = parsedURL.Hostname()

		bridge, keyInfo, _ := setupVaultPasskeyForTest(t, srvOrigin)
		ownerKey = keyInfo

		d, openCount, _ := newTestDesktopAppForPasskey(t, srvOrigin, bridge)
		d.openSendReviewModal("Sign update", srvOrigin+"/settings#updates")

		waitUntil(t, 4*time.Second, "initial review loaded", func() bool {
			d.mu.RLock()
			defer d.mu.RUnlock()
			return d.modalMode == authModalSendReview && d.sendReview != nil && !d.sendReview.loading && d.sendReview.review != nil
		})

		d.mu.RLock()
		gen := d.sendReview.gen
		d.mu.RUnlock()

		// First attempt fails with 502 after Hub deletes retry-pending-01.
		d.startSendReviewSign(gen)
		waitUntil(t, 5*time.Second, "first finish 502 error settled", func() bool {
			d.mu.RLock()
			defer d.mu.RUnlock()
			return d.sendReview != nil && !d.sendReview.signing && d.sendReview.signErr != ""
		})

		d.mu.RLock()
		afterErr := d.sendReview.clone()
		d.mu.RUnlock()
		if afterErr.pendingID != "" || afterErr.signOptions != nil || !afterErr.needsRefreshAfterFinishErr {
			t.Fatalf("after FinishSend error expected cleared pendingID/signOptions & needsRefreshAfterFinishErr=true; got %+v", afterErr)
		}

		// Click retry: triggers StartSend("") -> FetchSendReview(id2) -> ...
		d.startSendReviewSign(gen)

		if !changeManifestOnRetry {
			waitUntil(t, 5*time.Second, "retry succeeded and modal closed", func() bool {
				d.mu.RLock()
				defer d.mu.RUnlock()
				return d.modalMode == authModalNone && d.toastText != ""
			})
			mu.Lock()
			gotTrace := append([]string(nil), trace...)
			ok := verifiedOK
			mu.Unlock()
			if !ok {
				t.Fatal("expected second finish to verify cleanly")
			}
			wantTrace := []string{
				"start:new:retry-pending-01",
				"review:retry-pending-01",
				"start:challenge:retry-pending-01",
				"finish:retry-pending-01:attempt1",
				"start:new:retry-pending-02",
				"review:retry-pending-02",
				"start:challenge:retry-pending-02",
				"finish:retry-pending-02:attempt2",
			}
			if strings.Join(gotTrace, ",") != strings.Join(wantTrace, ",") {
				t.Fatalf("retry trace = %v, want %v", gotTrace, wantTrace)
			}
		} else {
			waitUntil(t, 5*time.Second, "changed review refreshed and paused for inspection", func() bool {
				d.mu.RLock()
				defer d.mu.RUnlock()
				return d.sendReview != nil && !d.sendReview.signing && d.sendReview.pendingID == "retry-pending-02"
			})
			d.mu.RLock()
			paused := d.sendReview.clone()
			mode := d.modalMode
			d.mu.RUnlock()
			if mode != authModalSendReview || paused.needsRefreshAfterFinishErr || paused.cancelNote == "" {
				t.Fatalf("expected modal paused with refreshed review notice, got mode=%v sr=%+v", mode, paused)
			}
			// Now user signs the refreshed review.
			d.startSendReviewSign(gen)
			waitUntil(t, 5*time.Second, "refreshed review signed and closed", func() bool {
				d.mu.RLock()
				defer d.mu.RUnlock()
				return d.modalMode == authModalNone && d.toastText != ""
			})
			mu.Lock()
			ok := verifiedOK
			mu.Unlock()
			if !ok {
				t.Fatal("expected refreshed review finish to verify cleanly")
			}
		}
		if openCount.Load() != 0 {
			t.Fatalf("expected 0 browser opens, got %d", openCount.Load())
		}
	}

	t.Run("transient-502-same-review-succeeds", func(t *testing.T) {
		runScenario(t, false)
	})
	t.Run("transient-502-changed-review-pauses-for-inspection", func(t *testing.T) {
		runScenario(t, true)
	})
}

// 11. Short-viewport guard: maxListH never overshoots available height so footer buttons
// stay visible and clickable even on a short 600x360 window.
func TestSendReviewModalShortViewportFooterNotClipped(t *testing.T) {
	shaper, err := NewShaper()
	if err != nil {
		t.Fatal(err)
	}
	var longDiff []SendReviewDiffLine
	for i := 0; i < 30; i++ {
		longDiff = append(longDiff, SendReviewDiffLine{Class: "add", Text: fmt.Sprintf("+line-%02d", i)})
	}
	d, _, _ := newTestDesktopAppForPasskey(t, "http://127.0.0.1:9999", &mockPasskeyIPC{})
	d.lightTh = NewTheme(shaper, false)
	d.darkTh = NewTheme(shaper, true)
	d.themeMode = ThemeDark
	d.screen = buildTestNavScreen("/settings")
	d.mu.Lock()
	gen := d.bumpAuthGenLocked()
	d.modalMode = authModalSendReview
	d.modalTitle = "SIGN UPDATE WITH PASSKEY"
	d.sendReview = &sendReviewState{
		gen:                gen,
		fallbackURL:        "http://127.0.0.1:9999/send/review/short-vp-token-1",
		nextRoute:          "/settings",
		backRoute:          "/settings",
		pendingID:          "short-vp-token-1",
		number:             14,
		code:               "1234abcd",
		summary:            "Update 14 · 1 hook changed",
		needsReviewFetch:   true,
		passkeyAvailable:   true,
		hasLocalCredential: true,
		backendLabel:       "Passkey",
		review: &SendReviewPayload{
			ID:        "short-vp-token-1",
			Number:    14,
			Code:      "1234abcd",
			Summary:   "Update 14 · 1 hook changed",
			NeedsLook: true,
			Hooks:     []SendReviewHookRow{{New: true, Name: "hook-a", Diff: longDiff}},
		},
	}
	d.mu.Unlock()

	var router input.Router
	var ops op.Ops
	vp := image.Pt(600, 360)
	render := func() {
		ops.Reset()
		gtx := layout.Context{
			Ops:         &ops,
			Now:         time.Now(),
			Metric:      unit.Metric{PxPerDp: 1, PxPerSp: 1},
			Constraints: layout.Exact(vp),
			Source:      router.Source(),
		}
		d.layoutFrame(gtx)
		router.Frame(&ops)
	}
	render()

	var cancelHover bool
	for y := 240; y < 358 && !cancelHover; y += 4 {
		for x := 360; x < 580; x += 8 {
			router.Queue(pointer.Event{Kind: pointer.Move, Source: pointer.Mouse, Position: f32.Pt(float32(x), float32(y))})
			render()
			if d.modalCancelBtn.Hovered() {
				cancelHover = true
				break
			}
		}
	}
	if !cancelHover {
		t.Fatal("Cancel footer button was clipped outside short 600x360 viewport")
	}
}

func TestSendReviewPrimaryLabel(t *testing.T) {
	cases := []struct {
		name         string
		sr           sendReviewState
		canLocalSign bool
		canEnroll    bool
		want         string
	}{
		{
			name:         "local-sign-touch-id",
			sr:           sendReviewState{backendLabel: "Touch ID"},
			canLocalSign: true,
			want:         "Sign & Send",
		},
		{
			name:         "local-sign-fingerprint",
			sr:           sendReviewState{backendLabel: "Fingerprint"},
			canLocalSign: true,
			want:         "Sign & Send",
		},
		{
			name:         "local-sign-passkey-pin",
			sr:           sendReviewState{backendLabel: "Passkey PIN"},
			canLocalSign: true,
			want:         "Sign & Send",
		},
		{
			name:         "local-sign-empty-backend",
			sr:           sendReviewState{},
			canLocalSign: true,
			want:         "Sign & Send",
		},
		{
			name:         "local-sign-in-flight",
			sr:           sendReviewState{signing: true, backendLabel: "Fingerprint"},
			canLocalSign: true,
			want:         "Signing…",
		},
		{
			name:         "local-sign-needs-refresh",
			sr:           sendReviewState{needsRefreshAfterFinishErr: true, backendLabel: "Fingerprint"},
			canLocalSign: true,
			want:         "Refresh & sign again",
		},
		{
			name:      "can-enroll",
			canEnroll: true,
			want:      "Enroll this device",
		},
		{
			name: "browser-fallback",
			want: "Review & sign in browser",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := sendReviewPrimaryLabel(tc.sr, tc.canLocalSign, tc.canEnroll); got != tc.want {
				t.Errorf("sendReviewPrimaryLabel() = %q, want %q", got, tc.want)
			}
		})
	}
}
