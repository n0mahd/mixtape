//go:build unix

package nativeui

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/desktop/internal/ipc"
	"github.com/n0mahd/mixtape/desktop/internal/passkey"
	"github.com/n0mahd/mixtape/desktop/internal/policy"
	coreui "github.com/n0mahd/mixtape/internal/core/ui"
	mcrypto "github.com/n0mahd/mixtape/internal/crypto"
)

type mockPasskeyIPC struct {
	mu      sync.Mutex
	calls   []mockIPCCall
	handler func(method, pageURL string, params json.RawMessage) (json.RawMessage, error)
}

type mockIPCCall struct {
	Method  string
	PageURL string
	Params  json.RawMessage
}

func (m *mockPasskeyIPC) Call(method, pageURL string, params json.RawMessage) (json.RawMessage, error) {
	m.mu.Lock()
	cp := make(json.RawMessage, len(params))
	copy(cp, params)
	m.calls = append(m.calls, mockIPCCall{Method: method, PageURL: pageURL, Params: cp})
	h := m.handler
	m.mu.Unlock()
	if h == nil {
		return nil, ErrPasskeyIPCUnavailable
	}
	return h(method, pageURL, params)
}

func writeTestJSON(t *testing.T, w http.ResponseWriter, v any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		t.Errorf("encode JSON response: %v", err)
	}
}

func decodeTestJSON(t *testing.T, r *http.Request, dst any) {
	t.Helper()
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		t.Errorf("decode JSON request: %v", err)
	}
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func newTestDesktopAppForPasskey(t *testing.T, srvURL string, ipcCaller DaemonIPC) (*DesktopApp, *atomic.Int32, *atomic.Value) {
	t.Helper()
	hc, err := NewHubClient(srvURL, "test-client", nil)
	if err != nil {
		t.Fatalf("NewHubClient: %v", err)
	}
	t.Cleanup(hc.Close)

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	var openCount atomic.Int32
	var lastOpened atomic.Value
	lastOpened.Store("")

	var pkClient *PasskeyClient
	if ipcCaller != nil {
		pkClient = NewPasskeyClient(ipcCaller, srvURL)
	}

	d := &DesktopApp{
		cfg:      RunConfig{WindowMode: policy.ModeHub, HubOrigin: srvURL},
		hub:      hc,
		passkeys: pkClient,
		renderer: &ScreenRenderer{},
		machine:  NewThisMachineView(nil, "", "", false, nil),
		route:    "/settings",
		screen: coreui.Screen{
			Route: "/settings",
			Kind:  "settings",
			Title: "Settings",
		},
		hasScreen: true,
		openExternalFn: func(u string) error {
			openCount.Add(1)
			lastOpened.Store(u)
			return nil
		},
		ctx:    ctx,
		cancel: cancel,
	}
	return d, &openCount, &lastOpened
}

func TestBackendActionLabelAndPageURLPolicy(t *testing.T) {
	cases := map[string]string{
		"secure-enclave":      "Touch ID",
		"macos-touch-id":      "Touch ID",
		"linux-polkit-helper": "Fingerprint",
		"encrypted-vault":     "Passkey PIN",
		"":                    "Passkey",
		"unknown":             "Passkey",
	}
	for in, want := range cases {
		if got := backendActionLabel(in); got != want {
			t.Errorf("backendActionLabel(%q) = %q, want %q", in, got, want)
		}
	}

	pc := NewPasskeyClient(&mockPasskeyIPC{}, "https://hub.example.test:7443")
	if got, err := pc.passkeyPageURL("/settings"); err != nil || got != "https://hub.example.test:7443/settings" {
		t.Fatalf("passkeyPageURL(/settings) = (%q, %v)", got, err)
	}
	// Untrusted artifact and board preview routes must fall back to /settings.
	for _, untrusted := range []string{"/a/demo/index.html", "/s/tok/page", "/board/preview/m1/x.html"} {
		got, err := pc.passkeyPageURL(untrusted)
		if err != nil || got != "https://hub.example.test:7443/settings" {
			t.Fatalf("passkeyPageURL(%q) = (%q, %v), want fallback to /settings", untrusted, got, err)
		}
	}

	// Nil IPC returns ErrPasskeyIPCUnavailable.
	var nilClient *PasskeyClient
	if _, err := nilClient.Status("/settings", nil); !errors.Is(err, ErrPasskeyIPCUnavailable) {
		t.Fatalf("nilClient.Status err = %v, want ErrPasskeyIPCUnavailable", err)
	}
}

// 1. Local startUnlockFlow completes in-app via passkey_get + /auth/confirm/finish WITHOUT calling OpenBrowser.
func TestStartUnlockFlowInAppWithoutBrowser(t *testing.T) {
	var (
		confirmFinishFlow atomic.Value
		actionGrant       atomic.Value
		actionCompleted   atomic.Bool
	)
	confirmFinishFlow.Store("")
	actionGrant.Store("")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ui/csrf":
			writeTestJSON(t, w, map[string]any{"csrf": "csrf-1"})
		case "/auth/confirm/start":
			if r.Header.Get("X-Mixtape-CSRF") != "csrf-1" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			writeTestJSON(t, w, map[string]any{
				"flow": "confirm-flow-1",
				"options": map[string]any{
					"publicKey": map[string]any{
						"challenge": "Y2hhbGxlbmdlLTE",
						"rpId":      "127.0.0.1",
						"allowCredentials": []map[string]string{
							{"type": "public-key", "id": "cred-local-1"},
						},
						"userVerification": "required",
					},
				},
			})
		case "/auth/confirm/finish":
			var req struct {
				Flow       string                      `json:"flow"`
				Credential WebAuthnPublicKeyCredential `json:"credential"`
			}
			decodeTestJSON(t, r, &req)
			if req.Credential.ID != "cred-local-1" || req.Credential.Response.Signature != "sig-1" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			confirmFinishFlow.Store(req.Flow)
			writeTestJSON(t, w, map[string]string{"grant": "grant-local-1"})
		case "/api/ui/action":
			var req struct {
				Action string `json:"action"`
				Grant  string `json:"grant"`
			}
			decodeTestJSON(t, r, &req)
			actionGrant.Store(req.Grant)
			actionCompleted.Store(true)
			writeTestJSON(t, w, ActionResult{OK: true, Message: "Saved."})
		case "/api/ui/screen":
			writeTestJSON(t, w, coreui.Screen{Route: "/settings", Title: "Settings"})
		case "/auth/app/confirm/start":
			t.Errorf("unexpected browser fallback POST /auth/app/confirm/start")
			w.WriteHeader(http.StatusInternalServerError)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	mockIPC := &mockPasskeyIPC{
		handler: func(method, _ string, params json.RawMessage) (json.RawMessage, error) {
			switch method {
			case "passkey_status":
				var p struct {
					AllowIDs []string `json:"allowIds"`
				}
				if err := json.Unmarshal(params, &p); err != nil {
					return nil, err
				}
				if len(p.AllowIDs) != 1 || p.AllowIDs[0] != "cred-local-1" {
					t.Errorf("passkey_status allowIds = %v, want [cred-local-1]", p.AllowIDs)
				}
				return json.Marshal(PasskeyStatus{
					Available:     true,
					HasCredential: true,
					Backend:       "encrypted-vault",
				})
			case "passkey_get":
				return json.Marshal(PasskeyGetResponse{
					ID:    "cred-local-1",
					RawID: "cred-local-1",
					Type:  "public-key",
					Response: PasskeyAssertionResponse{
						AuthenticatorData: "auth-1",
						ClientDataJSON:    "client-1",
						Signature:         "sig-1",
					},
				})
			default:
				return nil, errors.New("unexpected method: " + method)
			}
		},
	}

	d, openCount, _ := newTestDesktopAppForPasskey(t, srv.URL, mockIPC)
	d.startUnlockFlow("set_key", "Confirm saving key.", &pendingMutation{
		act: coreui.Action{ID: "set_mcp_secret"},
	})

	waitUntil(t, 3*time.Second, "in-app unlock action completion", actionCompleted.Load)
	if openCount.Load() != 0 {
		t.Fatalf("expected 0 browser opens, got %d", openCount.Load())
	}
	if confirmFinishFlow.Load() != "confirm-flow-1" {
		t.Fatalf("confirm finish flow = %v, want confirm-flow-1", confirmFinishFlow.Load())
	}
	if actionGrant.Load() != "grant-local-1" {
		t.Fatalf("retried action grant = %v, want grant-local-1", actionGrant.Load())
	}
}

// 1b. Immediate grant from /auth/confirm/start completes with zero passkey prompt and zero browser open.
func TestStartUnlockFlowImmediateGrantSkipsPrompt(t *testing.T) {
	var actionGrant atomic.Value
	var actionDone atomic.Bool
	actionGrant.Store("")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ui/csrf":
			writeTestJSON(t, w, map[string]any{"csrf": "csrf-imm"})
		case "/auth/confirm/start":
			writeTestJSON(t, w, map[string]string{"grant": "grant-immediate"})
		case "/api/ui/action":
			var req struct {
				Grant string `json:"grant"`
			}
			decodeTestJSON(t, r, &req)
			actionGrant.Store(req.Grant)
			actionDone.Store(true)
			writeTestJSON(t, w, ActionResult{OK: true})
		case "/api/ui/screen":
			writeTestJSON(t, w, coreui.Screen{Route: "/settings"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	mockIPC := &mockPasskeyIPC{
		handler: func(method, _ string, _ json.RawMessage) (json.RawMessage, error) {
			t.Errorf("unexpected IPC call %s when immediate grant was returned", method)
			return nil, errors.New("unexpected")
		},
	}

	d, openCount, _ := newTestDesktopAppForPasskey(t, srv.URL, mockIPC)
	d.startUnlockFlow("set_key", "Save key", &pendingMutation{act: coreui.Action{ID: "set_mcp_secret"}})
	waitUntil(t, 3*time.Second, "immediate grant action", actionDone.Load)
	if openCount.Load() != 0 {
		t.Fatalf("openCount = %d, want 0", openCount.Load())
	}
	if actionGrant.Load() != "grant-immediate" {
		t.Fatalf("grant = %v, want grant-immediate", actionGrant.Load())
	}
}

// 2. no_local_credential falls back cleanly to /auth/app/confirm/start browser handoff without prompting or crashing.
func TestStartUnlockFlowNoLocalCredentialFallsBackToBrowser(t *testing.T) {
	var (
		appConfirmStarted atomic.Bool
		actionGrant       atomic.Value
		actionDone        atomic.Bool
		srvURL            string
	)
	actionGrant.Store("")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ui/csrf":
			writeTestJSON(t, w, map[string]any{"csrf": "csrf-2"})
		case "/auth/confirm/start":
			writeTestJSON(t, w, map[string]any{
				"flow": "cf-2",
				"options": map[string]any{
					"publicKey": map[string]any{
						"challenge": "Y2hhbGxlbmdlLTI",
						"rpId":      "127.0.0.1",
					},
				},
			})
		case "/auth/app/confirm/start":
			appConfirmStarted.Store(true)
			writeTestJSON(t, w, map[string]string{
				"poll":    "poll-confirm-2",
				"approve": srvURL + "/auth/app/confirm/approve_token_002",
				"code":    "444 555",
			})
		case "/auth/app/confirm/poll":
			writeTestJSON(t, w, map[string]string{"grant": "grant-browser-2"})
		case "/api/ui/action":
			var req struct {
				Grant string `json:"grant"`
			}
			decodeTestJSON(t, r, &req)
			actionGrant.Store(req.Grant)
			actionDone.Store(true)
			writeTestJSON(t, w, ActionResult{OK: true})
		case "/api/ui/screen":
			writeTestJSON(t, w, coreui.Screen{Route: "/settings"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	mockIPC := &mockPasskeyIPC{
		handler: func(method, _ string, _ json.RawMessage) (json.RawMessage, error) {
			if method == "passkey_status" {
				return json.Marshal(PasskeyStatus{
					Available:     true,
					HasCredential: false,
					Backend:       "encrypted-vault",
				})
			}
			t.Errorf("passkey_get must not be invoked when passkey_status reports hasCredential=false (method=%s)", method)
			return nil, &ipc.RPCError{Code: "no_local_credential", DOMName: "NotAllowedError", Msg: "No local desktop passkey enrolled."}
		},
	}

	d, openCount, lastOpened := newTestDesktopAppForPasskey(t, srv.URL, mockIPC)
	d.startUnlockFlow("set_key", "Confirm saving key.", &pendingMutation{
		act: coreui.Action{ID: "set_mcp_secret"},
	})

	waitUntil(t, 4*time.Second, "browser fallback confirm completion", actionDone.Load)
	if !appConfirmStarted.Load() {
		t.Fatal("expected fallback call to POST /auth/app/confirm/start")
	}
	if openCount.Load() != 1 {
		t.Fatalf("expected 1 browser open, got %d", openCount.Load())
	}
	if lastOpened.Load() != srv.URL+"/auth/app/confirm/approve_token_002" {
		t.Fatalf("opened URL = %v, want approve URL", lastOpened.Load())
	}
	if actionGrant.Load() != "grant-browser-2" {
		t.Fatalf("grant = %v, want grant-browser-2", actionGrant.Load())
	}
}

// 3. Explicit passkey_get user cancel stops cleanly without an error loop or surprise browser popup.
func TestStartUnlockFlowUserCancelStopsCleanlyNoBrowserPopup(t *testing.T) {
	var getCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ui/csrf":
			writeTestJSON(t, w, map[string]any{"csrf": "csrf-3"})
		case "/auth/confirm/start":
			writeTestJSON(t, w, map[string]any{
				"flow": "cf-3",
				"options": map[string]any{
					"publicKey": map[string]any{
						"challenge": "Y2hhbGxlbmdlLTM",
						"rpId":      "127.0.0.1",
					},
				},
			})
		case "/auth/app/confirm/start":
			t.Errorf("must NOT fall back to browser on explicit user cancel")
			w.WriteHeader(http.StatusInternalServerError)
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
				getCalls.Add(1)
				return nil, &ipc.RPCError{
					Code:    "not_allowed",
					DOMName: "NotAllowedError",
					Msg:     "Passkey prompt was cancelled.",
				}
			default:
				return nil, errors.New("unexpected")
			}
		},
	}

	d, openCount, _ := newTestDesktopAppForPasskey(t, srv.URL, mockIPC)
	secBytes := []byte("top-secret-key")
	d.startUnlockFlow("set_key", "Save key", &pendingMutation{
		act:         coreui.Action{ID: "set_mcp_secret"},
		secretField: "value",
		secretBytes: secBytes,
	})

	waitUntil(t, 3*time.Second, "modal closed after cancel", func() bool {
		d.mu.RLock()
		defer d.mu.RUnlock()
		return d.modalMode == authModalNone && d.toastText != ""
	})

	if openCount.Load() != 0 {
		t.Fatalf("expected 0 browser opens on cancel, got %d", openCount.Load())
	}
	if getCalls.Load() != 1 {
		t.Fatalf("expected exactly 1 passkey_get call (no retry loop), got %d", getCalls.Load())
	}
	d.mu.RLock()
	toast := d.toastText
	toastErr := d.toastIsErr
	pend := d.pending
	d.mu.RUnlock()
	if toastErr || !strings.Contains(strings.ToLower(toast), "cancelled") {
		t.Fatalf("expected calm non-error cancel toast, got (%q, isErr=%v)", toast, toastErr)
	}
	if pend != nil {
		t.Fatal("expected pending mutation cleared after cancel")
	}
	for _, b := range secBytes {
		if b != 0 {
			t.Fatal("expected pending secret bytes zeroed on cancel")
		}
	}
}

// 4. Local startSignInFlow signs in completely in-app via /auth/signin/start -> passkey_get -> /auth/signin/finish
// and sets session cookie; no_local_credential falls back to /auth/app/start.
func TestStartSignInFlowInAppAndBrowserFallback(t *testing.T) {
	t.Run("in-app-local-passkey", func(t *testing.T) {
		var signedInScreenFetched atomic.Bool
		var finishFlow atomic.Value
		finishFlow.Store("")

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/auth/signin/start":
				writeTestJSON(t, w, map[string]any{
					"flow": "signin-flow-1",
					"options": map[string]any{
						"publicKey": map[string]any{
							"challenge": "c2lnbmluLWNoYWxsZW5nZQ",
							"rpId":      "127.0.0.1",
							"allowCredentials": []map[string]string{
								{"type": "public-key", "id": "cred-signin-1"},
							},
							"userVerification": "required",
						},
					},
				})
			case "/auth/signin/finish":
				var req struct {
					Flow       string                      `json:"flow"`
					Credential WebAuthnPublicKeyCredential `json:"credential"`
				}
				decodeTestJSON(t, r, &req)
				finishFlow.Store(req.Flow)
				w.Header().Set("Set-Cookie", "mixtape=inapp-session-token-99; Path=/; HttpOnly; SameSite=Lax")
				writeTestJSON(t, w, map[string]string{"next": "/skills"})
			case "/api/ui/screen":
				if !strings.Contains(r.Header.Get("Cookie"), "mixtape=inapp-session-token-99") {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				signedInScreenFetched.Store(true)
				writeTestJSON(t, w, coreui.Screen{
					Route: "/skills",
					Title: "Skills",
					Shell: coreui.Shell{Auth: coreui.AuthState{SignedIn: true}},
				})
			case "/auth/app/start":
				t.Errorf("unexpected browser fallback POST /auth/app/start")
				w.WriteHeader(http.StatusInternalServerError)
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
					return json.Marshal(PasskeyGetResponse{
						ID:    "cred-signin-1",
						RawID: "cred-signin-1",
						Type:  "public-key",
						Response: PasskeyAssertionResponse{
							AuthenticatorData: "ad-signin",
							ClientDataJSON:    "cd-signin",
							Signature:         "sig-signin",
						},
					})
				default:
					return nil, errors.New("unexpected")
				}
			},
		}

		d, openCount, _ := newTestDesktopAppForPasskey(t, srv.URL, mockIPC)
		d.startSignInFlow("/skills")

		waitUntil(t, 3*time.Second, "in-app sign-in screen load", signedInScreenFetched.Load)
		if openCount.Load() != 0 {
			t.Fatalf("expected 0 browser opens, got %d", openCount.Load())
		}
		if !d.hub.HasSession() {
			t.Fatal("expected HubClient to hold persisted session cookie after FinishSignIn")
		}
		if finishFlow.Load() != "signin-flow-1" {
			t.Fatalf("finish flow = %v, want signin-flow-1", finishFlow.Load())
		}
	})

	t.Run("no-local-credential-falls-back-to-browser", func(t *testing.T) {
		var (
			appStartCalled atomic.Bool
			srvURL         string
		)
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/auth/app/start":
				appStartCalled.Store(true)
				writeTestJSON(t, w, map[string]string{
					"poll":    "poll-signin-fb",
					"approve": srvURL + "/auth/app/approve/approve_signin_001",
					"code":    "111 222",
				})
			case "/auth/app/poll":
				writeTestJSON(t, w, map[string]bool{"waiting": true})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()
		srvURL = srv.URL

		mockIPC := &mockPasskeyIPC{
			handler: func(method, _ string, _ json.RawMessage) (json.RawMessage, error) {
				if method == "passkey_status" {
					return json.Marshal(PasskeyStatus{Available: true, HasCredential: false, Backend: "encrypted-vault"})
				}
				return nil, &ipc.RPCError{Code: "no_local_credential", DOMName: "NotAllowedError", Msg: "none"}
			},
		}

		d, openCount, lastOpened := newTestDesktopAppForPasskey(t, srv.URL, mockIPC)
		d.startSignInFlow("/skills")
		waitUntil(t, 3*time.Second, "browser fallback sign-in open", func() bool {
			return openCount.Load() == 1
		})
		d.closeAuthModal()

		if !appStartCalled.Load() {
			t.Fatal("expected POST /auth/app/start browser fallback")
		}
		if lastOpened.Load() != srv.URL+"/auth/app/approve/approve_signin_001" {
			t.Fatalf("opened URL = %v, want browser approve URL", lastOpened.Load())
		}
	})
}

// 5. sync_resume (403 delegation_required) activates delegation in-app via /delegation/start -> passkey_get -> /delegation/finish
// verifying snake_case assertion payload; no_local_credential opens <hubOrigin>/settings#sync.
func TestSyncResumeDelegationInAppAndFallback(t *testing.T) {
	t.Run("in-app-snake-case-assertion", func(t *testing.T) {
		var (
			rawFinishBody atomic.Value
			finishDone    atomic.Bool
		)
		rawFinishBody.Store("")

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/ui/csrf":
				writeTestJSON(t, w, map[string]any{"csrf": "csrf-del"})
			case "/api/ui/action":
				w.WriteHeader(http.StatusForbidden)
				writeTestJSON(t, w, map[string]any{
					"error":      "delegation_required",
					"message":    "Confirm with a passkey to resume automatic background sync.",
					"start_url":  "/delegation/start",
					"finish_url": "/delegation/finish",
				})
			case "/delegation/start":
				writeTestJSON(t, w, map[string]any{
					"flow":             "del-ceremony-1",
					"pending":          "del-ceremony-1",
					"challenge":        "ZGVsLWNoYWxsZW5nZQ",
					"rpId":             "127.0.0.1",
					"allowCredentials": []map[string]string{{"type": "public-key", "id": "cred-del-1"}},
					"userVerification": "required",
					"timeout":          120000,
				})
			case "/delegation/finish":
				b, rErr := io.ReadAll(r.Body)
				if rErr != nil {
					t.Errorf("read /delegation/finish body: %v", rErr)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				rawFinishBody.Store(string(b))
				finishDone.Store(true)
				writeTestJSON(t, w, map[string]any{"ok": true, "activated": true})
			case "/api/ui/screen":
				writeTestJSON(t, w, coreui.Screen{Route: "/settings", Title: "Settings"})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		mockIPC := &mockPasskeyIPC{
			handler: func(method, _ string, _ json.RawMessage) (json.RawMessage, error) {
				switch method {
				case "passkey_status":
					return json.Marshal(PasskeyStatus{Available: true, HasCredential: true, Backend: "linux-polkit-helper"})
				case "passkey_get":
					return json.Marshal(PasskeyGetResponse{
						ID:    "cred-del-1",
						RawID: "cred-del-1",
						Type:  "public-key",
						Response: PasskeyAssertionResponse{
							AuthenticatorData: "ad-del",
							ClientDataJSON:    "cd-del",
							Signature:         "sig-del",
						},
					})
				default:
					return nil, errors.New("unexpected")
				}
			},
		}

		d, openCount, _ := newTestDesktopAppForPasskey(t, srv.URL, mockIPC)
		d.executeMutation(coreui.Action{ID: "sync_resume", Kind: coreui.ActionMutate}, "", nil, "")

		waitUntil(t, 3*time.Second, "delegation finish", func() bool {
			d.mu.RLock()
			toast := d.toastText
			d.mu.RUnlock()
			return finishDone.Load() && toast == "Sync resumed"
		})

		if openCount.Load() != 0 {
			t.Fatalf("expected 0 browser opens, got %d", openCount.Load())
		}
		var payload struct {
			Flow       string                 `json:"flow"`
			Pending    string                 `json:"pending"`
			Credential map[string]interface{} `json:"credential"`
		}
		bodyStr, ok := rawFinishBody.Load().(string)
		if !ok {
			t.Fatal("missing /delegation/finish body")
		}
		if err := json.Unmarshal([]byte(bodyStr), &payload); err != nil {
			t.Fatalf("unmarshal /delegation/finish body %q: %v", bodyStr, err)
		}
		if payload.Flow != "del-ceremony-1" || payload.Pending != "del-ceremony-1" {
			t.Fatalf("delegation flow/pending = (%q, %q), want del-ceremony-1", payload.Flow, payload.Pending)
		}
		for k, want := range map[string]string{
			"credential_id":      "cred-del-1",
			"authenticator_data": "ad-del",
			"client_data_json":   "cd-del",
			"signature":          "sig-del",
		} {
			if payload.Credential[k] != want {
				t.Fatalf("delegation credential[%q] = %v, want %q (body=%s)", k, payload.Credential[k], want, bodyStr)
			}
		}
	})

	t.Run("no-local-credential-opens-settings-sync", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/ui/csrf":
				writeTestJSON(t, w, map[string]any{"csrf": "csrf-del-fb"})
			case "/api/ui/action":
				w.WriteHeader(http.StatusForbidden)
				writeTestJSON(t, w, map[string]any{
					"error":   "delegation_required",
					"message": "Confirm with a passkey to resume automatic background sync.",
				})
			case "/delegation/start":
				writeTestJSON(t, w, map[string]any{
					"flow":      "del-fb-1",
					"pending":   "del-fb-1",
					"challenge": "ZGVsLWZi",
					"rpId":      "127.0.0.1",
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		mockIPC := &mockPasskeyIPC{
			handler: func(_, _ string, _ json.RawMessage) (json.RawMessage, error) {
				return json.Marshal(PasskeyStatus{Available: true, HasCredential: false, Backend: "encrypted-vault"})
			},
		}

		d, openCount, lastOpened := newTestDesktopAppForPasskey(t, srv.URL, mockIPC)
		d.executeMutation(coreui.Action{ID: "sync_resume", Kind: coreui.ActionMutate}, "", nil, "")

		waitUntil(t, 3*time.Second, "browser fallback to /settings#sync", func() bool {
			return openCount.Load() == 1
		})
		if lastOpened.Load() != srv.URL+"/settings#sync" {
			t.Fatalf("fallback URL = %v, want %s", lastOpened.Load(), srv.URL+"/settings#sync")
		}
	})
}

// 6. desktop_passkey_enrol completes full confirm(enrol) -> /auth/enrol/start -> passkey_create -> /auth/enrol/finish
// end-to-end and guards against duplicate concurrent enrollment ceremonies.
func TestDesktopPasskeyEnrolEndToEndAndConcurrencyGuard(t *testing.T) {
	var (
		enrolStartGrant  atomic.Value
		enrolStartName   atomic.Value
		enrolFinishFlow  atomic.Value
		enrolFinishCred  atomic.Value
		enrolFinishCount atomic.Int32
		createEntered    = make(chan struct{}, 1)
		releaseCreate    = make(chan struct{})
	)
	enrolStartGrant.Store("")
	enrolStartName.Store("")
	enrolFinishFlow.Store("")
	enrolFinishCred.Store("")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ui/csrf":
			writeTestJSON(t, w, map[string]any{"csrf": "csrf-enrol"})
		case "/auth/confirm/start":
			var req struct {
				Action string `json:"action"`
			}
			decodeTestJSON(t, r, &req)
			if req.Action != "enrol" {
				t.Errorf("confirm start action = %q, want enrol", req.Action)
			}
			writeTestJSON(t, w, map[string]any{
				"flow": "confirm-enrol-1",
				"options": map[string]any{
					"publicKey": map[string]any{
						"challenge":        "Y29uZmlybS1lbnJvbA",
						"rpId":             "127.0.0.1",
						"allowCredentials": []map[string]string{{"type": "public-key", "id": "existing-cred"}},
					},
				},
			})
		case "/auth/confirm/finish":
			writeTestJSON(t, w, map[string]string{"grant": "enrol-grant-77"})
		case "/auth/enrol/start":
			var req struct {
				Name  string `json:"name"`
				Grant string `json:"grant"`
			}
			decodeTestJSON(t, r, &req)
			enrolStartGrant.Store(req.Grant)
			enrolStartName.Store(req.Name)
			writeTestJSON(t, w, map[string]any{
				"flow": "enrol-flow-99",
				"options": map[string]any{
					"publicKey": map[string]any{
						"rp":        map[string]string{"id": "127.0.0.1", "name": "Mixtape"},
						"user":      map[string]string{"id": "dXNlci0x", "name": "owner", "displayName": "Mixtape owner"},
						"challenge": "ZW5yb2wtY2hhbGxlbmdl",
						"pubKeyCredParams": []map[string]any{
							{"type": "public-key", "alg": -7},
						},
					},
				},
			})
		case "/auth/enrol/finish":
			var req struct {
				Flow       string                     `json:"flow"`
				Credential WebAuthnRegisterCredential `json:"credential"`
			}
			decodeTestJSON(t, r, &req)
			enrolFinishFlow.Store(req.Flow)
			enrolFinishCred.Store(req.Credential.ID)
			enrolFinishCount.Add(1)
			writeTestJSON(t, w, map[string]any{"next": "/settings", "verify": false})
		case "/api/ui/screen":
			writeTestJSON(t, w, coreui.Screen{Route: "/settings", Title: "Settings"})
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
				return json.Marshal(PasskeyGetResponse{
					ID:    "existing-cred",
					RawID: "existing-cred",
					Type:  "public-key",
					Response: PasskeyAssertionResponse{
						AuthenticatorData: "ad-ex",
						ClientDataJSON:    "cd-ex",
						Signature:         "sig-ex",
					},
				})
			case "passkey_create":
				select {
				case createEntered <- struct{}{}:
				default:
				}
				<-releaseCreate
				return json.Marshal(PasskeyCreateResponse{
					ID:    "new-desktop-cred-1",
					RawID: "new-desktop-cred-1",
					Type:  "public-key",
					Response: PasskeyAttestationResponse{
						AttestationObject: "att-obj-1",
						ClientDataJSON:    "cd-create-1",
						Transports:        []string{"internal"},
					},
				})
			default:
				return nil, errors.New("unexpected")
			}
		},
	}

	d, openCount, _ := newTestDesktopAppForPasskey(t, srv.URL, mockIPC)
	d.machine.mu.Lock()
	d.machine.status.MachineName = "workstation"
	d.machine.mu.Unlock()

	d.startDesktopPasskeyEnrol()

	// Wait until passkey_create is actively in flight, then verify duplicate trigger is rejected.
	select {
	case <-createEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for passkey_create to start")
	}

	d.startDesktopPasskeyEnrol()
	d.mu.RLock()
	dupToast := d.toastText
	d.mu.RUnlock()
	if !strings.Contains(strings.ToLower(dupToast), "already in progress") {
		t.Fatalf("duplicate enrol toast = %q, want already-in-progress notice", dupToast)
	}

	close(releaseCreate)

	waitUntil(t, 3*time.Second, "enrol finish toast", func() bool {
		d.mu.RLock()
		toast := d.toastText
		d.mu.RUnlock()
		return enrolFinishCount.Load() == 1 && toast == "Desktop passkey added"
	})

	if openCount.Load() != 0 {
		t.Fatalf("expected 0 browser opens, got %d", openCount.Load())
	}
	if enrolStartGrant.Load() != "enrol-grant-77" {
		t.Fatalf("enrol start grant = %v, want enrol-grant-77", enrolStartGrant.Load())
	}
	if enrolStartName.Load() != "workstation (Desktop)" {
		t.Fatalf("enrol start name = %v, want workstation (Desktop)", enrolStartName.Load())
	}
	if enrolFinishFlow.Load() != "enrol-flow-99" || enrolFinishCred.Load() != "new-desktop-cred-1" {
		t.Fatalf("enrol finish = (flow=%v, cred=%v)", enrolFinishFlow.Load(), enrolFinishCred.Load())
	}
	waitUntil(t, 2*time.Second, "enrolInFlight reset", func() bool {
		return !d.enrolInFlight.Load()
	})
}

type staticTestPinProvider struct {
	pin string
}

func (p staticTestPinProvider) RequestPIN(_ passkey.PinPromptRequest) (*passkey.SecretPIN, error) {
	return passkey.NewSecretPIN(p.pin), nil
}

// 7. End-to-end real-crypto round-trip using real passkey.OpenVaultOnly verifying the assertion
// produced by PasskeyClient matches internal/crypto.VerifyAssertion.
func TestPasskeyClientRealCryptoRoundTripVerifyAssertion(t *testing.T) {
	const (
		hubOrigin = "https://hub.example.test"
		rpID      = "hub.example.test"
		testPIN   = "correct-horse-pin-9"
	)

	vaultPath := filepath.Join(t.TempDir(), "passkeys.json")
	fastKDF := mcrypto.KDFParams{
		MCostKiB: 1024,
		TCost:    1,
		PCost:    1,
	}
	store, err := passkey.OpenVaultOnly(vaultPath, fastKDF)
	if err != nil {
		t.Fatalf("OpenVaultOnly: %v", err)
	}
	pinProv := staticTestPinProvider{pin: testPIN}

	// Wire a real daemon-compatible IPC handler backed by passkey.Store.
	ipcBridge := &mockPasskeyIPC{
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

	client := NewPasskeyClient(ipcBridge, hubOrigin)

	// Before enrollment: Status reports Available=true, HasCredential=false.
	st0, err := client.Status("/settings", nil)
	if err != nil {
		t.Fatalf("Status(before): %v", err)
	}
	if !st0.Available || st0.HasCredential {
		t.Fatalf("Status(before) = %+v, want Available=true HasCredential=false", st0)
	}

	// Enroll a real ES256 credential through PasskeyClient.Create.
	createChallenge := make([]byte, 32)
	if _, err = io.ReadFull(rand.Reader, createChallenge); err != nil {
		t.Fatal(err)
	}
	created, err := client.Create("/settings", PasskeyCreateOptions{
		Challenge: mcrypto.EncodeBase64URL(createChallenge),
		RP:        PasskeyRPEntity{ID: rpID, Name: "Mixtape"},
		User:      &PasskeyUserEntity{ID: mcrypto.EncodeBase64URL([]byte("owner-1")), Name: "owner", DisplayName: "Owner"},
		PubKeyCredParams: []PasskeyPubKeyCredParam{
			{Type: "public-key", Alg: -7},
		},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.ID == "" || created.Response.AttestationObject == "" || created.Response.ClientDataJSON == "" {
		t.Fatalf("incomplete CreateResponse: %+v", created)
	}

	// After enrollment: Status reports HasCredential=true for this credential ID.
	st1, err := client.Status("/settings", []string{created.ID})
	if err != nil || !st1.HasCredential {
		t.Fatalf("Status(after) = (%+v, %v), want HasCredential=true", st1, err)
	}

	// Sign a real challenge through PasskeyClient.Get.
	assertChallenge := make([]byte, 32)
	if _, err = io.ReadFull(rand.Reader, assertChallenge); err != nil {
		t.Fatal(err)
	}
	got, err := client.Get("/settings", PasskeyGetOptions{
		Challenge: mcrypto.EncodeBase64URL(assertChallenge),
		RPID:      rpID,
		AllowCredentials: []PasskeyCredentialDescriptor{
			{Type: "public-key", ID: created.ID},
		},
		UserVerification: "required",
	})
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	// Extract the enrolled P-256 public key from the vault file and verify with internal/crypto.VerifyAssertion!
	var vaultFile mcrypto.DesktopVaultFile
	vaultRaw, err := os.ReadFile(vaultPath) // #nosec G304 -- test temp dir vault
	if err != nil {
		t.Fatalf("read vault: %v", err)
	}
	if err = json.Unmarshal(vaultRaw, &vaultFile); err != nil {
		t.Fatalf("unmarshal vault: %v", err)
	}
	if len(vaultFile.Credentials) != 1 {
		t.Fatalf("vault credentials count = %d, want 1", len(vaultFile.Credentials))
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

	assertion := got.ToCryptoAssertion()
	if assertion.CredentialID != created.ID {
		t.Fatalf("assertion.CredentialID = %q, want %q", assertion.CredentialID, created.ID)
	}
	if err = mcrypto.VerifyAssertion(ecdhPub.Bytes(), mcrypto.KeyAlgES256, assertChallenge, rpID, hubOrigin, assertion); err != nil {
		t.Fatalf("mcrypto.VerifyAssertion failed: %v", err)
	}

	// Also verify wrong challenge fails closed.
	wrongChallenge := make([]byte, 32)
	copy(wrongChallenge, assertChallenge)
	wrongChallenge[0] ^= 0xff
	if err = mcrypto.VerifyAssertion(ecdhPub.Bytes(), mcrypto.KeyAlgES256, wrongChallenge, rpID, hubOrigin, assertion); !errors.Is(err, mcrypto.ErrWrongChallenge) {
		t.Fatalf("VerifyAssertion(wrong challenge) = %v, want ErrWrongChallenge", err)
	}
}

// 8. Blocker #1a: Concurrent 401 fetchLiveScreen and startSignInIfInactive calls launch
// strictly ONE passkey_get ceremony (tested under -race).
func TestConcurrentSignInDeduplicatesPasskeyGet(t *testing.T) {
	var (
		screenCalls   atomic.Int32
		getCalls      atomic.Int32
		finishCalls   atomic.Int32
		getEntered    = make(chan struct{}, 4)
		releaseGet    = make(chan struct{})
		signedIn      atomic.Bool
		signedInReady = make(chan struct{}, 1)
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ui/screen":
			screenCalls.Add(1)
			if !signedIn.Load() {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			writeTestJSON(t, w, coreui.Screen{
				Route: "/skills",
				Title: "Skills",
				Shell: coreui.Shell{Auth: coreui.AuthState{SignedIn: true}},
			})
			select {
			case signedInReady <- struct{}{}:
			default:
			}
		case "/auth/signin/start":
			writeTestJSON(t, w, map[string]any{
				"flow": "signin-race-1",
				"options": map[string]any{
					"publicKey": map[string]any{
						"challenge":        "cmFjZS1jaGFsbGVuZ2U",
						"rpId":             "127.0.0.1",
						"allowCredentials": []map[string]string{{"type": "public-key", "id": "cred-race-1"}},
					},
				},
			})
		case "/auth/signin/finish":
			finishCalls.Add(1)
			signedIn.Store(true)
			w.Header().Set("Set-Cookie", "mixtape=race-session-1; Path=/; HttpOnly")
			writeTestJSON(t, w, map[string]string{"next": "/skills"})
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
				getCalls.Add(1)
				select {
				case getEntered <- struct{}{}:
				default:
				}
				<-releaseGet
				return json.Marshal(PasskeyGetResponse{
					ID:    "cred-race-1",
					RawID: "cred-race-1",
					Type:  "public-key",
					Response: PasskeyAssertionResponse{
						AuthenticatorData: "ad-race",
						ClientDataJSON:    "cd-race",
						Signature:         "sig-race",
					},
				})
			default:
				return nil, errors.New("unexpected method: " + method)
			}
		},
	}

	d, openCount, _ := newTestDesktopAppForPasskey(t, srv.URL, mockIPC)

	// Hammer concurrent fetchLiveScreen (401) and direct startSignInIfInactive calls.
	var wg sync.WaitGroup
	startCh := make(chan struct{})
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-startCh
			if idx%2 == 0 {
				d.fetchLiveScreen("/skills")
			} else {
				d.startSignInIfInactive("/skills")
			}
		}(i)
	}
	close(startCh)
	wg.Wait()

	select {
	case <-getEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for single passkey_get ceremony")
	}

	// Give any racing 401 goroutines time to hit startSignInIfInactive while ceremony is active.
	waitUntil(t, 2*time.Second, "all initial 401 fetchLiveScreen calls completed", func() bool {
		return screenCalls.Load() >= 3
	})
	time.Sleep(50 * time.Millisecond)

	if got := getCalls.Load(); got != 1 {
		t.Fatalf("passkey_get calls during concurrent 401s = %d, want 1", got)
	}

	close(releaseGet)

	select {
	case <-signedInReady:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for signed-in screen load")
	}

	if got := getCalls.Load(); got != 1 {
		t.Fatalf("total passkey_get calls = %d, want 1", got)
	}
	if got := finishCalls.Load(); got != 1 {
		t.Fatalf("total /auth/signin/finish calls = %d, want 1", got)
	}
	if openCount.Load() != 0 {
		t.Fatalf("expected 0 browser opens, got %d", openCount.Load())
	}
}

// 9. Blocker #1b: Stale finishUnlockWithGrant(oldGen, ...), clearPendingIfGen(oldGen), and
// closeAuthModalIfGen(oldGen) are strict no-ops when a newer ceremony has incremented authGen.
func TestStaleAuthGenerationHelpersAreStrictNoOps(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	d, _, _ := newTestDesktopAppForPasskey(t, srv.URL, &mockPasskeyIPC{})

	// Simulate an older ceremony generation, then a newer active enrol ceremony taking over.
	d.mu.Lock()
	oldGen := d.bumpAuthGenLocked()
	newGen := d.bumpAuthGenLocked()
	d.mu.Unlock()

	enrolSeq, ok := d.beginEnrol()
	if !ok {
		t.Fatal("beginEnrol failed")
	}
	defer d.endEnrol(enrolSeq)

	var (
		newGrantCalled  atomic.Bool
		newCancelCalled atomic.Bool
		pollCanceled    atomic.Bool
	)
	newSecret := []byte("fresh-secret-bytes")
	newPending := &pendingMutation{
		act:         coreui.Action{ID: "set_mcp_secret"},
		secretField: "value",
		secretBytes: newSecret,
		onGrant: func(_ string) {
			newGrantCalled.Store(true)
		},
		onCancel: func() {
			newCancelCalled.Store(true)
			d.endEnrol(enrolSeq)
		},
	}

	d.mu.Lock()
	d.modalMode = authModalUnlock
	d.modalConfirmAction = "enrol"
	d.modalTitle = "CONFIRM ACTION"
	d.modalBusy = true
	d.pending = newPending
	d.pollCancel = func() { pollCanceled.Store(true) }
	d.mu.Unlock()

	// Stale ceremony calls must all be strict no-ops.
	if d.finishUnlockWithGrant(oldGen, "stale-grant-1") {
		t.Fatal("finishUnlockWithGrant(oldGen) returned true, want false")
	}
	if d.clearPendingIfGen(oldGen) {
		t.Fatal("clearPendingIfGen(oldGen) returned true, want false")
	}
	if d.closeAuthModalIfGen(oldGen) {
		t.Fatal("closeAuthModalIfGen(oldGen) returned true, want false")
	}

	// Verify the newer ceremony's modal, pending secret, pollCancel, and enrolInFlight are untouched.
	d.mu.RLock()
	gotMode := d.modalMode
	gotTitle := d.modalTitle
	gotPending := d.pending
	gotGen := d.authGen.Load()
	d.mu.RUnlock()

	if gotGen != newGen {
		t.Fatalf("authGen = %d, want %d", gotGen, newGen)
	}
	if gotMode != authModalUnlock || gotTitle != "CONFIRM ACTION" {
		t.Fatalf("newer modal disturbed: mode=%v title=%q", gotMode, gotTitle)
	}
	if gotPending != newPending {
		t.Fatal("stale ceremony cleared or stole newer d.pending")
	}
	if string(newSecret) != "fresh-secret-bytes" {
		t.Fatalf("stale ceremony modified newer secretBytes: %q", string(newSecret))
	}
	if newGrantCalled.Load() || newCancelCalled.Load() || pollCanceled.Load() {
		t.Fatalf("stale ceremony invoked newer callbacks: grant=%v cancel=%v poll=%v",
			newGrantCalled.Load(), newCancelCalled.Load(), pollCanceled.Load())
	}
	if !d.enrolInFlight.Load() {
		t.Fatal("stale ceremony reset newer enrolInFlight")
	}

	// Now prove the matching current gen succeeds cleanly.
	if !d.finishUnlockWithGrant(newGen, "fresh-grant-2") {
		t.Fatal("finishUnlockWithGrant(newGen) returned false, want true")
	}
	if !newGrantCalled.Load() {
		t.Fatal("expected newPending.onGrant to be invoked for matching gen")
	}
	if !pollCanceled.Load() {
		t.Fatal("expected pollCancel to be invoked when matching gen finished")
	}
	for _, b := range newSecret {
		if b != 0 {
			t.Fatal("expected secretBytes zeroed after onGrant")
		}
	}
}

// 10. Blocker #2: Tier B PIN prompt OS close ("Passkey prompt was closed.") classifies as
// ErrPasskeyCancelled, closes modal cleanly, wipes pending secretBytes, and opens 0 browsers.
func TestPasskeyPromptClosedClassifiesAsCancelledAndWipesSecret(t *testing.T) {
	closedErr := classifyPasskeyIPCError(&ipc.RPCError{
		Code:    "not_allowed",
		DOMName: "NotAllowedError",
		Msg:     "Passkey prompt was closed.",
	})
	if !errors.Is(closedErr, ErrPasskeyCancelled) {
		t.Fatalf("classifyPasskeyIPCError(closed) = %v, want ErrPasskeyCancelled", closedErr)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ui/csrf":
			writeTestJSON(t, w, map[string]any{"csrf": "csrf-closed"})
		case "/auth/confirm/start":
			writeTestJSON(t, w, map[string]any{
				"flow": "cf-closed",
				"options": map[string]any{
					"publicKey": map[string]any{
						"challenge": "Y2xvc2VkLWNoYWxsZW5nZQ",
						"rpId":      "127.0.0.1",
					},
				},
			})
		case "/auth/app/confirm/start":
			t.Errorf("must NOT fall back to browser when Tier B PIN prompt window was closed")
			w.WriteHeader(http.StatusInternalServerError)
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
				return nil, errors.New("unexpected")
			}
		},
	}

	d, openCount, _ := newTestDesktopAppForPasskey(t, srv.URL, mockIPC)
	secBytes := []byte("super-secret-pin-closed")
	d.startUnlockFlow("set_key", "Save key", &pendingMutation{
		act:         coreui.Action{ID: "set_mcp_secret"},
		secretField: "value",
		secretBytes: secBytes,
	})

	waitUntil(t, 3*time.Second, "modal closed after OS close button", func() bool {
		d.mu.RLock()
		defer d.mu.RUnlock()
		return d.modalMode == authModalNone && d.toastText != ""
	})

	if openCount.Load() != 0 {
		t.Fatalf("expected 0 browser opens on prompt close, got %d", openCount.Load())
	}
	d.mu.RLock()
	toast := d.toastText
	toastErr := d.toastIsErr
	pend := d.pending
	d.mu.RUnlock()
	if toastErr || !strings.Contains(strings.ToLower(toast), "cancelled") {
		t.Fatalf("expected calm cancel toast, got (%q, isErr=%v)", toast, toastErr)
	}
	if pend != nil {
		t.Fatal("expected pending mutation cleared after prompt close")
	}
	for _, b := range secBytes {
		if b != 0 {
			t.Fatal("expected pending secretBytes zeroed after prompt close")
		}
	}
}

// 11. Nit #1: Transient StartConfirm error during enrol allows clean Try Again routing back to
// startDesktopPasskeyEnrol instead of discarding the enrol grant into "Editing unlocked.".
func TestEnrolTransientConfirmFailureRetriesEnrolCleanly(t *testing.T) {
	var (
		confirmAttempts atomic.Int32
		enrolFinished   atomic.Bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/ui/csrf":
			writeTestJSON(t, w, map[string]any{"csrf": "csrf-enrol-retry"})
		case "/auth/confirm/start":
			if confirmAttempts.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				writeTestJSON(t, w, map[string]string{"error": "temporary hub hiccup"})
				return
			}
			writeTestJSON(t, w, map[string]string{"grant": "enrol-retry-grant"})
		case "/auth/enrol/start":
			writeTestJSON(t, w, map[string]any{
				"flow": "enrol-retry-flow",
				"options": map[string]any{
					"publicKey": map[string]any{
						"rp":        map[string]string{"id": "127.0.0.1", "name": "Mixtape"},
						"user":      map[string]string{"id": "dXNlci0x", "name": "owner"},
						"challenge": "cmV0cnktZW5yb2w",
						"pubKeyCredParams": []map[string]any{
							{"type": "public-key", "alg": -7},
						},
					},
				},
			})
		case "/auth/enrol/finish":
			enrolFinished.Store(true)
			writeTestJSON(t, w, map[string]any{"next": "/settings"})
		case "/api/ui/screen":
			writeTestJSON(t, w, coreui.Screen{Route: "/settings", Title: "Settings"})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	mockIPC := &mockPasskeyIPC{
		handler: func(method, _ string, _ json.RawMessage) (json.RawMessage, error) {
			switch method {
			case "passkey_status":
				return json.Marshal(PasskeyStatus{Available: true, HasCredential: false, Backend: "encrypted-vault"})
			case "passkey_create":
				return json.Marshal(PasskeyCreateResponse{
					ID:    "enrol-retry-cred",
					RawID: "enrol-retry-cred",
					Type:  "public-key",
					Response: PasskeyAttestationResponse{
						AttestationObject: "att-retry",
						ClientDataJSON:    "cd-retry",
					},
				})
			default:
				return nil, errors.New("unexpected method: " + method)
			}
		},
	}

	d, _, _ := newTestDesktopAppForPasskey(t, srv.URL, mockIPC)
	d.startDesktopPasskeyEnrol()

	waitUntil(t, 3*time.Second, "transient confirm error in modal", func() bool {
		d.mu.RLock()
		defer d.mu.RUnlock()
		return d.modalMode == authModalUnlock && !d.modalBusy && d.modalErr != ""
	})
	if d.enrolInFlight.Load() {
		t.Fatal("expected enrolInFlight cleared after transient confirm failure")
	}

	d.mu.RLock()
	confirmAct := d.modalConfirmAction
	isAct := d.modalIsActionConfirm
	body := d.modalBody
	d.mu.RUnlock()
	if confirmAct != "enrol" {
		t.Fatalf("modalConfirmAction = %q, want enrol", confirmAct)
	}

	// Simulate clicking "Try again" in layoutAuthModal.
	d.retryAuthModalUnlock(confirmAct, isAct, body)

	waitUntil(t, 3*time.Second, "enrol retry completion", func() bool {
		d.mu.RLock()
		toast := d.toastText
		d.mu.RUnlock()
		return enrolFinished.Load() && toast == "Desktop passkey added"
	})
	waitUntil(t, 2*time.Second, "enrolInFlight reset after retry", func() bool {
		return !d.enrolInFlight.Load()
	})
}

// 12. Nit #2: 403 "Sign in to add another passkey." triggers CSRF refresh (or ErrSignInRequired
// if the session itself has expired).
func TestPostOwnerJSONEnrol403RefreshesCSRFOrReturnsSignInRequired(t *testing.T) {
	t.Run("stale-csrf-retries-and-succeeds", func(t *testing.T) {
		var csrfCalls atomic.Int32
		var enrolCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/ui/csrf":
				n := csrfCalls.Add(1)
				if n == 1 {
					writeTestJSON(t, w, map[string]any{"csrf": "stale-csrf"})
				} else {
					writeTestJSON(t, w, map[string]any{"csrf": "fresh-csrf"})
				}
			case "/auth/enrol/start":
				enrolCalls.Add(1)
				if r.Header.Get("X-Mixtape-CSRF") != "fresh-csrf" {
					w.WriteHeader(http.StatusForbidden)
					writeTestJSON(t, w, map[string]string{"error": "Sign in to add another passkey."})
					return
				}
				writeTestJSON(t, w, map[string]any{
					"flow": "enrol-after-csrf",
					"options": map[string]any{
						"publicKey": map[string]any{
							"rp":        map[string]string{"id": "127.0.0.1", "name": "Mixtape"},
							"challenge": "Y3NyZi1yZWZyZXNo",
						},
					},
				})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		hc, err := NewHubClient(srv.URL, "test-client", nil)
		if err != nil {
			t.Fatalf("NewHubClient: %v", err)
		}
		defer hc.Close()

		got, err := hc.StartEnrol(context.Background(), "grant-1", "Laptop (Desktop)")
		if err != nil {
			t.Fatalf("StartEnrol with stale CSRF failed: %v", err)
		}
		if got.Flow != "enrol-after-csrf" {
			t.Fatalf("flow = %q, want enrol-after-csrf", got.Flow)
		}
		if csrfCalls.Load() != 2 || enrolCalls.Load() != 2 {
			t.Fatalf("csrfCalls=%d enrolCalls=%d, want 2 and 2", csrfCalls.Load(), enrolCalls.Load())
		}
	})

	t.Run("expired-session-maps-to-ErrSignInRequired", func(t *testing.T) {
		var csrfCalls atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/ui/csrf":
				if csrfCalls.Add(1) == 1 {
					writeTestJSON(t, w, map[string]any{"csrf": "initial-csrf"})
					return
				}
				w.WriteHeader(http.StatusUnauthorized)
				writeTestJSON(t, w, map[string]string{"error": "sign_in_required"})
			case "/auth/enrol/start":
				w.WriteHeader(http.StatusForbidden)
				writeTestJSON(t, w, map[string]string{"error": "Sign in to add another passkey."})
			default:
				w.WriteHeader(http.StatusNotFound)
			}
		}))
		defer srv.Close()

		hc, err := NewHubClient(srv.URL, "test-client", nil)
		if err != nil {
			t.Fatalf("NewHubClient: %v", err)
		}
		defer hc.Close()

		_, err = hc.StartEnrol(context.Background(), "grant-1", "Laptop (Desktop)")
		if !errors.Is(err, ErrSignInRequired) {
			t.Fatalf("StartEnrol with expired session err = %v, want ErrSignInRequired", err)
		}
	})
}
