//go:build unix

package hub_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/internal/git"
	"github.com/n0mahd/mixtape/internal/hub"
	"github.com/n0mahd/mixtape/internal/hubapi"
	"github.com/n0mahd/mixtape/internal/relay"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/signer"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
)

type tunnelTestFixture struct {
	root       string
	knowledge  string
	stateDir   string
	configPath string
	state      *hubapi.State
	backend    *httptest.Server
	bindAddr   netip.AddrPort
	relayBase  string
	relayToken string
}

func newTunnelTestFixture(t *testing.T, origin string, enrollPasskey bool) *tunnelTestFixture {
	t.Helper()
	root := t.TempDir()
	knowledge := filepath.Join(root, "Knowledge")
	repo, err := git.InitStarter(knowledge)
	if err != nil {
		t.Fatalf("InitStarter: %v", err)
	}
	if cErr := repo.Close(); cErr != nil {
		t.Fatalf("close starter repo: %v", cErr)
	}
	stateDir := filepath.Join(root, "state")
	configPath := filepath.Join(root, "hub.toml")

	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		if _, wErr := w.Write([]byte("hub-loopback-ok")); wErr != nil {
			t.Errorf("backend write: %v", wErr)
		}
	}))
	t.Cleanup(backend.Close)

	bindAddr, err := netip.ParseAddrPort(strings.TrimPrefix(backend.URL, "http://"))
	if err != nil {
		t.Fatalf("parse backend addr %q: %v", backend.URL, err)
	}

	cfg := hub.Config{
		Auth:      hub.AuthModePasskey,
		Bind:      bindAddr.String(),
		Knowledge: knowledge,
		PublicURL: origin,
		StateDir:  stateDir,
	}
	if wErr := safefs.WriteAtomicPath(configPath, []byte(hub.FormatConfigTOML(cfg)), 0o600); wErr != nil {
		t.Fatalf("write hub.toml: %v", wErr)
	}

	wr, err := hubapi.OpenWriter(origin, stateDir, 0)
	if err != nil {
		t.Fatalf("OpenWriter: %v", err)
	}
	state := hubapi.NewState(store.Sources{Home: root, Knowledge: knowledge}, "test-hub", nil, wr)
	t.Cleanup(state.Close)

	if enrollPasskey {
		pk, pkErr := webauth.NewTestPasskey(11, webauth.TestPasskeyES256, origin)
		if pkErr != nil {
			t.Fatalf("NewTestPasskey: %v", pkErr)
		}
		ch, reg, sErr := wr.Signer.StartEnrol()
		if sErr != nil {
			t.Fatalf("StartEnrol: %v", sErr)
		}
		chRaw, mErr := json.Marshal(ch)
		if mErr != nil {
			t.Fatalf("marshal CreationChallengeResponse: %v", mErr)
		}
		var waOpts webauth.CreationChallengeResponse
		if uErr := json.Unmarshal(chRaw, &waOpts); uErr != nil {
			t.Fatalf("unmarshal CreationChallengeResponse: %v", uErr)
		}
		waCred, aErr := pk.Register(&waOpts)
		if aErr != nil {
			t.Fatalf("TestPasskey.Register: %v", aErr)
		}
		credRaw, cmErr := json.Marshal(waCred)
		if cmErr != nil {
			t.Fatalf("marshal RegisterCredential: %v", cmErr)
		}
		var sigCred signer.RegisterPublicKeyCredential
		if cuErr := json.Unmarshal(credRaw, &sigCred); cuErr != nil {
			t.Fatalf("unmarshal RegisterPublicKeyCredential: %v", cuErr)
		}
		if _, fErr := wr.Signer.FinishEnrol(sigCred, reg, "Owner Key", "test"); fErr != nil {
			t.Fatalf("FinishEnrol: %v", fErr)
		}
	}

	const relayTok = "hub-test-relay-secret-token-0123456789abcdef"
	tokens, err := relay.NewTokenStore(map[string]string{
		"alice": relay.HashTokenHex(relayTok),
	})
	if err != nil {
		t.Fatalf("NewTokenStore: %v", err)
	}
	relayCfg, err := relay.NewConfig("relay.example.test", tokens)
	if err != nil {
		t.Fatalf("relay.NewConfig: %v", err)
	}
	relayCfg.PingInterval = 200 * time.Millisecond
	relayCfg.PongTimeout = 2 * time.Second

	var lc net.ListenConfig
	relayLn, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen relay: %v", err)
	}
	relayCtx, relayCancel := context.WithCancel(context.Background())
	relaySrv := relay.NewServer(relayCfg)
	relayDone := make(chan error, 1)
	go func() {
		relayDone <- relaySrv.Serve(relayCtx, relayLn)
	}()
	t.Cleanup(func() {
		relayCancel()
		if sErr := <-relayDone; sErr != nil {
			t.Errorf("relay Serve: %v", sErr)
		}
	})

	return &tunnelTestFixture{
		root:       root,
		knowledge:  knowledge,
		stateDir:   stateDir,
		configPath: configPath,
		state:      state,
		backend:    backend,
		bindAddr:   bindAddr,
		relayBase:  "http://" + relayLn.Addr().String(),
		relayToken: relayTok,
	}
}

func TestTunnelManagerFailClosedGuards(t *testing.T) {
	fx := newTunnelTestFixture(t, "https://alice.relay.example.test", true)

	// 1. Tailscale mode and empty/anonymous auth mode MUST be refused.
	for _, badAuth := range []hub.AuthMode{hub.AuthModeTailscale, "", "anonymous"} {
		mgr := hub.NewTunnelManager(hub.TunnelManagerOptions{
			Home:       fx.root,
			ConfigPath: fx.configPath,
			StateDir:   fx.stateDir,
			AuthMode:   badAuth,
			BindAddr:   fx.bindAddr,
			State:      fx.state,
		})
		_, err := mgr.Apply(context.Background(), hubapi.TunnelApplyRequest{
			Provider:  "relay",
			PublicURL: "https://alice.relay.example.test",
			RelayURL:  fx.relayBase,
			Subdomain: "alice",
		}, []byte(fx.relayToken))
		if err == nil {
			t.Fatalf("expected refusal for auth mode %q", badAuth)
		}
	}

	// 2. Non-loopback bind addresses (0.0.0.0, [::], LAN IP, zero port, matching artifact_bind) MUST be refused.
	badBinds := []netip.AddrPort{
		netip.MustParseAddrPort("0.0.0.0:7443"),
		netip.MustParseAddrPort("[::]:7443"),
		netip.MustParseAddrPort("192.168.1.50:7443"),
		netip.MustParseAddrPort("127.0.0.1:0"),
	}
	for _, b := range badBinds {
		mgr := hub.NewTunnelManager(hub.TunnelManagerOptions{
			Home:       fx.root,
			ConfigPath: fx.configPath,
			StateDir:   fx.stateDir,
			AuthMode:   hub.AuthModePasskey,
			BindAddr:   b,
			State:      fx.state,
		})
		_, err := mgr.Apply(context.Background(), hubapi.TunnelApplyRequest{
			Provider:  "relay",
			PublicURL: "https://alice.relay.example.test",
			RelayURL:  fx.relayBase,
			Subdomain: "alice",
		}, []byte(fx.relayToken))
		if err == nil {
			t.Fatalf("expected refusal for non-loopback/invalid bind %s", b)
		}
	}

	// Binding equal to artifact_bind MUST be refused.
	artMgr := hub.NewTunnelManager(hub.TunnelManagerOptions{
		Home:         fx.root,
		ConfigPath:   fx.configPath,
		StateDir:     fx.stateDir,
		AuthMode:     hub.AuthModePasskey,
		BindAddr:     fx.bindAddr,
		ArtifactBind: fx.bindAddr.String(),
		State:        fx.state,
	})
	if _, err := artMgr.Apply(context.Background(), hubapi.TunnelApplyRequest{
		Provider:  "relay",
		PublicURL: "https://alice.relay.example.test",
		RelayURL:  fx.relayBase,
		Subdomain: "alice",
	}, []byte(fx.relayToken)); err == nil {
		t.Fatal("expected refusal when bind matches artifact_bind")
	}

	// 3. Invalid public_url values (http://, localhost, IP, *.trycloudflare.com, credentials, paths/queries, control chars) MUST be refused.
	goodMgr := hub.NewTunnelManager(hub.TunnelManagerOptions{
		Home:       fx.root,
		ConfigPath: fx.configPath,
		StateDir:   fx.stateDir,
		AuthMode:   hub.AuthModePasskey,
		BindAddr:   fx.bindAddr,
		State:      fx.state,
	})
	t.Cleanup(goodMgr.Stop)

	badURLs := []string{
		"",
		"http://alice.relay.example.test",
		"http://localhost:7443",
		"https://localhost:7443",
		"https://192.168.1.10",
		"https://[::1]:7443",
		"https://random-words.trycloudflare.com",
		"https://user:pass@alice.relay.example.test",
		"https://alice.relay.example.test/subpath",
		"https://alice.relay.example.test?foo=bar",
		"https://alice.relay.example.test\n",
	}
	for _, u := range badURLs {
		_, err := goodMgr.Apply(context.Background(), hubapi.TunnelApplyRequest{
			Provider:  "relay",
			PublicURL: u,
			RelayURL:  fx.relayBase,
			Subdomain: "alice",
		}, []byte(fx.relayToken))
		if err == nil {
			t.Fatalf("expected refusal for public_url %q", u)
		}
	}

	// 4. Zero-passkeys unauthenticated Hub (with NO active setup link) MUST be refused.
	unauthFx := newTunnelTestFixture(t, "https://alice.relay.example.test", false)
	unauthMgr := hub.NewTunnelManager(hub.TunnelManagerOptions{
		Home:       unauthFx.root,
		ConfigPath: unauthFx.configPath,
		StateDir:   unauthFx.stateDir,
		AuthMode:   hub.AuthModePasskey,
		BindAddr:   unauthFx.bindAddr,
		State:      unauthFx.state,
	})
	t.Cleanup(unauthMgr.Stop)

	if _, err := unauthMgr.Apply(context.Background(), hubapi.TunnelApplyRequest{
		Provider:  "relay",
		PublicURL: "https://alice.relay.example.test",
		RelayURL:  unauthFx.relayBase,
		Subdomain: "alice",
	}, []byte(unauthFx.relayToken)); err == nil {
		t.Fatal("expected refusal for zero-passkeys unauthenticated hub with no active setup link")
	}

	// Once a live single-use /setup/<token> bootstrap is issued, tunnel startup IS permitted.
	setupTok, err := hubapi.IssueSetupLink(unauthFx.stateDir, 15*time.Minute)
	if err != nil {
		t.Fatalf("IssueSetupLink: %v", err)
	}
	setupTok.Zero()
	if _, err := unauthMgr.Apply(context.Background(), hubapi.TunnelApplyRequest{
		Provider:  "relay",
		PublicURL: "https://alice.relay.example.test",
		RelayURL:  unauthFx.relayBase,
		Subdomain: "alice",
	}, []byte(unauthFx.relayToken)); err != nil {
		t.Fatalf("expected bootstrap tunnel Apply with active setup link to succeed, got %v", err)
	}
	if err := unauthMgr.Disconnect(context.Background()); err != nil {
		t.Fatalf("Disconnect(bootstrap): %v", err)
	}

	// Also verify hub.ValidateConfig rejects non-loopback bind & non-HTTPS public_url with [tunnel].
	nonLoopCfg := hub.Config{
		Auth:      hub.AuthModePasskey,
		Bind:      "0.0.0.0:7443",
		Knowledge: fx.knowledge,
		PublicURL: "https://alice.relay.example.test",
		Tunnel: &relay.TunnelConfig{
			Provider:  relay.ProviderRelay,
			RelayURL:  fx.relayBase,
			Subdomain: "alice",
			TokenFile: filepath.Join(fx.stateDir, "tunnel.token"),
		},
	}
	if _, err := hub.ValidateConfig(nonLoopCfg); err == nil {
		t.Fatal("expected ValidateConfig to reject 0.0.0.0 bind with [tunnel]")
	}
	nonHTTPSCfg := nonLoopCfg
	nonHTTPSCfg.Bind = "127.0.0.1:7443"
	nonHTTPSCfg.PublicURL = "http://localhost:7443"
	if _, err := hub.ValidateConfig(nonHTTPSCfg); err == nil {
		t.Fatal("expected ValidateConfig to reject http://localhost public_url with [tunnel]")
	}
}

func TestTunnelManagerTokenSymlinkRefusalWipeAndLiveRelayE2E(t *testing.T) {
	fx := newTunnelTestFixture(t, "https://alice.relay.example.test", true)
	mgr := hub.NewTunnelManager(hub.TunnelManagerOptions{
		Home:       fx.root,
		ConfigPath: fx.configPath,
		StateDir:   fx.stateDir,
		AuthMode:   hub.AuthModePasskey,
		BindAddr:   fx.bindAddr,
		State:      fx.state,
	})
	t.Cleanup(mgr.Stop)
	fx.state.WithTunnelManager(mgr)

	// 1. Symlinked tunnel.token MUST be refused via safefs.
	outsideTarget := filepath.Join(fx.root, "outside.txt")
	if err := os.WriteFile(outsideTarget, []byte("do-not-overwrite"), 0o600); err != nil {
		t.Fatalf("write outsideTarget: %v", err)
	}
	tokenPath := filepath.Join(fx.stateDir, "tunnel.token")
	if err := os.Symlink(outsideTarget, tokenPath); err != nil {
		t.Fatalf("Symlink tunnel.token: %v", err)
	}
	symTokBuf := []byte(fx.relayToken)
	if _, err := mgr.Apply(context.Background(), hubapi.TunnelApplyRequest{
		Provider:  "relay",
		PublicURL: "https://alice.relay.example.test",
		RelayURL:  fx.relayBase,
		Subdomain: "alice",
	}, symTokBuf); !errors.Is(err, safefs.ErrSymlink) {
		t.Fatalf("Apply with symlinked tunnel.token err = %v, want safefs.ErrSymlink", err)
	}
	// Token buffer must STILL be wiped even on error!
	if !bytes.Equal(symTokBuf, make([]byte, len(symTokBuf))) {
		t.Fatal("expected tokenBytes buffer to be wiped on Apply refusal")
	}
	if err := os.Remove(tokenPath); err != nil {
		t.Fatalf("remove symlink: %v", err)
	}

	// 2. Live loopback relay start -> connected -> HTTP request -> Disconnect -> stopped.
	genBefore := fx.state.UIEvents.Current()
	tokBuf := []byte(fx.relayToken)
	res, err := mgr.Apply(context.Background(), hubapi.TunnelApplyRequest{
		Provider:  "relay",
		PublicURL: "https://alice.relay.example.test",
		RelayURL:  fx.relayBase,
		Subdomain: "alice",
	}, tokBuf)
	if err != nil {
		t.Fatalf("Apply(live relay): %v", err)
	}
	if res.Migrated {
		t.Fatalf("unexpected origin migration when public_url already matched: %+v", res)
	}
	// Verify caller's tokenBytes buffer was wiped.
	if !bytes.Equal(tokBuf, make([]byte, len(tokBuf))) {
		t.Fatal("expected tokenBytes buffer to be wiped after Apply")
	}

	// Verify tunnel.token permissions are strictly 0600.
	info, err := os.Lstat(tokenPath)
	if err != nil {
		t.Fatalf("Lstat tunnel.token: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("tunnel.token mode = %04o, want 0600", info.Mode().Perm())
	}

	// Verify hub.toml was updated atomically (mode 0600) with [tunnel] and zero plaintext token.
	cfgRaw, err := os.ReadFile(fx.configPath) // #nosec G304 -- test temp path
	if err != nil {
		t.Fatalf("ReadFile hub.toml: %v", err)
	}
	if strings.Contains(string(cfgRaw), fx.relayToken) {
		t.Fatal("hub.toml leaked plaintext tunnel token")
	}
	parsedCfg, err := hub.ParseConfigTOML(cfgRaw)
	if err != nil || parsedCfg.Tunnel == nil || parsedCfg.Tunnel.Provider != relay.ProviderRelay {
		t.Fatalf("re-parsed hub.toml = (%+v, %v), want [tunnel] relay", parsedCfg, err)
	}

	// Wait for live telemetry to transition to "connected".
	deadline := time.Now().Add(5 * time.Second)
	var st hubapi.TunnelStatus
	for time.Now().Before(deadline) {
		st = fx.state.TunnelStatus()
		if st.State == string(relay.TunnelStateConnected) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if st.State != string(relay.TunnelStateConnected) {
		t.Fatalf("TunnelStatus().State = %q, want connected (last_error=%q)", st.State, st.LastError)
	}
	if !st.Enabled || st.Provider != "relay" || !st.HasToken || st.LastConnectedAt.IsZero() {
		t.Fatalf("unexpected connected status: %+v", st)
	}
	if fx.state.UIEvents.Current() <= genBefore {
		t.Fatal("expected UIEvents generation to bump on tunnel connect")
	}

	// Verify TunnelStatus JSON never echoes the raw token.
	stJSON, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("Marshal TunnelStatus: %v", err)
	}
	if strings.Contains(string(stJSON), fx.relayToken) {
		t.Fatalf("TunnelStatus JSON leaked raw token: %s", string(stJSON))
	}

	// Send real HTTP request through the relay to the Hub loopback backend.
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, fx.relayBase+"/healthz", http.NoBody)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	req.Host = "alice.relay.example.test"
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("GET via relay: %v", err)
	}
	body, readErr := io.ReadAll(resp.Body)
	if cErr := resp.Body.Close(); cErr != nil {
		t.Fatalf("close resp body: %v", cErr)
	}
	if readErr != nil || resp.StatusCode != http.StatusOK || string(body) != "hub-loopback-ok" {
		t.Fatalf("relay response = (%d, %q, %v), want (200, hub-loopback-ok, nil)", resp.StatusCode, string(body), readErr)
	}

	// Disconnect immediately stops supervisor, wipes/removes tunnel.token, clears [tunnel] from hub.toml.
	genBeforeDisc := fx.state.UIEvents.Current()
	if dErr := mgr.Disconnect(context.Background()); dErr != nil {
		t.Fatalf("Disconnect: %v", dErr)
	}
	afterDisc := fx.state.TunnelStatus()
	if afterDisc.Enabled || afterDisc.State != string(relay.TunnelStateStopped) || afterDisc.HasToken || afterDisc.Provider != "" {
		t.Fatalf("unexpected status after Disconnect: %+v", afterDisc)
	}
	if fx.state.UIEvents.Current() <= genBeforeDisc {
		t.Fatal("expected UIEvents generation to bump on Disconnect")
	}
	if _, statErr := os.Lstat(tokenPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected tunnel.token to be removed on Disconnect, got err=%v", statErr)
	}
	cfgAfter, err := hub.LoadConfig(fx.configPath)
	if err != nil {
		t.Fatalf("LoadConfig after Disconnect: %v", err)
	}
	if cfgAfter.Tunnel != nil {
		t.Fatalf("expected [tunnel] cleared from hub.toml after Disconnect, got %+v", cfgAfter.Tunnel)
	}
}

func TestTunnelManagerSafeLocalhostToHTTPSOriginMigration(t *testing.T) {
	fx := newTunnelTestFixture(t, "http://localhost:7443", true)
	mgr := hub.NewTunnelManager(hub.TunnelManagerOptions{
		Home:       fx.root,
		ConfigPath: fx.configPath,
		StateDir:   fx.stateDir,
		AuthMode:   hub.AuthModePasskey,
		BindAddr:   fx.bindAddr,
		State:      fx.state,
	})
	t.Cleanup(mgr.Stop)
	fx.state.WithTunnelManager(mgr)

	// Sign in on the loopback origin and confirm session is active.
	oldCookieTok := fx.state.Writer.Auth.SignIn("cred-localhost", "")
	oldHdr := http.Header{"Cookie": []string{fx.state.Writer.Auth.CookieName() + "=" + oldCookieTok.Expose()}}
	if _, ok := fx.state.Writer.Auth.Session(oldHdr); !ok {
		t.Fatal("expected initial localhost session to be active")
	}

	// Configure a stable HTTPS tunnel -> triggers safe origin migration.
	res, err := mgr.Apply(context.Background(), hubapi.TunnelApplyRequest{
		Provider:  "relay",
		PublicURL: "https://alice.relay.example.test",
		RelayURL:  fx.relayBase,
		Subdomain: "alice",
	}, []byte(fx.relayToken))
	if err != nil {
		t.Fatalf("Apply(origin migration): %v", err)
	}
	if !res.Migrated {
		t.Fatal("expected Migrated=true when moving from http://localhost to https://<host>")
	}
	if res.PreviousOrigin != "http://localhost:7443" || res.NewOrigin != "https://alice.relay.example.test" {
		t.Fatalf("unexpected migration origins: prev=%q new=%q", res.PreviousOrigin, res.NewOrigin)
	}
	prefix := "https://alice.relay.example.test/setup/"
	if !strings.HasPrefix(res.SetupLink, prefix) {
		t.Fatalf("SetupLink = %q, want prefix %q", res.SetupLink, prefix)
	}
	setupHex := strings.TrimPrefix(res.SetupLink, prefix)
	if len(setupHex) != 64 || !hubapi.IsSetupLinkValid(fx.stateDir, setupHex) {
		t.Fatalf("issued migration setup link %q is not a valid 64-hex active setup link", setupHex)
	}

	// Runtime origin, RPID, and hub.toml public_url are updated atomically.
	if got := fx.state.Writer.CurrentOrigin(); got != "https://alice.relay.example.test" {
		t.Fatalf("Writer.CurrentOrigin() = %q, want https://alice.relay.example.test", got)
	}
	if got := fx.state.Writer.RPID(); got != "alice.relay.example.test" {
		t.Fatalf("Writer.RPID() = %q, want alice.relay.example.test", got)
	}
	if got := fx.state.Writer.Auth.CookieName(); got != webauth.CookieName {
		t.Fatalf("Auth.CookieName() = %q, want %q (Secure HTTPS cookie)", got, webauth.CookieName)
	}
	// Old loopback session is invalidated.
	if _, ok := fx.state.Writer.Auth.Session(oldHdr); ok {
		t.Fatal("expected old loopback session to be invalidated after origin migration")
	}
	cfgAfter, err := hub.LoadConfig(fx.configPath)
	if err != nil {
		t.Fatalf("LoadConfig after migration: %v", err)
	}
	if cfgAfter.PublicURL != "https://alice.relay.example.test" {
		t.Fatalf("hub.toml public_url = %q, want https://alice.relay.example.test", cfgAfter.PublicURL)
	}
}

func TestTunnelManagerApplyDisconnectApplyCycle(t *testing.T) {
	fx := newTunnelTestFixture(t, "https://alice.relay.example.test", true)
	mgr := hub.NewTunnelManager(hub.TunnelManagerOptions{
		Home:       fx.root,
		ConfigPath: fx.configPath,
		StateDir:   fx.stateDir,
		AuthMode:   hub.AuthModePasskey,
		BindAddr:   fx.bindAddr,
		State:      fx.state,
	})
	t.Cleanup(mgr.Stop)
	fx.state.WithTunnelManager(mgr)

	waitConnected := func(round string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			st := mgr.Status()
			if st.State == string(relay.TunnelStateConnected) {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("%s: timed out waiting for connected status (got %+v)", round, mgr.Status())
	}

	probeRelay := func(round string) {
		t.Helper()
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, fx.relayBase+"/cycle", http.NoBody)
		if err != nil {
			t.Fatalf("%s NewRequest: %v", round, err)
		}
		req.Host = "alice.relay.example.test"
		resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
		if err != nil {
			t.Fatalf("%s GET via relay: %v", round, err)
		}
		body, readErr := io.ReadAll(resp.Body)
		if cErr := resp.Body.Close(); cErr != nil {
			t.Fatalf("%s close body: %v", round, cErr)
		}
		if readErr != nil || resp.StatusCode != http.StatusOK || string(body) != "hub-loopback-ok" {
			t.Fatalf("%s relay response = (%d, %q, %v), want 200 hub-loopback-ok", round, resp.StatusCode, string(body), readErr)
		}
	}

	// Cycle 1: Apply -> connected -> HTTP OK -> Disconnect -> stopped.
	if _, err := mgr.Apply(context.Background(), hubapi.TunnelApplyRequest{
		Provider:  "relay",
		PublicURL: "https://alice.relay.example.test",
		RelayURL:  fx.relayBase,
		Subdomain: "alice",
	}, []byte(fx.relayToken)); err != nil {
		t.Fatalf("Apply #1: %v", err)
	}
	waitConnected("cycle 1")
	probeRelay("cycle 1")

	if err := mgr.Disconnect(context.Background()); err != nil {
		t.Fatalf("Disconnect #1: %v", err)
	}
	stDisc := mgr.Status()
	if stDisc.Enabled || stDisc.State != string(relay.TunnelStateStopped) || stDisc.HasToken {
		t.Fatalf("status after Disconnect #1 = %+v, want stopped/disabled/no-token", stDisc)
	}

	// Cycle 2: Apply again -> connected -> HTTP OK -> Disconnect.
	if _, err := mgr.Apply(context.Background(), hubapi.TunnelApplyRequest{
		Provider:  "relay",
		PublicURL: "https://alice.relay.example.test",
		RelayURL:  fx.relayBase,
		Subdomain: "alice",
	}, []byte(fx.relayToken)); err != nil {
		t.Fatalf("Apply #2: %v", err)
	}
	waitConnected("cycle 2")
	probeRelay("cycle 2")

	if err := mgr.Disconnect(context.Background()); err != nil {
		t.Fatalf("Disconnect #2: %v", err)
	}
	if st := mgr.Status(); st.Enabled || st.State != string(relay.TunnelStateStopped) || st.HasToken {
		t.Fatalf("status after Disconnect #2 = %+v, want stopped/disabled/no-token", st)
	}
}

func TestTunnelManagerRollbackOnFailureAndSetupLinkCleanup(t *testing.T) {
	// Subcase A: PrepareTunnel failure rolls back pre-existing tunnel.token and leaves hub.toml untouched.
	fx := newTunnelTestFixture(t, "https://alice.relay.example.test", true)
	mgr := hub.NewTunnelManager(hub.TunnelManagerOptions{
		Home:       fx.root,
		ConfigPath: fx.configPath,
		StateDir:   fx.stateDir,
		AuthMode:   hub.AuthModePasskey,
		BindAddr:   fx.bindAddr,
		State:      fx.state,
	})
	t.Cleanup(mgr.Stop)

	tokenPath := filepath.Join(fx.stateDir, "tunnel.token")
	const priorToken = "prior-valid-tunnel-token-999999" // #nosec G101 -- synthetic test token
	if err := safefs.WriteAtomicPath(tokenPath, []byte(priorToken), 0o600); err != nil {
		t.Fatalf("seed prior tunnel.token: %v", err)
	}
	origCfg, err := os.ReadFile(fx.configPath) // #nosec G304 -- test temp path
	if err != nil {
		t.Fatalf("read orig hub.toml: %v", err)
	}

	t.Setenv("MIXTAPE_CLOUDFLARED", filepath.Join(fx.root, "does-not-exist-cloudflared"))
	if _, applyErr := mgr.Apply(context.Background(), hubapi.TunnelApplyRequest{
		Provider:  "cloudflared",
		PublicURL: "https://alice.relay.example.test",
	}, []byte("replacement-token-that-must-rollback")); applyErr == nil {
		t.Fatal("expected PrepareTunnel failure for missing cloudflared binary")
	}
	gotTok, err := os.ReadFile(tokenPath) // #nosec G304 -- test temp path
	if err != nil || string(gotTok) != priorToken {
		t.Fatalf("expected prior tunnel.token restored on rollback, got (%q, %v)", string(gotTok), err)
	}
	gotCfg, err := os.ReadFile(fx.configPath) // #nosec G304 -- test temp path
	if err != nil || !bytes.Equal(gotCfg, origCfg) {
		t.Fatalf("expected hub.toml untouched after PrepareTunnel failure")
	}

	// Subcase B: Origin migration failure rolls back hub.toml, removes newly written tunnel.token,
	// AND revokes the freshly minted 15-minute setup link so no orphaned link stays on disk.
	migFx := newTunnelTestFixture(t, "http://localhost:7443", true)
	migMgr := hub.NewTunnelManager(hub.TunnelManagerOptions{
		Home:       migFx.root,
		ConfigPath: migFx.configPath,
		StateDir:   migFx.stateDir,
		AuthMode:   hub.AuthModePasskey,
		BindAddr:   migFx.bindAddr,
		State:      migFx.state,
	})
	t.Cleanup(migMgr.Stop)

	origMigCfg, err := os.ReadFile(migFx.configPath) // #nosec G304 -- test temp path
	if err != nil {
		t.Fatalf("read orig mig hub.toml: %v", err)
	}
	// Corrupt passkeys.json on disk so in-memory HasKeys() passes guard #4,
	// but signer.Open inside MigrateOrigin fails after IssueSetupLink + UpdateConfigFileTunnel!
	passkeysPath := filepath.Join(migFx.stateDir, signer.PasskeysFile)
	if wErr := safefs.WriteAtomicPath(passkeysPath, []byte("{corrupt-json"), 0o600); wErr != nil {
		t.Fatalf("corrupt passkeys.json: %v", wErr)
	}

	if _, migErr := migMgr.Apply(context.Background(), hubapi.TunnelApplyRequest{
		Provider:  "relay",
		PublicURL: "https://alice.relay.example.test",
		RelayURL:  migFx.relayBase,
		Subdomain: "alice",
	}, []byte(migFx.relayToken)); migErr == nil {
		t.Fatal("expected Apply to fail when MigrateOrigin cannot open signer")
	}

	// Verify hub.toml rolled back.
	afterMigCfg, err := os.ReadFile(migFx.configPath) // #nosec G304 -- test temp path
	if err != nil || !bytes.Equal(afterMigCfg, origMigCfg) {
		t.Fatalf("expected hub.toml rolled back on MigrateOrigin failure:\ngot:\n%s\nwant:\n%s", string(afterMigCfg), string(origMigCfg))
	}
	// Verify newly written tunnel.token removed on rollback.
	if _, stErr := os.Lstat(filepath.Join(migFx.stateDir, "tunnel.token")); !errors.Is(stErr, os.ErrNotExist) {
		t.Fatalf("expected tunnel.token removed on MigrateOrigin rollback, got err=%v", stErr)
	}
	// Verify zero active setup links remain on disk.
	setupRaw, err := os.ReadFile(filepath.Join(migFx.stateDir, signer.SetupLinksFile)) // #nosec G304 -- test temp path
	if err == nil {
		var parsed struct {
			Links []struct {
				Hash string `json:"hash"`
			} `json:"links"`
		}
		if uErr := json.Unmarshal(setupRaw, &parsed); uErr != nil {
			t.Fatalf("parse setup-links.json: %v", uErr)
		}
		if len(parsed.Links) != 0 {
			t.Fatalf("expected freshly minted setup link revoked on MigrateOrigin failure, found %d links", len(parsed.Links))
		}
	}
}

func TestTunnelManagerDisconnectResetsStatusOnConfigError(t *testing.T) {
	fx := newTunnelTestFixture(t, "https://alice.relay.example.test", true)
	mgr := hub.NewTunnelManager(hub.TunnelManagerOptions{
		Home:       fx.root,
		ConfigPath: fx.configPath,
		StateDir:   fx.stateDir,
		AuthMode:   hub.AuthModePasskey,
		BindAddr:   fx.bindAddr,
		State:      fx.state,
	})
	t.Cleanup(mgr.Stop)
	fx.state.WithTunnelManager(mgr)

	if _, err := mgr.Apply(context.Background(), hubapi.TunnelApplyRequest{
		Provider:  "relay",
		PublicURL: "https://alice.relay.example.test",
		RelayURL:  fx.relayBase,
		Subdomain: "alice",
	}, []byte(fx.relayToken)); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	// Corrupt hub.toml so UpdateConfigFileTunnel fails during Disconnect.
	if err := safefs.WriteAtomicPath(fx.configPath, []byte("not valid toml === [[["), 0o600); err != nil {
		t.Fatalf("corrupt hub.toml: %v", err)
	}

	genBefore := fx.state.UIEvents.Current()
	if err := mgr.Disconnect(context.Background()); err == nil {
		t.Fatal("expected Disconnect to surface config update error")
	}

	// Status MUST still be reset to stopped/disabled/no-token and UIEvents bumped!
	st := mgr.Status()
	if st.Enabled || st.State != string(relay.TunnelStateStopped) || st.HasToken || st.Provider != "" {
		t.Fatalf("expected status reset despite config error, got %+v", st)
	}
	if fx.state.UIEvents.Current() <= genBefore {
		t.Fatal("expected UIEvents generation bumped on Disconnect even when config update fails")
	}
	if _, err := os.Lstat(filepath.Join(fx.stateDir, "tunnel.token")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected tunnel.token deleted during Disconnect, got err=%v", err)
	}
}

func TestValidateTunnelPublicURLAndArtifactBindParsing(t *testing.T) {
	invalidURLs := []string{
		"https://..",
		"https://.",
		"https://.example.test",
		"https://example.test.",
		"https://a..b.test",
		"https://-bad.example.test",
		"https://hub.example.test:",
		"https://hub.example.test:0",
		"https://hub.example.test:99999",
		"https://hub.example.test:abc",
	}
	for _, raw := range invalidURLs {
		if got, err := hub.ValidateTunnelPublicURL(raw); err == nil {
			t.Fatalf("ValidateTunnelPublicURL(%q) = %q, want error", raw, got)
		}
	}
	validURLs := map[string]string{
		"https://Hub.Example.Test":      "https://hub.example.test",
		"https://hub.example.test:8443": "https://hub.example.test:8443",
	}
	for raw, want := range validURLs {
		got, err := hub.ValidateTunnelPublicURL(raw)
		if err != nil || got != want {
			t.Fatalf("ValidateTunnelPublicURL(%q) = (%q, %v), want (%q, nil)", raw, got, err, want)
		}
	}

	// Verify equivalent netip.AddrPort representations of artifact_bind are caught.
	fx := newTunnelTestFixture(t, "https://alice.relay.example.test", true)
	v6Mgr := hub.NewTunnelManager(hub.TunnelManagerOptions{
		Home:         fx.root,
		ConfigPath:   fx.configPath,
		StateDir:     fx.stateDir,
		AuthMode:     hub.AuthModePasskey,
		BindAddr:     netip.MustParseAddrPort("[::1]:7443"),
		ArtifactBind: "[0:0:0:0:0:0:0:1]:7443",
		State:        fx.state,
	})
	if _, err := v6Mgr.Apply(context.Background(), hubapi.TunnelApplyRequest{
		Provider:  "relay",
		PublicURL: "https://alice.relay.example.test",
		RelayURL:  fx.relayBase,
		Subdomain: "alice",
	}, []byte(fx.relayToken)); err == nil {
		t.Fatal("expected refusal when IPv6 loopback bind equals expanded artifact_bind")
	}

	wildMgr := hub.NewTunnelManager(hub.TunnelManagerOptions{
		Home:         fx.root,
		ConfigPath:   fx.configPath,
		StateDir:     fx.stateDir,
		AuthMode:     hub.AuthModePasskey,
		BindAddr:     netip.MustParseAddrPort("127.0.0.1:7443"),
		ArtifactBind: "0.0.0.0:7443",
		State:        fx.state,
	})
	if _, err := wildMgr.Apply(context.Background(), hubapi.TunnelApplyRequest{
		Provider:  "relay",
		PublicURL: "https://alice.relay.example.test",
		RelayURL:  fx.relayBase,
		Subdomain: "alice",
	}, []byte(fx.relayToken)); err == nil {
		t.Fatal("expected refusal when loopback bind port collides with unspecified artifact_bind")
	}
}
