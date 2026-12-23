package localui

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func TestLocalUIHooksRendersCustomHookCleanly(t *testing.T) {
	home := setupRichLocalHome(t)
	knowledge := filepath.Join(home, ".local", "share", "mixtape", "sources", "knowledge")
	mustWriteFile(t, filepath.Join(knowledge, "hooks", "lifecycle-router", "hook.toml"),
		[]byte("description = \"Handle lifecycle events in code\"\nmode = \"custom\"\nevents = [\"session-start\", \"user-prompt\", \"stop\"]\nrun = \"run.sh\"\n"), 0o600)
	mustWriteFile(t, filepath.Join(knowledge, "hooks", "lifecycle-router", "run.sh"),
		[]byte("#!/bin/sh\nexit 0\n"), 0o700)

	srv, err := New(Config{Home: home, InitialOnline: false})
	if err != nil {
		t.Fatalf("New server failed: %v", err)
	}
	defer closeTestServer(t, srv)

	client := &http.Client{}
	resp := doReq(t, client, http.MethodGet, srv.LocalURL("/hooks"), nil, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /hooks status=%d", resp.StatusCode)
	}
	for _, want := range []string{
		"lifecycle-router",
		`<span class="badge badge-muted">Custom</span>`,
		"session start, user prompt, agent stops",
		"guard-rm",
		"before a tool runs",
	} {
		if !strings.Contains(resp.Body, want) {
			t.Errorf("localui /hooks missing %q", want)
		}
	}
}
