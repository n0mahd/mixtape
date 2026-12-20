//go:build unix

package hub

import (
	"bytes"
	"context"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckSocketDirPrivateRefusesSymlinkAndPasskeyOpenDir(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	rawSockBase, tmpErr := os.MkdirTemp("/tmp", "mxtp-sock-*")
	if tmpErr != nil {
		t.Fatalf("mkdirtemp sockBase: %v", tmpErr)
	}
	t.Cleanup(func() {
		if rmErr := os.RemoveAll(rawSockBase); rmErr != nil {
			t.Errorf("remove sockBase %s: %v", rawSockBase, rmErr)
		}
	})
	sockBase, evalErr := filepath.EvalSymlinks(rawSockBase)
	if evalErr != nil {
		t.Fatalf("evalsymlinks sockBase: %v", evalErr)
	}

	realDir := filepath.Join(sockBase, "real-private")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatalf("mkdir real-private: %v", err)
	}
	linkDir := filepath.Join(sockBase, "link-dir")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatalf("symlink link-dir: %v", err)
	}

	sockPath := filepath.Join(linkDir, "hub.sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "unix", sockPath)
	if err != nil {
		t.Fatalf("listen unix: %v", err)
	}
	defer func() {
		if cErr := ln.Close(); cErr != nil {
			t.Errorf("close unix listener: %v", cErr)
		}
	}()

	if _, pErr := checkSocketDirPrivate(sockPath); pErr == nil {
		t.Fatalf("expected checkSocketDirPrivate to refuse symlinked parent directory")
	}

	// Passkey-only mode with an open (0755) Unix socket directory must refuse to start.
	openDir := filepath.Join(sockBase, "open-sock-dir")
	if mkErr := os.MkdirAll(openDir, 0o755); mkErr != nil { // #nosec G301 -- intentionally testing refusal of 0755 dir
		t.Fatalf("mkdir open-sock-dir: %v", mkErr)
	}
	if chErr := os.Chmod(openDir, 0o755); chErr != nil { // #nosec G302 -- intentionally testing refusal of 0755 dir
		t.Fatalf("chmod open-sock-dir: %v", chErr)
	}
	knowDir := filepath.Join(tmp, "Knowledge")
	stateDir := filepath.Join(tmp, "state")
	cfgPath := filepath.Join(tmp, "hub.toml")
	if _, initErr := RunInit(tmp, []string{
		"--local",
		"--bind", "127.0.0.1:0",
		"--config", cfgPath,
		"--knowledge", knowDir,
		"--state-dir", stateDir,
	}); initErr != nil {
		t.Fatalf("RunInit: %v", initErr)
	}
	cfgBytes, readErr := os.ReadFile(cfgPath) // #nosec G304 -- test config under t.TempDir()
	if readErr != nil {
		t.Fatalf("read hub.toml: %v", readErr)
	}
	updatedCfg := string(cfgBytes) + "\nsocket = \"" + filepath.Join(openDir, "hub.sock") + "\"\n"
	cfg, parseErr := ParseConfigTOML([]byte(updatedCfg))
	if parseErr != nil {
		t.Fatalf("ParseConfigTOML: %v", parseErr)
	}

	var stderr bytes.Buffer
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, serveErr := Serve(ctx, cfg, ServeOptions{
		Home:   tmp,
		Stderr: &stderr,
	})
	if serveErr == nil || !strings.Contains(serveErr.Error(), "chmod 700") {
		t.Fatalf("expected passkey-only Serve with open socket dir to fail with chmod 700 error, got: %v", serveErr)
	}
}
