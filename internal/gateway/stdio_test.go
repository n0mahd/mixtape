//go:build unix

package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/keystore"
)

func TestBoundedLineReaderDropsOversizedAndContinues(t *testing.T) {
	readAll := func(input []byte, max int) []string {
		lr := newBoundedLineReader(bytes.NewReader(input), 16, max)
		var out []string
		for {
			line, tooLong, err := lr.next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if tooLong {
				out = append(out, "<TOO_LONG>")
			} else {
				out = append(out, string(line))
			}
		}
		return out
	}

	long := strings.Repeat("x", 100)
	input := "short\n" + long + "\n{\"id\":1}\n\nlast"
	got := readAll([]byte(input), 32)
	want := []string{"short", "<TOO_LONG>", `{"id":1}`, "", "last"}
	if !slices.Equal(got, want) {
		t.Fatalf("mismatch:\ngot:  %v\nwant: %v", got, want)
	}

	gotExact := readAll([]byte("abcd\nabcde\n"), 4)
	if !slices.Equal(gotExact, []string{"abcd", "<TOO_LONG>"}) {
		t.Fatalf("exact boundary mismatch: %v", gotExact)
	}

	gotLast := readAll([]byte(long), 32)
	if !slices.Equal(gotLast, []string{"<TOO_LONG>"}) {
		t.Fatalf("trailing long line mismatch: %v", gotLast)
	}

	if gotEmpty := readAll(nil, 32); len(gotEmpty) != 0 {
		t.Fatalf("expected empty output, got %v", gotEmpty)
	}
}

func TestBoundedLineReaderEndlessStreamDoesNotGrowBuffer(t *testing.T) {
	pr, pw := io.Pipe()
	go func() {
		chunk := bytes.Repeat([]byte{'a'}, 64*1024)
		for range 256 {
			_, wErr := pw.Write(chunk)
			ignoreErr(wErr)
		}
		_, wErr := pw.Write([]byte("\n{}\n"))
		ignoreErr(wErr)
		closeIgnoreErr(pw)
	}()

	lr := newBoundedLineReader(pr, 4096, 1024)
	_, tooLong, err := lr.next()
	if err != nil || !tooLong {
		t.Fatalf("expected tooLong, got tooLong=%v err=%v", tooLong, err)
	}
	line, tooLong, err := lr.next()
	if err != nil || tooLong || string(line) != "{}" {
		t.Fatalf("expected {}, got %q tooLong=%v err=%v", string(line), tooLong, err)
	}
}

func TestPendingTableSweepsCanceledAndCapsSize(t *testing.T) {
	p := newPendingTable(2)
	ctxA, cancelA := context.WithCancel(context.Background())
	ctxB, cancelB := context.WithCancel(context.Background())
	defer cancelB()
	ctxC := context.Background()

	p.insert(1, pendingEntry{ctx: ctxA, theirID: "a", reply: make(chan map[string]any, 1)})
	p.insert(2, pendingEntry{ctx: ctxB, theirID: "b", reply: make(chan map[string]any, 1)})
	if p.hasRoom() {
		t.Fatalf("expected full table")
	}

	cancelA()
	if !p.hasRoom() {
		t.Fatalf("expected room after canceling caller A")
	}
	if _, ok := p.take(1); ok {
		t.Fatalf("abandoned call 1 should be swept")
	}

	p.insert(3, pendingEntry{ctx: ctxC, theirID: "c", reply: make(chan map[string]any, 1)})
	if p.hasRoom() {
		t.Fatalf("expected full table again")
	}

	cancelB()
	p.sweep()
	if _, ok := p.take(2); ok {
		t.Fatalf("abandoned call 2 should be swept")
	}
	entry3, ok := p.take(3)
	if !ok || entry3.theirID != "c" {
		t.Fatalf("expected entry 3, got %+v ok=%v", entry3, ok)
	}
}

func TestBuildSandboxedCmdGetsOnlyKeysAndNeverLoaderVars(t *testing.T) {
	tmp := t.TempDir()
	ks, err := keystore.OpenOrInit(filepath.Join(tmp, "state"))
	if err != nil {
		t.Fatalf("keystore: %v", err)
	}
	sec := crypto.NewSecretBytes([]byte("made-up-key"))
	if setErr := ks.Set("fake", sec); setErr != nil {
		t.Fatalf("ks.Set: %v", setErr)
	}
	sec.Zero()

	sc := startConfig{
		keystore: ks,
		home:     filepath.Join(tmp, "home"),
		folder:   filepath.Join(tmp, "state/mcp-servers/x"),
		walls: Walls{
			Isolation: Isolation{Kind: IsolationBwrap, Path: "/usr/bin/bwrap"},
		},
	}
	folders, err := makeChildFolders(sc.folder)
	if err != nil {
		t.Fatalf("makeChildFolders: %v", err)
	}
	defer folders.cleanupWork()

	okCfg := HubCommand{
		Command: "/usr/bin/true",
		Env: map[string]EnvValue{
			"TOKEN": SecretEnv("fake"),
			"MODE":  PlainEnv("read"),
		},
		Network: false,
	}
	cmd, loaded, ok := buildSandboxedCmd(context.Background(), okCfg, sc, folders)
	if !ok || cmd == nil {
		t.Fatalf("expected valid sandboxed cmd")
	}
	for _, s := range loaded {
		s.Zero()
	}

	if !slices.Equal(cmd.Env, []string{"TOKEN=made-up-key"}) {
		t.Fatalf("bwrap env should hold only keystore secrets, got %v", cmd.Env)
	}
	if slices.Contains(cmd.Args, "made-up-key") {
		t.Fatalf("secret leaked into bwrap argv: %v", cmd.Args)
	}
	if slices.Contains(cmd.Args, "--share-net") {
		t.Fatalf("unexpected --share-net for network=false: %v", cmd.Args)
	}
	var setKeys []string
	for i := 0; i+1 < len(cmd.Args); i++ {
		if cmd.Args[i] == "--setenv" {
			setKeys = append(setKeys, cmd.Args[i+1])
		}
	}
	if !slices.Equal(setKeys, []string{"HOME", "PATH", "MODE"}) {
		t.Fatalf("unexpected --setenv keys: %v", setKeys)
	}

	for _, bad := range []string{
		"LD_PRELOAD", "LD_AUDIT", "LD_LIBRARY_PATH", "GCONV_PATH", "GLIBC_TUNABLES", "HOME", "PATH",
	} {
		for _, v := range []EnvValue{PlainEnv("/tmp/evil.so"), SecretEnv("fake")} {
			badCfg := HubCommand{
				Command: "/usr/bin/true",
				Env:     map[string]EnvValue{bad: v},
				Network: false,
			}
			if _, _, allowed := buildSandboxedCmd(context.Background(), badCfg, sc, folders); allowed {
				t.Fatalf("loader env %s (%+v) must be rejected", bad, v)
			}
		}
	}
}

// --- Real bwrap stdio supervisor integration tests ---

type hubTestFixture struct {
	t      *testing.T
	tmp    string
	marker string
	gw     *Gateway
	token  string
}

func newHubFixture(t *testing.T, key string, start bool) *hubTestFixture {
	t.Helper()
	iso := requireRealBwrap(t)
	tmp := t.TempDir()
	gw, err := Open(tmp, tmp)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { closeIgnoreErr(gw) })
	gw.SetWalls(Walls{Isolation: iso})
	tok, err := gw.Tokens.Issue("c1", "laptop", "me")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if key != "" {
		s := crypto.NewSecretBytes([]byte(key))
		if setErr := gw.Keystore().Set("fake", s); setErr != nil {
			t.Fatalf("Keystore.Set: %v", setErr)
		}
		s.Zero()
	}
	f := &hubTestFixture{
		t:      t,
		tmp:    tmp,
		marker: filepath.Join(tmp, "mcp-servers/fake/home/starts"),
		gw:     gw,
		token:  tok,
	}
	if start {
		gw.SetServers([]*Server{fakeHubServer(t, "fake", nil)})
	}
	return f
}

func fakeHubServer(t *testing.T, name string, extraArgs []string) *Server {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	return &Server{
		Name: name,
		Kind: ServerKindHub,
		Hub: &HubConfig{
			Command: exe,
			Args:    extraArgs,
			Env: map[string]EnvValue{
				"FAKE_MCP_SERVER": PlainEnv("1"),
				"FAKE_KEY":        SecretEnv("fake"),
			},
			Network: true,
		},
		Tools: StringSet("check_key", "crash", "flood"),
	}
}

func (f *hubTestFixture) post(body string) (int, string) {
	status, _, resp := postServerRequest(f.gw, f.token, "fake", http.MethodPost, body, nil)
	return status, resp
}

func (f *hubTestFixture) call(id int, tool string) (int, string) {
	b, mErr := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  "tools/call",
		"params":  map[string]any{"name": tool, "arguments": map[string]any{}},
	})
	if mErr != nil {
		f.t.Fatalf("marshal call: %v", mErr)
	}
	return f.post(string(b))
}

func (f *hubTestFixture) waitForKeyPresent() string {
	f.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		_, body := f.call(9, "check_key")
		if strings.Contains(body, "key present") && strings.Contains(body, "cwd private at") {
			return body
		}
		time.Sleep(100 * time.Millisecond)
	}
	f.t.Fatalf("timed out waiting for key present and private cwd")
	return ""
}

func (f *hubTestFixture) starts() int {
	b, err := os.ReadFile(f.marker)
	if err != nil {
		return 0
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return 0
	}
	return len(lines)
}

func TestHubRunServerLifecycleKeyRestartFloodAndWorkFolders(t *testing.T) {
	h := newHubFixture(t, testFakeKey, true)

	// Handshake, notification, discover fallback, filtered list, allowed/refused calls.
	s, body := h.post(`{"jsonrpc":"2.0","id":"a","method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`)
	if s != http.StatusOK || !strings.Contains(body, `"id":"a"`) || !strings.Contains(body, "fake") {
		t.Fatalf("unexpected initialize response (%d): %s", s, body)
	}
	s, _ = h.post(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if s != http.StatusAccepted {
		t.Fatalf("expected 202 for notification, got %d", s)
	}
	_, body = h.post(`{"jsonrpc":"2.0","id":"discover","method":"server/discover"}`)
	if !strings.Contains(body, "-32601") {
		t.Fatalf("expected -32601 for server/discover: %s", body)
	}

	_, body = h.post(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if !strings.Contains(body, "check_key") || strings.Contains(body, "hidden") {
		t.Fatalf("allowlist failed to filter tools/list: %s", body)
	}

	firstBody := h.waitForKeyPresent()
	if !strings.Contains(firstBody, "env clean") || strings.Contains(firstBody, testFakeKey) {
		t.Fatalf("unexpected check_key output: %s", firstBody)
	}
	_, body = h.call(4, "hidden")
	if !strings.Contains(body, "doesn't allow") {
		t.Fatalf("expected hidden tool refusal: %s", body)
	}
	if h.starts() != 1 {
		t.Fatalf("expected 1 start, got %d", h.starts())
	}

	// Oversized 20 MiB line is dropped while child stays alive and answers next response.
	_, body = h.call(8, "flood")
	if !strings.Contains(body, "after the flood") {
		t.Fatalf("expected answer after oversized flood line, got: %s", body)
	}
	if h.starts() != 1 {
		t.Fatalf("expected child to stay alive after flood, got %d starts", h.starts())
	}

	// Extract first work folder, crash child, verify restart gets fresh work folder and cleans old.
	extractCWD := func(raw string) string {
		var v map[string]any
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		res, okR := v["result"].(map[string]any)
		if !okR {
			t.Fatalf("missing result in %s", raw)
		}
		content, okC := res["content"].([]any)
		if !okC || len(content) == 0 {
			t.Fatalf("missing content in %s", raw)
		}
		firstItem, okF := content[0].(map[string]any)
		if !okF {
			t.Fatalf("missing content[0] in %s", raw)
		}
		txt := strField(firstItem, "text")
		idx := strings.LastIndex(txt, " at ")
		return txt[idx+4:]
	}
	firstCWD := extractCWD(firstBody)
	if _, err := os.Stat(firstCWD); err != nil {
		t.Fatalf("expected first work folder to exist: %v", err)
	}
	_, body = h.call(5, "crash")
	if !strings.Contains(body, "error") {
		t.Fatalf("expected error on crash: %s", body)
	}
	eventually(t, 10*time.Second, func() bool {
		_, err := os.Stat(firstCWD)
		return os.IsNotExist(err)
	}, "old work folder removed after crash")
	secondBody := h.waitForKeyPresent()
	secondCWD := extractCWD(secondBody)
	if firstCWD == secondCWD {
		t.Fatalf("expected new work folder on restart, both were %s", firstCWD)
	}
	if h.starts() != 2 {
		t.Fatalf("expected 2 starts after crash, got %d", h.starts())
	}

	// KeyChanged restarts preserving home; changing args wipes home.
	planted := filepath.Join(filepath.Dir(h.marker), ".npmrc")
	if err := os.WriteFile(planted, []byte("cached"), 0o600); err != nil {
		t.Fatalf("WriteFile planted: %v", err)
	}
	h.gw.KeyChanged("other")
	time.Sleep(250 * time.Millisecond)
	if h.starts() != 2 {
		t.Fatalf("unrelated KeyChanged should not restart server")
	}
	h.gw.KeyChanged("fake")
	eventually(t, 10*time.Second, func() bool { return h.starts() == 3 }, "restart on KeyChanged")
	if _, err := os.Stat(planted); err != nil {
		t.Fatalf("key-only restart should preserve home: %v", err)
	}

	h.gw.SetServers([]*Server{fakeHubServer(t, "fake", []string{"--quiet"})})
	eventually(t, 10*time.Second, func() bool {
		_, err := os.Stat(planted)
		return os.IsNotExist(err) && h.starts() == 1
	}, "changed args wipes home and restarts")

	// Removing server stops child and removes its folder.
	h.gw.SetServers(nil)
	s, _ = h.post(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if s != http.StatusNotFound {
		t.Fatalf("expected 404 after removal, got %d", s)
	}
	folder := filepath.Join(h.tmp, "mcp-servers/fake")
	eventually(t, 10*time.Second, func() bool {
		_, err := os.Stat(folder)
		return os.IsNotExist(err)
	}, "removed server folder deleted")
}

func TestHubRunServerWaitsForMissingKeyAndRespectsGuard(t *testing.T) {
	// Missing key: does not start until key is written to keystore.
	h := newHubFixture(t, "", true)
	time.Sleep(400 * time.Millisecond)
	if h.starts() != 0 {
		t.Fatalf("server should wait when keystore key is missing")
	}
	sec := crypto.NewSecretBytes([]byte(testFakeKey))
	if err := h.gw.Keystore().Set("fake", sec); err != nil {
		t.Fatalf("Keystore.Set: %v", err)
	}
	sec.Zero()
	eventually(t, 10*time.Second, func() bool { return h.starts() == 1 }, "server starts once key is set")

	// Guard refusal prevents startup.
	h2 := newHubFixture(t, testFakeKey, false)
	h2.gw.SetGuard(func(_ HubCommand) error { return errors.New("not here") })
	h2.gw.SetServers([]*Server{fakeHubServer(t, "fake", nil)})
	time.Sleep(600 * time.Millisecond)
	if h2.starts() != 0 {
		t.Fatalf("guard-refused server must never start")
	}
}

func TestRunSandboxedChildNoDeadlockOnEarlyExitFlood(t *testing.T) {
	t.Run("startup flood and early exit", func(t *testing.T) {
		ctx := context.Background()
		// Blasts 64 invalid lines (> lineCh buffer of 16) and exits immediately,
		// triggering a write or handshake error while stdout fills lineCh.
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", `i=0; while [ "$i" -lt 64 ]; do echo "junk-$i"; i=$((i+1)); done; exit 1`)
		calls := make(chan stdioCall, 1)
		initW := newInitWatch()

		done := make(chan struct{})
		go func() {
			defer close(done)
			runSandboxedChild(ctx, cmd, calls, initW)
		}()

		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("runSandboxedChild deadlocked when child flooded stdout and exited early")
		}
	})

	t.Run("mid-call flood and early exit drains pending call", func(t *testing.T) {
		ctx := context.Background()
		script := `
read line
echo '{"jsonrpc":"2.0","id":0,"result":{"protocolVersion":"2025-11-25","capabilities":{},"serverInfo":{"name":"flood","version":"1"}}}'
read notif
read call
i=0
while [ "$i" -lt 64 ]; do
  echo "not-json-$i"
  i=$((i+1))
done
exit 1
`
		cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script)
		calls := make(chan stdioCall, 1)
		initW := newInitWatch()

		done := make(chan struct{})
		go func() {
			defer close(done)
			runSandboxedChild(ctx, cmd, calls, initW)
		}()

		if _, ready := initW.waitReady(ctx, 5*time.Second); !ready {
			t.Fatalf("child failed to initialize")
		}

		reply := make(chan map[string]any, 1)
		calls <- stdioCall{
			ctx:   ctx,
			msg:   map[string]any{"jsonrpc": "2.0", "id": 99, "method": "tools/call", "params": map[string]any{"name": "x"}},
			reply: reply,
		}

		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("runSandboxedChild deadlocked after mid-call stdout flood and exit")
		}

		select {
		case resp := <-reply:
			if resp["id"] != 99 {
				t.Fatalf("expected drained reply with original id 99, got %+v", resp)
			}
			if _, hasErr := resp["error"]; !hasErr {
				t.Fatalf("expected unavailable RPC error for drained call, got %+v", resp)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("expected pending call to be drained on child exit")
		}
	})
}
