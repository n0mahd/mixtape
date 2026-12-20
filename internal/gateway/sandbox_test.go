//go:build unix

package gateway

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/internal/crypto"
)

const (
	testWalledKey = "test-key-not-real-walls-0001"
	testFakeKey   = "test-key-not-real-0001"
)

// TestMain intercepts subprocess invocations inside bubblewrap so the compiled
// Go test binary itself serves as the walled/fake stdio MCP child without any
// external scripts or helper binaries.
func TestMain(m *testing.M) {
	if os.Getenv("WALLED_SERVER") != "" {
		runWalledHelper()
		os.Exit(0)
	}
	if os.Getenv("FAKE_MCP_SERVER") != "" {
		runFakeMCPHelper()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func runWalledHelper() {
	switch os.Getenv("WALLED_ROLE") {
	case "fork":
		exe, err := os.Executable()
		if err != nil {
			os.Exit(2)
		}
		// #nosec G204 -- test helper binary spawning itself inside sandbox.
		cmd := exec.CommandContext(context.Background(), exe)
		cmd.Env = append(os.Environ(), "WALLED_ROLE=hold")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			os.Exit(3)
		}
		os.Exit(0)
	case "hold":
		port := os.Getenv("HOLD_PORT")
		var d net.Dialer
		// #nosec G704 -- loopback test listener port inside sandbox test helper.
		conn, err := d.DialContext(context.Background(), "tcp", "127.0.0.1:"+port)
		if err != nil {
			os.Exit(4)
		}
		_, wErr := io.WriteString(conn, "held\n")
		ignoreErr(wErr)
		for {
			time.Sleep(time.Second)
		}
	}

	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(os.Stdout)
	for sc.Scan() {
		var req map[string]any
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			continue
		}
		method, okM := req["method"].(string)
		if !okM {
			continue
		}
		var result any
		switch method {
		case "initialize":
			result = map[string]any{
				"protocolVersion": "2025-11-25",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "walled", "version": "1"},
			}
		case "tools/call":
			params, okP := req["params"].(map[string]any)
			var name string
			if okP {
				name = strField(params, "name")
			}
			var text string
			if name == "daemon" {
				exe, err := os.Executable()
				if err != nil {
					text = "exe err: " + err.Error()
				} else {
					// #nosec G204 -- test helper binary spawning itself inside sandbox.
					cmd := exec.CommandContext(context.Background(), exe)
					cmd.Env = append(os.Environ(), "WALLED_ROLE=fork")
					runErr := cmd.Run()
					if runErr != nil {
						text = "fork err: " + runErr.Error()
					} else {
						text = "forked ok"
					}
				}
			} else {
				b, mErr := json.Marshal(probeInsideSandbox())
				ignoreErr(mErr)
				text = string(b)
			}
			result = map[string]any{
				"content": []any{map[string]any{"type": "text", "text": text}},
			}
		default:
			continue
		}
		ignoreErr(enc.Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      req["id"],
			"result":  result,
		}))
	}
}

func probeInsideSandbox() map[string]any {
	tag := os.Getenv("TAG")
	cwd, cwdErr := os.Getwd()
	ignoreErr(cwdErr)
	entries, rdErr := os.ReadDir(cwd)
	ignoreErr(rdErr)
	cwdWasEmpty := len(entries) == 0
	ignoreErr(os.WriteFile(filepath.Join(cwd, "mine"), []byte("x"), 0o600))
	if tag != "" {
		// #nosec G303,G703 -- runs inside bubblewrap's isolated private --tmpfs /tmp to test /tmp isolation.
		ignoreErr(os.WriteFile(filepath.Join("/tmp", tag), []byte("x"), 0o600))
	}
	var tmpNames []string
	if tmpEntries, err := os.ReadDir("/tmp"); err == nil {
		for _, e := range tmpEntries {
			tmpNames = append(tmpNames, e.Name())
		}
	}

	seen := make(map[string]bool)
	if probeEnv := os.Getenv("PROBE"); probeEnv != "" {
		for _, p := range strings.Split(probeEnv, "\n") {
			if p == "" {
				continue
			}
			// #nosec G703 -- sandbox probe helper checking visibility of test paths inside bwrap.
			_, err := os.Lstat(p)
			seen[p] = err == nil
		}
	}

	procStatus, psErr := os.ReadFile("/proc/self/status")
	ignoreErr(psErr)
	statusField := func(prefix string) string {
		for _, line := range strings.Split(string(procStatus), "\n") {
			if rest, ok := strings.CutPrefix(line, prefix); ok {
				return strings.TrimSpace(rest)
			}
		}
		return ""
	}

	netOK := false
	if port := os.Getenv("NET_PORT"); port != "" {
		d := net.Dialer{Timeout: 2 * time.Second}
		// #nosec G704 -- loopback test listener port inside sandbox probe helper.
		if conn, err := d.DialContext(context.Background(), "tcp", "127.0.0.1:"+port); err == nil {
			_, wErr := io.WriteString(conn, "hello\n")
			closeIgnoreErr(conn)
			netOK = wErr == nil
		}
	}

	listed := make(map[string][]string)
	if listEnv := os.Getenv("LIST"); listEnv != "" {
		for _, d := range strings.Split(listEnv, "\n") {
			if d == "" {
				continue
			}
			var names []string
			if dirEntries, err := os.ReadDir(d); err == nil {
				for _, e := range dirEntries {
					names = append(names, e.Name())
				}
			}
			slices.Sort(names)
			listed[d] = names
		}
	}

	envKeys := make([]string, 0)
	for _, kv := range os.Environ() {
		if k, _, ok := strings.Cut(kv, "="); ok {
			envKeys = append(envKeys, k)
		}
	}
	slices.Sort(envKeys)

	pathVal := os.Getenv("PATH")
	pathAllVisible := true
	for _, d := range filepath.SplitList(pathVal) {
		// #nosec G703 -- sandbox probe verifying every PATH component inside bwrap exists.
		fi, err := os.Stat(d)
		if err != nil || !fi.IsDir() {
			pathAllVisible = false
			break
		}
	}

	return map[string]any{
		"key":              os.Getenv("FAKE_KEY") == testWalledKey,
		"env":              envKeys,
		"seen":             seen,
		"cwd":              cwd,
		"cwd_was_empty":    cwdWasEmpty,
		"tmp":              tmpNames,
		"no_new_privs":     statusField("NoNewPrivs:"),
		"caps":             statusField("CapEff:"),
		"pid":              os.Getpid(),
		"net":              netOK,
		"home":             os.Getenv("HOME"),
		"path":             pathVal,
		"path_all_visible": pathAllVisible,
		"listed":           listed,
	}
}

func runFakeMCPHelper() {
	hasKey := os.Getenv("FAKE_KEY") == testFakeKey
	_, leakedEnv := os.LookupEnv("GOPATH")
	cwd, cwdErr := os.Getwd()
	ignoreErr(cwdErr)
	entries, rdErr := os.ReadDir(cwd)
	ignoreErr(rdErr)
	fi, stErr := os.Stat(cwd)
	ignoreErr(stErr)
	privateCWD := len(entries) == 0 && fi != nil && (fi.Mode().Perm()&0o777) == 0o700

	homeDir := os.Getenv("HOME")
	if homeDir != "" {
		// #nosec G304,G703 -- test helper writing start marker inside sandbox HOME.
		if f, err := os.OpenFile(filepath.Join(homeDir, "starts"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err == nil {
			_, wErr := io.WriteString(f, "started\n")
			ignoreErr(wErr)
			closeIgnoreErr(f)
		}
	}

	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	enc := json.NewEncoder(os.Stdout)
	for sc.Scan() {
		var req map[string]any
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil {
			continue
		}
		method, okM := req["method"].(string)
		if !okM {
			continue
		}
		var result any
		switch method {
		case "initialize":
			result = map[string]any{
				"protocolVersion": "2025-11-25",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "fake", "version": "1"},
			}
		case "tools/list":
			result = map[string]any{
				"tools": []any{
					map[string]any{"name": "check_key"},
					map[string]any{"name": "crash"},
					map[string]any{"name": "flood"},
					map[string]any{"name": "hidden"},
				},
			}
		case "tools/call":
			params, okP := req["params"].(map[string]any)
			var name string
			if okP {
				name = strField(params, "name")
			}
			switch name {
			case "crash":
				os.Exit(3)
			case "flood":
				chunk := bytes.Repeat([]byte{'a'}, 1024*1024)
				for range 20 {
					_, wErr := os.Stdout.Write(chunk)
					ignoreErr(wErr)
				}
				_, wErr := os.Stdout.Write([]byte("\n"))
				ignoreErr(wErr)
				result = map[string]any{
					"content": []any{map[string]any{"type": "text", "text": "after the flood"}},
				}
			default:
				keyStr := "missing"
				if hasKey {
					keyStr = "present"
				}
				envStr := "clean"
				if leakedEnv {
					envStr = "leaked"
				}
				cwdStr := "shared"
				if privateCWD {
					cwdStr = "private"
				}
				result = map[string]any{
					"content": []any{map[string]any{
						"type": "text",
						"text": fmt.Sprintf("key %s env %s cwd %s at %s", keyStr, envStr, cwdStr, cwd),
					}},
				}
			}
		default:
			continue
		}
		// Send a server-initiated request first to verify the bridge refuses it.
		_, wErr := io.WriteString(os.Stdout, `{"jsonrpc":"2.0","id":"s1","method":"roots/list"}`+"\n")
		ignoreErr(wErr)
		ignoreErr(enc.Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      req["id"],
			"result":  result,
		}))
	}
}

func mkTestPath(t *testing.T, p string, isFile bool) {
	t.Helper()
	if isFile {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatalf("MkdirAll: %v", err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatalf("WriteFile: %v", err)
		}
	} else if err := os.MkdirAll(p, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
}

func TestBroadFoldersAreNeverShown(t *testing.T) {
	rules := newSandboxRules("/home/u", nil)
	cases := []struct {
		dir string
		ok  bool
	}{
		{"/", false},
		{"/home", false},
		{"/home/u", false},
		{"/home/u/.local", false},
		{"/home/u/.cargo", false},
		{"/home/u/.cargo/bin", true},
		{"/home/u/.local/share/mise/installs/node/22", true},
		{"/srv", false},
		{"/srv/tools", true},
	}
	for _, tc := range cases {
		if got := rules.narrow(tc.dir); got != tc.ok {
			t.Errorf("narrow(%q) = %v, want %v", tc.dir, got, tc.ok)
		}
	}
}

func TestOnlyNarrowUnhiddenPathsAreRead(t *testing.T) {
	// Keep Unix socket path well under macOS's 104-byte sun_path limit.
	tmp, err := os.MkdirTemp("/tmp", "mt-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() {
		if rmErr := os.RemoveAll(tmp); rmErr != nil {
			t.Errorf("RemoveAll(%q): %v", tmp, rmErr)
		}
	})
	root, err := filepath.EvalSymlinks(tmp)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	home := filepath.Join(root, "home")
	state := filepath.Join(home, ".local/state/mixtape-hub")
	mkTestPath(t, filepath.Join(state, "keystore/identity.txt"), true)
	mkTestPath(t, filepath.Join(home, ".ssh/id_test"), true)
	mkTestPath(t, filepath.Join(home, ".config/gh/hosts.yml"), true)
	mkTestPath(t, filepath.Join(home, ".t3/token"), true)
	mkTestPath(t, filepath.Join(home, ".local/share/opencode/auth.json"), true)
	mkTestPath(t, filepath.Join(home, ".bash_history"), true)
	mkTestPath(t, filepath.Join(home, "Projects/app/bin/server"), true)
	mkTestPath(t, filepath.Join(home, "tools/x/readme"), true)
	mkTestPath(t, filepath.Join(root, "elsewhere/lib"), false)
	if sErr := os.Symlink(state, filepath.Join(home, "tools/into-state")); sErr != nil {
		t.Fatalf("Symlink: %v", sErr)
	}
	if sErr := os.Symlink(filepath.Join(home, ".ssh/id_test"), filepath.Join(root, "elsewhere/lib/key")); sErr != nil {
		t.Fatalf("Symlink: %v", sErr)
	}
	if sErr := os.Symlink(filepath.Join(home, "tools/x"), filepath.Join(root, "elsewhere/lib/tools")); sErr != nil {
		t.Fatalf("Symlink: %v", sErr)
	}
	sockPath := filepath.Join(root, "elsewhere/lib/agent.sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "unix", sockPath)
	if err != nil {
		t.Fatalf("Listen unix: %v", err)
	}
	defer closeIgnoreErr(ln)

	hidden := []string{state, filepath.Join(home, "Projects")}
	rules := newSandboxRules(home, hidden)
	for _, arg := range []string{
		"~",
		"/",
		filepath.Dir(home),
		"~/.ssh",
		"~/.ssh/id_test",
		"~/.config/gh/hosts.yml",
		"~/.t3/token",
		"~/.local/share/opencode/auth.json",
		"~/.bash_history",
		"~/.local",
		"~/.local/state",
		state,
		filepath.Join(state, "keystore/identity.txt"),
		"~/tools/into-state",
		filepath.Join(root, "elsewhere/lib/key"),
		sockPath,
		"~/Projects/app",
		"/run",
		"/run/user",
		"/var/run",
		"/dev/shm",
		"/dev/null",
		"/proc/self",
		"/sys/kernel",
		"--flag",
		"relative/path",
	} {
		got := sandboxReads("/usr/bin/true", []string{arg}, home, "", rules)
		if len(got) != 0 {
			t.Errorf("arg %q should never be shown, got %+v", arg, got)
		}
	}

	got := sandboxReads(
		filepath.Join(home, "Projects/app/bin/server"),
		[]string{"~/tools/x", filepath.Join(root, "elsewhere/lib/tools")},
		home,
		"",
		rules,
	)
	x := filepath.Join(home, "tools/x")
	link := filepath.Join(root, "elsewhere/lib/tools")
	want := []sandboxRead{
		{From: x, At: link},
		{From: x, At: x},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("reads mismatch:\ngot:  %+v\nwant: %+v", got, want)
	}
}

func TestHomeBehindSymlinkIsWalledOffTheSame(t *testing.T) {
	tmp := t.TempDir()
	realHome := filepath.Join(tmp, "data/u")
	home := filepath.Join(tmp, "home-link")
	realState := filepath.Join(tmp, "data/mixtape-state")
	mkTestPath(t, filepath.Join(realHome, ".local/bin/tool"), true)
	mkTestPath(t, filepath.Join(realHome, ".local/state"), false)
	mkTestPath(t, filepath.Join(realState, "keystore/identity.txt"), true)
	mkTestPath(t, filepath.Join(realHome, ".ssh/id_test"), true)
	if err := os.Symlink(realHome, home); err != nil {
		t.Fatalf("Symlink home: %v", err)
	}
	if err := os.Symlink(realState, filepath.Join(realHome, ".local/state/mixtape-hub")); err != nil {
		t.Fatalf("Symlink state: %v", err)
	}

	hidden := []string{filepath.Join(home, ".local/state/mixtape-hub")}
	rules := newSandboxRules(home, hidden)
	got := sandboxReads(filepath.Join(home, ".local/bin/tool"), nil, home, "", rules)
	resolvedRealHome, err := filepath.EvalSymlinks(realHome)
	if err != nil {
		t.Fatalf("EvalSymlinks realHome: %v", err)
	}
	resolvedRealState, err := filepath.EvalSymlinks(realState)
	if err != nil {
		t.Fatalf("EvalSymlinks realState: %v", err)
	}
	for _, r := range got {
		for _, p := range []string{r.From, r.At} {
			if strings.HasSuffix(p, "/.local") || pathHasPrefix(p, resolvedRealState) {
				t.Fatalf("leaked .local or state: %+v", got)
			}
		}
		if r.From != filepath.Join(resolvedRealHome, ".local/bin") {
			t.Fatalf("unexpected read From: %+v", got)
		}
	}

	for _, arg := range []string{
		realHome,
		filepath.Join(realHome, ".local"),
		filepath.Join(realHome, ".local/state"),
		filepath.Join(realHome, ".ssh/id_test"),
		realState,
		filepath.Join(realState, "keystore/identity.txt"),
	} {
		if r := sandboxReads("/usr/bin/true", []string{arg}, home, "", rules); len(r) != 0 {
			t.Errorf("%q should never be shown, got %+v", arg, r)
		}
	}

	args := bwrapArgs(&bwrapPlan{
		Exe:     filepath.Join(home, ".local/bin/tool"),
		Home:    home,
		OwnHome: filepath.Join(tmp, "own"),
		Work:    filepath.Join(tmp, "work"),
		PathEnv: "/usr/bin",
		Hidden:  hidden,
		Network: true,
	})
	var tmpfs []string
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--tmpfs" {
			tmpfs = append(tmpfs, args[i+1])
		}
	}
	if !slices.Contains(tmpfs, home) || !slices.Contains(tmpfs, resolvedRealHome) {
		t.Fatalf("both symlink home and real home must be tmpfs, got %v", tmpfs)
	}
}

func TestFilesInHomeNeedNarrowFolder(t *testing.T) {
	tmp := t.TempDir()
	root, err := filepath.EvalSymlinks(tmp)
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	home := filepath.Join(root, "home")
	for _, f := range []string{
		".config/foo.conf",
		"secret.txt",
		"tools/x/readme",
		".config/sops/age/keys.txt",
		".config/age/key.txt",
		".config/git/credentials",
		".config/1Password/settings.json",
		".local/share/atuin/key",
		".local/share/fish/fish_history",
		".password-store/x/y.gpg",
		"bin/tool",
	} {
		mkTestPath(t, filepath.Join(home, f), true)
	}
	rules := newSandboxRules(home, nil)
	for _, f := range []string{
		".config/foo.conf",
		"secret.txt",
		"bin/tool",
		".config/sops/age/keys.txt",
		".config/age/key.txt",
		".config/git/credentials",
		".config/1Password/settings.json",
		".local/share/atuin/key",
		".local/share/fish/fish_history",
		".password-store/x/y.gpg",
	} {
		if got := sandboxReads("/usr/bin/true", []string{"~/" + f}, home, "", rules); len(got) != 0 {
			t.Errorf("~/%s should never be shown, got %+v", f, got)
		}
	}
	readme := filepath.Join(home, "tools/x/readme")
	got := sandboxReads("/usr/bin/true", []string{"~/tools/x/readme"}, home, "", rules)
	if !slices.Equal(got, []sandboxRead{{From: readme, At: readme}}) {
		t.Fatalf("expected narrow file read, got %+v", got)
	}
	tool := filepath.Join(home, "bin/tool")
	gotExe := sandboxReads(tool, nil, home, "", rules)
	if !slices.Equal(gotExe, []sandboxRead{{From: tool, At: tool}}) {
		t.Fatalf("expected one-level exe shown, got %+v", gotExe)
	}
}

func TestNetworkAndEnvFlags(t *testing.T) {
	tmp := t.TempDir()
	makePlan := func(network bool) []string {
		return bwrapArgs(&bwrapPlan{
			Exe:     "/usr/bin/true",
			Home:    filepath.Join(tmp, "home"),
			OwnHome: filepath.Join(tmp, "own"),
			Work:    filepath.Join(tmp, "work"),
			PathEnv: "/usr/bin:/home/u/bin",
			Env:     map[string]string{"MODE": "read"},
			Network: network,
		})
	}
	if !slices.Contains(makePlan(true), "--share-net") {
		t.Fatalf("expected --share-net when network=true")
	}
	off := makePlan(false)
	if slices.Contains(off, "--share-net") {
		t.Fatalf("did not expect --share-net when network=false: %v", off)
	}
	for _, flag := range BaseBwrapFlags {
		if !slices.Contains(off, flag) {
			t.Fatalf("missing base flag %q in %v", flag, off)
		}
	}
	var setenv [][2]string
	for i := 0; i+2 < len(off); i++ {
		if off[i] == "--setenv" {
			setenv = append(setenv, [2]string{off[i+1], off[i+2]})
		}
	}
	want := [][2]string{
		{"HOME", filepath.Join(tmp, "own")},
		{"PATH", "/usr/bin"},
		{"MODE", "read"},
	}
	if !slices.Equal(setenv, want) {
		t.Fatalf("setenv mismatch: got %v, want %v", setenv, want)
	}
}

func TestVisiblePathOnlyShowsMountedDirs(t *testing.T) {
	reads := []sandboxRead{
		{
			From: "/home/u/.local/share/mise/installs/node/22",
			At:   "/home/u/.local/share/mise/installs/node/22",
		},
	}
	pathEnv := "/home/u/.cargo/bin:/home/u/.local/share/mise/installs/node/22/bin:relative:/usr/bin:/bin"
	want := "/home/u/.local/share/mise/installs/node/22/bin:/usr/bin:/bin"
	if got := visiblePath(pathEnv, reads); got != want {
		t.Fatalf("visiblePath mismatch: got %q, want %q", got, want)
	}
}

func TestOnlyRootOwnedBwrapIsUsed(t *testing.T) {
	tmp := t.TempDir()
	fake := filepath.Join(tmp, "bwrap")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nexec \"$@\"\n"), 0o755); err != nil { // #nosec G306 -- test executable
		t.Fatalf("WriteFile: %v", err)
	}
	got := DetectIsolation(fake)
	if got.Kind != IsolationBroken || !strings.Contains(got.Reason, "root's alone") {
		t.Fatalf("expected IsolationBroken(root's alone), got %+v", got)
	}
	if miss := DetectIsolation("/nonexistent/bwrap"); miss.Kind != IsolationMissing {
		t.Fatalf("expected IsolationMissing, got %+v", miss)
	}
	if broken := CheckIsolation("/usr/bin/false"); broken.Kind != IsolationBroken {
		t.Fatalf("expected IsolationBroken for /usr/bin/false, got %+v", broken)
	}
}

// --- Real /usr/bin/bwrap integration tests (Linux) ---

func requireRealBwrap(t *testing.T) Isolation {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("real bubblewrap sandbox tests require Linux")
	}
	iso := DetectIsolation("")
	if iso.Kind != IsolationBwrap {
		t.Fatalf("expected working /usr/bin/bwrap on Linux host, got %+v", iso)
	}
	return iso
}

func walledHubServer(t *testing.T, name string, env map[string]EnvValue, args []string, network bool) *Server {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	fullEnv := make(map[string]EnvValue, len(env)+2)
	for k, v := range env {
		fullEnv[k] = v
	}
	fullEnv["WALLED_SERVER"] = PlainEnv("1")
	fullEnv["TAG"] = PlainEnv(fmt.Sprintf("mixtape-walled-%s-%d", name, os.Getpid()))
	return &Server{
		Name: name,
		Kind: ServerKindHub,
		Hub: &HubConfig{
			Command: exe,
			Args:    args,
			Env:     fullEnv,
			Network: network,
		},
	}
}

func postServerRequest(gw *Gateway, token, server, method, body string, extra map[string]string) (int, http.Header, string) {
	req := httptest.NewRequestWithContext(context.Background(), method, "/gateway/"+server, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range extra {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	gw.HandleServer(rec, req, server)
	return rec.Code, rec.Header(), rec.Body.String()
}

func callWalledTool(t *testing.T, gw *Gateway, token, server, tool string) string {
	t.Helper()
	bodyBytes, mErr := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params":  map[string]any{"name": tool, "arguments": map[string]any{}},
	})
	if mErr != nil {
		t.Fatalf("marshal: %v", mErr)
	}
	body := string(bodyBytes)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		_, _, raw := postServerRequest(gw, token, server, http.MethodPost, body, nil)
		var v map[string]any
		if json.Unmarshal([]byte(raw), &v) == nil {
			if res, ok := v["result"].(map[string]any); ok {
				if content, okC := res["content"].([]any); okC && len(content) > 0 {
					if first, okF := content[0].(map[string]any); okF {
						if txt, okT := first["text"].(string); okT {
							return txt
						}
					}
				}
			}
			if errObj, ok := v["error"].(map[string]any); ok {
				if msg, okM := errObj["message"].(string); okM && strings.Contains(msg, "isolate") {
					return msg
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("server %q never answered tool %q", server, tool)
	return ""
}

func eventually(t *testing.T, timeout time.Duration, check func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if check() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", desc)
}

func TestRealBwrapIsolationAndDaemonReap(t *testing.T) {
	iso := requireRealBwrap(t)
	root := t.TempDir()
	home := filepath.Join(root, "home")
	state := filepath.Join(root, "state")
	configFile := filepath.Join(root, "config/mixtape/hub.toml")
	mkTestPath(t, configFile, true)
	mkTestPath(t, filepath.Join(home, ".ssh/id_test"), true)
	mkTestPath(t, filepath.Join(home, "Knowledge/memory/note.md"), true)
	mkTestPath(t, filepath.Join(home, "Skills/s/SKILL.md"), true)
	mkTestPath(t, filepath.Join(home, "Projects/app/AGENTS.md"), true)
	toolsDir := filepath.Join(root, "shared/tools")
	mkTestPath(t, filepath.Join(toolsDir, "readme"), true)
	mkTestPath(t, filepath.Join(root, "shared/holder/readme"), true)
	mkTestPath(t, filepath.Join(root, "shared/holder/private/secret"), true)

	secrets := []string{
		filepath.Join(state, "keystore/identity.txt"),
		filepath.Join(state, "keystore"),
		configFile,
		filepath.Dir(configFile),
		filepath.Join(home, ".ssh/id_test"),
		filepath.Join(home, "Knowledge/memory/note.md"),
		filepath.Join(home, "Skills/s/SKILL.md"),
		filepath.Join(home, "Projects/app/AGENTS.md"),
		filepath.Join(root, "shared/holder/private/secret"),
		filepath.Join(root, "shared/holder/readme"),
	}

	gw, err := Open(state, home)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer closeIgnoreErr(gw)

	gw.SetWalls(Walls{
		Isolation: iso,
		Hidden: []string{
			filepath.Join(root, "config/mixtape"),
			configFile,
			filepath.Join(home, "Knowledge"),
			filepath.Join(home, "Skills"),
			filepath.Join(home, "Projects"),
			filepath.Join(root, "shared/holder/private"),
		},
	})
	token, err := gw.Tokens.Issue("c1", "laptop", "me")
	if err != nil {
		t.Fatalf("Issue token: %v", err)
	}
	sec := crypto.NewSecretBytes([]byte(testWalledKey))
	if setErr := gw.Keystore().Set("fake", sec); setErr != nil {
		t.Fatalf("Keystore.Set: %v", setErr)
	}
	sec.Zero()

	var lc net.ListenConfig
	netLn, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	defer closeIgnoreErr(netLn)
	netTCP, okNet := netLn.Addr().(*net.TCPAddr)
	if !okNet {
		t.Fatalf("expected *net.TCPAddr")
	}
	netPort := netTCP.Port

	holdLn, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen hold: %v", err)
	}
	defer closeIgnoreErr(holdLn)
	holdTCP, okHold := holdLn.Addr().(*net.TCPAddr)
	if !okHold {
		t.Fatalf("expected *net.TCPAddr")
	}
	holdPort := holdTCP.Port

	// Accept one connection on netLn in background so probe doesn't block.
	netGot := make(chan string, 1)
	go func() {
		conn, aErr := netLn.Accept()
		if aErr != nil {
			return
		}
		defer closeIgnoreErr(conn)
		b, rErr := io.ReadAll(conn)
		ignoreErr(rErr)
		netGot <- string(b)
	}()

	probes := append([]string(nil), secrets...)
	if realHome := os.Getenv("HOME"); realHome != "" {
		// #nosec G703 -- checking whether host ~/.ssh exists so test can verify it stays hidden inside bwrap.
		if _, statErr := os.Stat(filepath.Join(realHome, ".ssh")); statErr == nil {
			probes = append(probes, filepath.Join(realHome, ".ssh"))
		}
	}
	otherFolder := filepath.Join(state, "mcp-servers/one")
	probes = append(probes, otherFolder, filepath.Join(toolsDir, "readme"))
	probeList := strings.Join(probes, "\n")
	toolsArg := []string{toolsDir, filepath.Join(root, "shared/holder")}

	commonEnv := func(withKey bool) map[string]EnvValue {
		m := map[string]EnvValue{
			"PROBE":     PlainEnv(probeList),
			"NET_PORT":  PlainEnv(fmt.Sprintf("%d", netPort)),
			"HOLD_PORT": PlainEnv(fmt.Sprintf("%d", holdPort)),
			"LIST":      PlainEnv(state + "\n" + filepath.Join(state, "mcp-servers")),
		}
		if withKey {
			m["FAKE_KEY"] = SecretEnv("fake")
		}
		return m
	}

	gw.SetServers([]*Server{
		walledHubServer(t, "one", commonEnv(true), toolsArg, true),
		walledHubServer(t, "two", commonEnv(false), toolsArg, true),
	})

	var one map[string]any
	if uErr := json.Unmarshal([]byte(callWalledTool(t, gw, token, "one", "probe")), &one); uErr != nil {
		t.Fatalf("unmarshal one probe: %v", uErr)
	}
	if one["key"] != true {
		t.Fatalf("expected server one to receive its keystore secret: %+v", one)
	}
	seenOne := mustMap(t, one["seen"])
	for _, p := range secrets {
		if seenOne[p] != false {
			t.Fatalf("secret path %s must be hidden inside bwrap: %+v", p, one)
		}
	}
	if realHome := os.Getenv("HOME"); realHome != "" {
		realSSH := filepath.Join(realHome, ".ssh")
		if _, ok := seenOne[realSSH]; ok && seenOne[realSSH] != false {
			t.Fatalf("real ~/.ssh must be hidden inside bwrap: %+v", one)
		}
	}
	if seenOne[filepath.Join(toolsDir, "readme")] != true {
		t.Fatalf("allowed narrow arg path should be readable: %+v", one)
	}

	// Verify exact env isolation: only declared vars + HOME/PATH (+ optional PWD).
	rawEnv := mustSlice(t, one["env"])
	var envNames []string
	for _, e := range rawEnv {
		s := mustString(t, e)
		if s == "PWD" {
			continue
		}
		envNames = append(envNames, s)
	}
	slices.Sort(envNames)
	wantEnv := []string{"FAKE_KEY", "HOLD_PORT", "HOME", "LIST", "NET_PORT", "PATH", "PROBE", "TAG", "WALLED_SERVER"}
	if !slices.Equal(envNames, wantEnv) {
		t.Fatalf("env leak detected:\ngot:  %v\nwant: %v", envNames, wantEnv)
	}

	listedOne := mustMap(t, one["listed"])
	stateListed := mustSlice(t, listedOne[state])
	if len(stateListed) != 1 || stateListed[0] != "mcp-servers" {
		t.Fatalf("state dir should expose only mcp-servers: %v", stateListed)
	}
	mcpListed := mustSlice(t, listedOne[filepath.Join(state, "mcp-servers")])
	if len(mcpListed) != 1 || mcpListed[0] != "one" {
		t.Fatalf("mcp-servers should expose only server one: %v", mcpListed)
	}
	if one["path_all_visible"] != true {
		t.Fatalf("expected all PATH dirs visible: %+v", one)
	}
	if one["cwd_was_empty"] != true {
		t.Fatalf("expected empty work cwd: %+v", one)
	}
	if one["no_new_privs"] != "1" {
		t.Fatalf("expected NoNewPrivs=1, got %v", one["no_new_privs"])
	}
	if one["caps"] != "0000000000000000" {
		t.Fatalf("expected CapEff=0000000000000000, got %v", one["caps"])
	}
	if one["net"] != true {
		t.Fatalf("expected network=true to reach host listener: %+v", one)
	}
	select {
	case msg := <-netGot:
		if msg != "hello\n" {
			t.Fatalf("unexpected net message: %q", msg)
		}
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for net message")
	}

	// Server two cannot see server one's secret, /tmp tag, or folder.
	var two map[string]any
	if uErr := json.Unmarshal([]byte(callWalledTool(t, gw, token, "two", "probe")), &two); uErr != nil {
		t.Fatalf("unmarshal two probe: %v", uErr)
	}
	if two["key"] != false {
		t.Fatalf("server two must not see server one's secret")
	}
	seenTwo := mustMap(t, two["seen"])
	if seenTwo[otherFolder] != false {
		t.Fatalf("server two must not see server one's folder")
	}
	oneTag := fmt.Sprintf("mixtape-walled-one-%d", os.Getpid())
	for _, name := range mustSlice(t, two["tmp"]) {
		if name == oneTag {
			t.Fatalf("server one's /tmp leaked into server two")
		}
	}
	if _, statErr := os.Stat(filepath.Join("/tmp", oneTag)); statErr == nil {
		t.Fatalf("server one's /tmp leaked onto host /tmp")
	}

	// Daemonized grandchild must die immediately when server one is stopped.
	said := callWalledTool(t, gw, token, "one", "daemon")
	if !strings.HasPrefix(said, "forked") {
		t.Fatalf("expected daemon fork confirmation, got %q", said)
	}
	holdTCPListener, okTL := holdLn.(*net.TCPListener)
	if !okTL {
		t.Fatalf("expected *net.TCPListener")
	}
	ignoreErr(holdTCPListener.SetDeadline(time.Now().Add(10 * time.Second)))
	daemonConn, err := holdLn.Accept()
	if err != nil {
		t.Fatalf("accept daemon: %v", err)
	}
	defer closeIgnoreErr(daemonConn)
	ignoreErr(daemonConn.SetReadDeadline(time.Now().Add(10 * time.Second)))
	heldBuf := make([]byte, 5)
	if _, rErr := io.ReadFull(daemonConn, heldBuf); rErr != nil || string(heldBuf) != "held\n" {
		t.Fatalf("expected held\\n from daemon, got %q err=%v", string(heldBuf), rErr)
	}

	// Stop server one -> PID namespace & daemonized grandchild die immediately.
	gw.SetServers([]*Server{walledHubServer(t, "two", commonEnv(false), toolsArg, true)})
	ignoreErr(daemonConn.SetReadDeadline(time.Now().Add(10 * time.Second)))
	if _, rErr := io.ReadAll(daemonConn); rErr != nil {
		t.Fatalf("daemon outlived stopped server (expected EOF): %v", rErr)
	}
	eventually(t, 10*time.Second, func() bool {
		_, statErr := os.Stat(filepath.Join(state, "mcp-servers/one"))
		return os.IsNotExist(statErr)
	}, "server one folder removed")
}

func TestRealBwrapNetworkDisabledBlocksLoopback(t *testing.T) {
	iso := requireRealBwrap(t)
	root := t.TempDir()
	home := filepath.Join(root, "home")
	state := filepath.Join(root, "state")

	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	defer closeIgnoreErr(ln)
	tcpA, okA := ln.Addr().(*net.TCPAddr)
	if !okA {
		t.Fatalf("expected *net.TCPAddr")
	}
	port := tcpA.Port

	gw, err := Open(state, home)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer closeIgnoreErr(gw)
	gw.SetWalls(Walls{Isolation: iso})
	token, err := gw.Tokens.Issue("c1", "laptop", "me")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	gw.SetServers([]*Server{
		walledHubServer(t, "offline", map[string]EnvValue{
			"NET_PORT": PlainEnv(fmt.Sprintf("%d", port)),
		}, nil, false),
	})

	var res map[string]any
	if uErr := json.Unmarshal([]byte(callWalledTool(t, gw, token, "offline", "probe")), &res); uErr != nil {
		t.Fatalf("unmarshal: %v", uErr)
	}
	if res["net"] != false {
		t.Fatalf("network=false server MUST NOT reach host TCP listener: %+v", res)
	}
}

func TestWithoutBubblewrapNoHubServerStarts(t *testing.T) {
	root := t.TempDir()
	home := filepath.Join(root, "home")
	state := filepath.Join(root, "state")

	fake := filepath.Join(root, "bin/bwrap")
	mkTestPath(t, fake, true)
	if err := os.WriteFile(fake, []byte("#!/bin/sh\nexec \"$@\"\n"), 0o755); err != nil { // #nosec G306 -- test executable
		t.Fatalf("WriteFile: %v", err)
	}
	untrusted := DetectIsolation(fake)
	broken := CheckIsolation("/usr/bin/false")

	for _, iso := range []Isolation{{Kind: IsolationMissing}, untrusted, broken} {
		gw, err := Open(state, home)
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		gw.SetWalls(Walls{Isolation: iso})
		token, err := gw.Tokens.Issue("c1", "laptop", "me")
		if err != nil {
			t.Fatalf("Issue: %v", err)
		}
		gw.SetServers([]*Server{walledHubServer(t, "one", nil, nil, true)})
		said := callWalledTool(t, gw, token, "one", "probe")
		wantRefusal, _ := iso.Refusal()
		if said != wantRefusal {
			t.Fatalf("iso %+v: got %q, want %q", iso, said, wantRefusal)
		}
		if _, statErr := os.Stat(filepath.Join(state, "mcp-servers/one")); !os.IsNotExist(statErr) {
			t.Fatalf("unwalled server must never create its folder")
		}
		closeIgnoreErr(gw)
	}
}

func TestRealBwrapSymlinkedHomeHidesKeystore(t *testing.T) {
	iso := requireRealBwrap(t)
	tmp := t.TempDir()
	realHome := filepath.Join(tmp, "data/u")
	home := filepath.Join(tmp, "home-link")
	if err := os.MkdirAll(filepath.Join(realHome, ".local/bin"), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.Symlink(realHome, home); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	placed := filepath.Join(realHome, ".local/bin/walled")
	if linkErr := os.Link(exe, placed); linkErr != nil {
		// Copy if across filesystems.
		data, rErr := os.ReadFile(exe) // #nosec G304 -- test binary
		if rErr != nil {
			t.Fatalf("ReadFile exe: %v", rErr)
		}
		if wErr := os.WriteFile(placed, data, 0o755); wErr != nil { // #nosec G306,G703 -- test executable copy in tempdir
			t.Fatalf("WriteFile placed: %v", wErr)
		}
	}

	stateViaLink := filepath.Join(home, ".local/state/mixtape-hub")
	realState := filepath.Join(realHome, ".local/state/mixtape-hub")
	gw, err := Open(realState, home)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer closeIgnoreErr(gw)
	// Pass hidden through the symlinked home path so sandboxRules must resolve both forms.
	gw.SetWalls(Walls{Isolation: iso, Hidden: []string{stateViaLink}})
	token, err := gw.Tokens.Issue("c1", "laptop", "me")
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	sec := crypto.NewSecretBytes([]byte(testWalledKey))
	if setErr := gw.Keystore().Set("fake", sec); setErr != nil {
		t.Fatalf("Keystore.Set: %v", setErr)
	}
	sec.Zero()

	identity := filepath.Join(realHome, ".local/state/mixtape-hub/keystore/identity.txt")
	if _, statErr := os.Stat(identity); statErr != nil {
		t.Fatalf("expected keystore identity at %s: %v", identity, statErr)
	}
	probes := []string{
		identity,
		filepath.Join(stateViaLink, "keystore/identity.txt"),
		filepath.Join(realHome, ".local/state/mixtape-hub/keystore"),
		filepath.Join(realHome, ".local/bin/walled"),
	}
	srv := walledHubServer(t, "one", map[string]EnvValue{
		"PROBE": PlainEnv(strings.Join(probes, "\n")),
	}, nil, true)
	srv.Hub.Command = "~/.local/bin/walled"
	gw.SetServers([]*Server{srv})

	var one map[string]any
	if uErr := json.Unmarshal([]byte(callWalledTool(t, gw, token, "one", "probe")), &one); uErr != nil {
		t.Fatalf("unmarshal: %v", uErr)
	}
	seen := mustMap(t, one["seen"])
	for _, p := range probes[:3] {
		if seen[p] != false {
			t.Fatalf("keystore path %s must be hidden through symlinked home: %+v", p, one)
		}
	}
	if seen[probes[3]] != true {
		t.Fatalf("command binary %s should be visible: %+v", probes[3], one)
	}
}

func TestCheckIsolationSymlinkTOCTOU(t *testing.T) {
	// 1. A symlink in a user-writable directory pointing to a root-owned binary
	// must fail closed so MIXTAPE_HUB_BWRAP cannot be swapped via symlink TOCTOU.
	target := "/usr/bin/bwrap"
	if _, err := os.Stat(target); err != nil {
		target = "/usr/bin/true"
	}
	userLink := filepath.Join(t.TempDir(), "bwrap-link")
	if err := os.Symlink(target, userLink); err != nil {
		t.Fatalf("Symlink: %v", err)
	}
	if realPath, ok := rootsAlone(userLink); ok {
		t.Fatalf("rootsAlone(%s) unexpectedly succeeded with %q", userLink, realPath)
	}
	iso := CheckIsolation(userLink)
	if iso.Kind != IsolationBroken {
		t.Fatalf("expected IsolationBroken for user-writable symlink, got %+v", iso)
	}

	// 2. When /bin/bwrap exists and resolves to a different canonical realPath
	// (e.g. /bin -> usr/bin on merged-usr Linux), CheckIsolation must store and
	// execute the canonical realPath, never the uncanonicalized symlink path.
	if _, err := os.Stat("/bin/bwrap"); err == nil {
		wantReal, err := filepath.EvalSymlinks("/bin/bwrap")
		if err != nil {
			t.Fatalf("EvalSymlinks(/bin/bwrap): %v", err)
		}
		gotReal, ok := rootsAlone("/bin/bwrap")
		if !ok {
			t.Fatalf("expected rootsAlone(/bin/bwrap) to succeed")
		}
		if gotReal != wantReal {
			t.Fatalf("rootsAlone(/bin/bwrap) = %q, want canonical %q", gotReal, wantReal)
		}
		if runtime.GOOS == "linux" {
			checked := CheckIsolation("/bin/bwrap")
			if checked.Kind == IsolationBwrap && checked.Path != wantReal {
				t.Fatalf("CheckIsolation(/bin/bwrap).Path = %q, want canonical %q", checked.Path, wantReal)
			}
		}
	}
}
