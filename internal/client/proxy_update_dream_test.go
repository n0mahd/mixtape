package client

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/n0mahd/mixtape/internal/core/dream"
	"github.com/n0mahd/mixtape/internal/crypto"
)

func TestMCPProxyBridgeSessionFramingAndNoTokenLeak(t *testing.T) {
	const fakeToken = "atg_0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

	var mu sync.Mutex
	var seenSessions []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+fakeToken {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		var msg map[string]any
		if decErr := json.NewDecoder(r.Body).Decode(&msg); decErr != nil {
			_ = decErr
		}
		method, ok := msg["method"].(string)
		if !ok {
			method = ""
		}
		mu.Lock()
		seenSessions = append(seenSessions, r.Header.Get("Mcp-Session-Id"))
		mu.Unlock()

		switch method {
		case "initialize":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Mcp-Session-Id", "sess-99")
			if encErr := json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg["id"],
				"result":  map[string]any{"serverInfo": map[string]any{"name": "mixtape"}},
			}); encErr != nil {
				_ = encErr
			}
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			w.Header().Set("Content-Type", "text/event-stream")
			if _, wErr := io.WriteString(w, "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":2,\"result\":{\"tools\":[{\"name\":\"read_skill\"}]}}\n\n"); wErr != nil {
				_ = wErr
			}
		default:
			http.Error(w, "unknown method", http.StatusBadRequest)
		}
	}))
	defer srv.Close()

	oversized := `{"jsonrpc":"2.0","id":9,"data":"` + strings.Repeat("x", 200) + `"}` + "\n"
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize"}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
	}, "\n") + "\n" + oversized

	var stdout, stderr bytes.Buffer
	if err := RunMCPProxyLoop(context.Background(), srv.Client(), srv.URL+"/gateway/mixtape", NewSecretString(fakeToken), strings.NewReader(input), &stdout, &stderr, 180); err != nil {
		t.Fatalf("RunMCPProxyLoop: %v", err)
	}
	if strings.Contains(stdout.String(), fakeToken) || strings.Contains(stderr.String(), fakeToken) {
		t.Fatal("MCP proxy leaked gateway token")
	}

	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 JSON-RPC responses (init, tools/list, oversized error), got %d:\n%s", len(lines), stdout.String())
	}
	if !strings.Contains(lines[0], `"mixtape"`) || !strings.Contains(lines[1], `"read_skill"`) || !strings.Contains(lines[2], `-32600`) {
		t.Fatalf("unexpected proxy output lines: %v", lines)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(seenSessions) != 3 || seenSessions[0] != "" || seenSessions[1] != "sess-99" || seenSessions[2] != "sess-99" {
		t.Fatalf("expected Mcp-Session-Id propagation, got %v", seenSessions)
	}
}

type fakeBuildSource struct {
	data []byte
}

func (f fakeBuildSource) DownloadBuild(_ context.Context, _ string, out io.Writer, _ int64) error {
	_, err := out.Write(f.data)
	return err
}

func TestSelfUpdateVerifiedSwapBadHashRefusalAndRollback(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	layout := NewUpdateLayout(tmp)

	// Install initial working script at ~/.local/bin/mxtp.
	if err := os.MkdirAll(filepath.Dir(layout.BinLink), 0o750); err != nil {
		t.Fatal(err)
	}
	oldBinBytes := []byte("#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo \"mxtp 0.1.0\"; exit 0; fi\nexit 0\n")
	if err := os.WriteFile(layout.BinLink, oldBinBytes, 0o700); err != nil { //nolint:gosec // test executable script
		t.Fatal(err)
	}

	// 1. Bad-hash download MUST be refused without modifying ~/.local/bin/mxtp.
	goodNewBytes := []byte("#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo \"mxtp 0.1.4\"; exit 0; fi\nexit 0\n")
	goodSum := sha256.Sum256(goodNewBytes)
	goodHex := hex.EncodeToString(goodSum[:])

	badOut := ApplySelfUpdate(ctx, UpdateRequest{
		Layout:    layout,
		Target:    "linux-x86_64",
		Expected:  crypto.ClientBuild{SHA256: goodHex},
		ChildArgs: []string{"run", "--after-self-update"},
		Now:       1000,
	}, fakeBuildSource{data: []byte("tampered binary")}, nil)
	if badOut.Kind != UpdateOutcomeProblem || badOut.Problem == nil {
		t.Fatalf("expected refused problem on hash mismatch, got %+v", badOut)
	}
	if st, ok := LoadUpdateState(layout.State); !ok || st.Status != UpdateRefused {
		t.Fatalf("expected UpdateRefused state, got %+v ok=%v", st, ok)
	}

	// 2. Failing first run MUST automatically roll back to previous binary.
	failingNewBytes := []byte("#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then echo \"mxtp 0.1.5\"; exit 0; fi\nexit 1\n")
	failSum := sha256.Sum256(failingNewBytes)
	failHex := hex.EncodeToString(failSum[:])

	rbOut := ApplySelfUpdate(ctx, UpdateRequest{
		Layout:    layout,
		Target:    "linux-x86_64",
		Expected:  crypto.ClientBuild{SHA256: failHex},
		ChildArgs: []string{"run", "--after-self-update"},
		Now:       2000,
	}, fakeBuildSource{data: failingNewBytes}, nil)
	if rbOut.Kind != UpdateOutcomeProblem || rbOut.Problem == nil {
		t.Fatalf("expected rolled-back problem, got %+v", rbOut)
	}
	if st, ok := LoadUpdateState(layout.State); !ok || st.Status != UpdateRolledBack {
		t.Fatalf("expected UpdateRolledBack state, got %+v ok=%v", st, ok)
	}
	// Verify current link points back to old binary.
	oldSum := sha256.Sum256(oldBinBytes)
	oldPref := hex.EncodeToString(oldSum[:])[:16]
	curTarget, err := os.Readlink(layout.CurrentLink())
	if err != nil || !strings.Contains(curTarget, oldPref) {
		t.Fatalf("expected rollback to %s, current -> %q (err=%v)", oldPref, curTarget, err)
	}

	// 3. Verified good build swaps atomically and settles.
	settled := false
	okOut := ApplySelfUpdate(ctx, UpdateRequest{
		Layout:    layout,
		Target:    "linux-x86_64",
		Expected:  crypto.ClientBuild{SHA256: goodHex},
		ChildArgs: []string{"run", "--after-self-update"},
		Now:       6000, // after retry window
	}, fakeBuildSource{data: goodNewBytes}, func() {
		settled = true
	})
	if okOut.Kind != UpdateOutcomeUpdated || !settled {
		t.Fatalf("expected UpdateOutcomeUpdated + settled, got %+v settled=%v", okOut, settled)
	}
	if st, ok := LoadUpdateState(layout.State); !ok || st.Status != UpdateOK {
		t.Fatalf("expected UpdateOK state, got %+v", st)
	}
}

func TestSelfUpdateRejectsSymlinkedBinaryAndVersionsDir(t *testing.T) {
	ctx := context.Background()

	// Part A: Symlinked cached binary must be rejected by buildComplete and probeBinary
	// before probeBinary ever executes it.
	tmpA := t.TempDir()
	layoutA := NewUpdateLayout(tmpA)
	markerA := filepath.Join(tmpA, "executed-a")
	evilBinA := filepath.Join(tmpA, "evil-bin")
	evilScriptA := []byte("#!/bin/sh\ntouch \"" + markerA + "\"\necho \"mxtp 0.9.9\"\n")
	if err := os.WriteFile(evilBinA, evilScriptA, 0o700); err != nil { //nolint:gosec // test script
		t.Fatal(err)
	}
	evilSumA := sha256.Sum256(evilScriptA)
	evilHexA := hex.EncodeToString(evilSumA[:])
	prefA := evilHexA[:16]

	verDirA := filepath.Join(layoutA.VersionsDir(), prefA)
	if err := os.MkdirAll(verDirA, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(evilBinA, filepath.Join(verDirA, "mxtp")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(verDirA, installCompleteTag), []byte(evilHexA+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if buildComplete(layoutA, evilHexA) {
		t.Fatal("buildComplete must reject symlinked cached binary")
	}
	if err := probeBinary(ctx, filepath.Join(verDirA, "mxtp")); err == nil {
		t.Fatal("probeBinary must reject symlinked binary")
	}
	if _, err := os.Stat(markerA); err == nil {
		t.Fatal("symlinked binary was executed despite rejection!")
	}

	// Part B: Symlinked versions directory must be rejected before staging or executing.
	tmpB := t.TempDir()
	layoutB := NewUpdateLayout(tmpB)
	if err := os.MkdirAll(filepath.Dir(layoutB.BinLink), 0o750); err != nil {
		t.Fatal(err)
	}
	oldBinBytes := []byte("#!/bin/sh\necho \"mxtp 0.1.0\"\n")
	if err := os.WriteFile(layoutB.BinLink, oldBinBytes, 0o700); err != nil { //nolint:gosec // test script
		t.Fatal(err)
	}
	if err := os.MkdirAll(layoutB.Lib, 0o750); err != nil {
		t.Fatal(err)
	}

	markerB := filepath.Join(tmpB, "executed-b")
	evilScriptB := []byte("#!/bin/sh\ntouch \"" + markerB + "\"\necho \"mxtp 0.9.9\"\n")
	evilSumB := sha256.Sum256(evilScriptB)
	evilHexB := hex.EncodeToString(evilSumB[:])
	prefB := evilHexB[:16]

	outsideVersions := filepath.Join(tmpB, "outside-versions")
	if err := os.MkdirAll(filepath.Join(outsideVersions, prefB), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideVersions, prefB, "mxtp"), evilScriptB, 0o700); err != nil { //nolint:gosec // test script
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outsideVersions, prefB, installCompleteTag), []byte(evilHexB+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideVersions, layoutB.VersionsDir()); err != nil {
		t.Fatal(err)
	}

	if buildComplete(layoutB, evilHexB) {
		t.Fatal("buildComplete must reject symlinked versions dir")
	}
	if err := probeBinary(ctx, layoutB.BinaryPath(prefB)); err == nil {
		t.Fatal("probeBinary must reject binary under symlinked versions dir")
	}
	outB := ApplySelfUpdate(ctx, UpdateRequest{
		Layout:    layoutB,
		Target:    "linux-x86_64",
		Expected:  crypto.ClientBuild{SHA256: evilHexB},
		ChildArgs: []string{"run", "--after-self-update"},
		Now:       1000,
	}, fakeBuildSource{data: evilScriptB}, nil)
	if outB.Kind != UpdateOutcomeProblem {
		t.Fatalf("expected UpdateOutcomeProblem for symlinked versions dir, got %+v", outB)
	}
	if _, err := os.Stat(markerB); err == nil {
		t.Fatal("binary under symlinked versions dir was executed despite rejection!")
	}
}

func TestSafeSegRejectsSlashWhileSafePathAllowsMultiSegment(t *testing.T) {
	if _, err := safeSeg("foo/bar", "secret"); err == nil {
		t.Fatal("safeSeg must reject slash in single-segment names")
	}
	if _, err := safeSeg("my_secret-1.0", "secret"); err != nil {
		t.Fatalf("safeSeg rejected valid segment: %v", err)
	}
	if _, err := safePath("hosts/box-1/notes.md", "note"); err != nil {
		t.Fatalf("safePath rejected valid multi-segment path: %v", err)
	}
	for _, bad := range []string{"", "/leading", "trailing/", "a//b", "a/../b", "."} {
		if _, err := safePath(bad, "note"); err == nil {
			t.Fatalf("safePath must reject %q", bad)
		}
	}
}

func TestDreamSessionCounterAndDynamicScopes(t *testing.T) {
	home := t.TempDir()
	claudeDir := filepath.Join(home, ".claude", "projects", "demo")
	if err := os.MkdirAll(claudeDir, 0o750); err != nil {
		t.Fatal(err)
	}
	// Valid session file.
	if err := os.WriteFile(filepath.Join(claudeDir, "s1.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Deny-listed filename (must be ignored).
	if err := os.WriteFile(filepath.Join(claudeDir, "history.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Symlinked session file (must be refused via Lstat).
	if err := os.Symlink(filepath.Join(claudeDir, "s1.jsonl"), filepath.Join(claudeDir, "link.jsonl")); err != nil {
		t.Fatal(err)
	}

	if n := CountRecentSessions(home, 0); n != 1 {
		t.Fatalf("expected exactly 1 counted session, got %d", n)
	}

	// Dynamic scope tool allowlist checks.
	tools := DynamicDreamTools(dream.Scopes{
		Memory:       dream.ScopeOn,
		Instructions: dream.ScopeSuggest,
		Skills:       dream.ScopeOff,
	})
	if !slices.Contains(tools, "upsert_memory") || !slices.Contains(tools, "propose_edit") {
		t.Fatalf("missing expected tools: %v", tools)
	}
	if slices.Contains(tools, "upsert_instruction") || slices.Contains(tools, "upsert_skill") || slices.Contains(tools, "read_skill") {
		t.Fatalf("dynamic allowlist violated Off/Suggest boundaries: %v", tools)
	}
}

func TestAdminNounsDispatch(t *testing.T) {
	var seenPaths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenPaths = append(seenPaths, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		if encErr := json.NewEncoder(w).Encode(map[string]any{"message": "ok", "skills": []any{}}); encErr != nil {
			_ = encErr
		}
	}))
	defer srv.Close()

	hc := NewHubHTTPClientWith(srv.Client())
	tok := NewSecretString("cli-token")

	cases := [][2]string{
		{"skills", "list"},
		{"instructions", "list"},
		{"memory", "list"},
		{"hooks", "list"},
		{"mcp", "list"},
		{"subagents", "list"},
		{"artifacts", "list"},
		{"review", "list"},
		{"proposals", "list"},
		{"projects", "list"},
		{"cookies", "list"},
		{"sync", "status"},
		{"settings", "show"},
		{"board", "status"},
		{"agents", "list"},
	}
	for _, tc := range cases {
		var out, errOut bytes.Buffer
		if err := RunAdminNoun(context.Background(), hc, srv.URL, tok, tc[0], []string{tc[1], "--json"}, strings.NewReader(""), &out, &errOut); err != nil {
			t.Fatalf("RunAdminNoun(%s %s): %v", tc[0], tc[1], err)
		}
	}
	if len(seenPaths) != len(cases) {
		t.Fatalf("expected %d admin API calls, got %d: %v", len(cases), len(seenPaths), seenPaths)
	}
}
