package webview

import (
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDispatchIPCBridgeNonceAndFrameURLFailClosed(t *testing.T) {
	const (
		hub        = "https://hub.example.ts.net:7443"
		validNonce = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
		wrongNonce = "fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	)

	var called atomic.Int32
	evalCh := make(chan string, 8)
	evalFn := func(js string) { evalCh <- js }

	cfg := &Config{
		HubOrigin:   hub,
		BridgeNonce: validNonce,
		OnIPC: func(method, _ string, _ json.RawMessage) (any, error) {
			called.Add(1)
			return map[string]string{"method": method}, nil
		},
	}

	// 1. Untrusted iframe / missing nonce -> dropped fail-closed, OnIPC never invoked.
	dispatchIPC(cfg, `{"id":"1","method":"get_status","params":{}}`, hub+"/_desktop/this-machine", hub+"/_desktop/this-machine", false, evalFn)
	// 2. Wrong nonce -> dropped fail-closed, OnIPC never invoked.
	dispatchIPC(cfg, `{"id":"2","nonce":"`+wrongNonce+`","method":"get_status","params":{}}`, hub+"/_desktop/this-machine", hub+"/_desktop/this-machine", false, evalFn)
	// 3. Empty BridgeNonce in config -> dropped fail-closed.
	emptyCfg := &Config{HubOrigin: hub, BridgeNonce: "", OnIPC: cfg.OnIPC}
	dispatchIPC(emptyCfg, `{"id":"3","nonce":"","method":"get_status","params":{}}`, hub+"/_desktop/this-machine", hub+"/_desktop/this-machine", false, evalFn)

	time.Sleep(50 * time.Millisecond)
	if called.Load() != 0 {
		t.Fatalf("OnIPC called %d times for missing/wrong nonce, want 0", called.Load())
	}
	select {
	case js := <-evalCh:
		t.Fatalf("unexpected evalJS for invalid nonce: %s", js)
	default:
	}

	// 4. macOS navigation-race mismatch: webViewURI is trusted, frameURI is untrusted artifact -> refused.
	dispatchIPC(cfg, `{"id":"4","nonce":"`+validNonce+`","method":"get_status","params":{}}`, hub+"/_desktop/this-machine", hub+"/a/untrusted", true, evalFn)
	select {
	case js := <-evalCh:
		if !strings.Contains(js, `"security_error"`) || !strings.Contains(js, `false`) {
			t.Fatalf("expected security_error for untrusted frameURI, got: %s", js)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for security_error on untrusted frameURI")
	}
	if called.Load() != 0 {
		t.Fatalf("OnIPC called for untrusted frameURI")
	}

	// 5. macOS navigation-race mismatch: empty frameURI -> refused.
	dispatchIPC(cfg, `{"id":"5","nonce":"`+validNonce+`","method":"get_status","params":{}}`, hub+"/_desktop/this-machine", "", true, evalFn)
	select {
	case js := <-evalCh:
		if !strings.Contains(js, `"security_error"`) || !strings.Contains(js, `false`) {
			t.Fatalf("expected security_error for empty frameURI, got: %s", js)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for security_error on empty frameURI")
	}
	if called.Load() != 0 {
		t.Fatalf("OnIPC called for empty frameURI")
	}

	// 6. Valid nonce + trusted webViewURI + trusted frameURI -> succeeds.
	dispatchIPC(cfg, `{"id":"6","nonce":"`+validNonce+`","method":"get_status","params":{}}`, hub+"/_desktop/this-machine", hub+"/_desktop/this-machine", true, evalFn)
	select {
	case js := <-evalCh:
		if !strings.Contains(js, `true`) || !strings.Contains(js, `"get_status"`) {
			t.Fatalf("expected successful resolve JS, got: %s", js)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for valid IPC resolve")
	}
	if called.Load() != 1 {
		t.Fatalf("OnIPC call count = %d, want 1", called.Load())
	}
}

func TestOpenExternalURLValidation(t *testing.T) {
	badURLs := []string{
		"",
		"javascript:alert(1)",
		"file:///etc/passwd",
		"https://",
		"http://",
		"https:///just-a-path",
		"http:///path?x=1",
	}
	for _, u := range badURLs {
		if err := OpenExternalURL(u); err == nil {
			t.Errorf("OpenExternalURL(%q) = nil, want error", u)
		}
	}
}
