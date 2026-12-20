//go:build unix

// Command mixtape-desktop is the ultra-light resident tray and control-socket daemon for
// Mixtape Desktop (Option B Two-Process Split).
//
// On Linux it compiles with CGO_ENABLED=0 (zero GTK, zero WebKit linked). When the user
// opens Mixtape from the tray or control socket, it spawns the ephemeral native WebView
// child (mixtape-desktop-ui) authenticated with a per-child 256-bit bearer token passed
// over an inherited pipe fd. When the window closes, the child exits 0 and the OS kernel
// reclaims 100% of WebKit RAM while the resident daemon stays <= 22 MiB RSS.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"sync"
	"syscall"
	"time"

	"github.com/n0mahd/mixtape/desktop-go/internal/control"
	"github.com/n0mahd/mixtape/desktop-go/internal/ipc"
	"github.com/n0mahd/mixtape/desktop-go/internal/policy"
	"github.com/n0mahd/mixtape/desktop-go/internal/tray"
)

const (
	gcPercentTarget = 30
	memoryLimit     = 24 << 20 // 24 MiB soft Go runtime memory limit
	appVersion      = "0.0.0-prototype"
)

func init() {
	// Lock the main goroutine to OS thread 0 so macOS AppKit / NSApplication run loop
	// executes on the main OS thread as required by Cocoa.
	runtime.LockOSThread()
}

type daemon struct {
	hubOrigin       string
	clientID        string
	uiBin           string
	ipcDir          string
	darkMode        bool
	autoCloseTestMS int

	mu        sync.Mutex
	activeCmd *exec.Cmd
	activeIPC *ipc.Server
	cancel    context.CancelFunc
	quitOnce  sync.Once
}

func closeQuiet(c io.Closer) {
	if err := c.Close(); err != nil {
		_ = err
	}
}

func (d *daemon) requestQuit() {
	d.quitOnce.Do(func() {
		if d.cancel != nil {
			d.cancel()
		}
	})
}

func (d *daemon) handleIPC(method, pageURL string, _ json.RawMessage) (any, error) {
	switch method {
	case "get_status":
		return map[string]any{
			"paired":           d.hubOrigin != "",
			"hub":              d.hubOrigin,
			"clientId":         d.clientID,
			"daemonPid":        os.Getpid(),
			"architecture":     "two-process-go",
			"gcPercent":        gcPercentTarget,
			"memoryLimitBytes": memoryLimit,
			"pageUrl":          pageURL,
		}, nil
	case "get_update_status":
		return map[string]any{
			"currentVersion": appVersion,
			"state":          "up-to-date",
			"daemonPid":      os.Getpid(),
		}, nil
	case "passkey_status":
		backend := "encrypted-vault"
		if runtime.GOOS == "darwin" {
			backend = "macos-touch-id"
		}
		return map[string]any{
			"available":             true,
			"hasCredential":         false,
			"backend":               backend,
			"canInstallLinuxHelper": runtime.GOOS == "linux",
		}, nil
	default:
		return nil, fmt.Errorf("%w: unsupported method %q", policy.ErrSecurity, method)
	}
}

func (d *daemon) openPath(relPath string) {
	validPath, err := policy.ValidateOpenPath(relPath)
	if err != nil {
		validPath = "/"
	}
	if d.hubOrigin == "" {
		fmt.Fprintf(os.Stderr, "mixtape-desktop: no hub origin configured; ignoring open %s\n", validPath)
		return
	}
	targetURL, err := policy.HubPathURL(d.hubOrigin, validPath)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mixtape-desktop: invalid target URL: %v\n", err)
		return
	}
	d.launchUI(targetURL.String())
}

func (d *daemon) launchUI(initialURL string) {
	d.mu.Lock()
	if d.activeCmd != nil {
		// A UI child is already running; prototype single-window policy keeps one child.
		d.mu.Unlock()
		return
	}

	ipcSrv, token, err := ipc.NewServer(d.ipcDir, d.hubOrigin, d.handleIPC)
	if err != nil {
		d.mu.Unlock()
		fmt.Fprintf(os.Stderr, "mixtape-desktop: start per-child IPC failed: %v\n", err)
		return
	}

	backend := "encrypted-vault"
	if runtime.GOOS == "darwin" {
		backend = "macos-touch-id"
	}
	rPipe, err := ipc.NewBootstrapPipe(ipc.Bootstrap{
		IPCSocket:       ipcSrv.SocketPath(),
		Token:           token,
		HubOrigin:       d.hubOrigin,
		InitialURL:      initialURL,
		ClientID:        d.clientID,
		BackendName:     backend,
		DarkMode:        d.darkMode,
		AutoCloseTestMS: d.autoCloseTestMS,
	})
	if err != nil {
		closeQuiet(ipcSrv)
		d.mu.Unlock()
		fmt.Fprintf(os.Stderr, "mixtape-desktop: create bootstrap pipe failed: %v\n", err)
		return
	}

	cmd := exec.CommandContext(context.Background(), d.uiBin, "--bootstrap-fd", "3") // #nosec G204
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.ExtraFiles = []*os.File{rPipe}
	if err := cmd.Start(); err != nil {
		closeQuiet(rPipe)
		closeQuiet(ipcSrv)
		d.mu.Unlock()
		fmt.Fprintf(os.Stderr, "mixtape-desktop: spawn %s failed: %v\n", d.uiBin, err)
		return
	}
	// Parent closes its copy of the read end immediately after fork/exec.
	closeQuiet(rPipe)

	d.activeCmd = cmd
	d.activeIPC = ipcSrv
	d.mu.Unlock()

	go func(child *exec.Cmd, srv *ipc.Server) {
		if waitErr := child.Wait(); waitErr != nil {
			_ = waitErr
		}
		closeQuiet(srv)
		d.mu.Lock()
		if d.activeCmd == child {
			d.activeCmd = nil
			d.activeIPC = nil
		}
		d.mu.Unlock()
		// Proactively return unused heap pages to the OS once the UI child exits.
		runtime.GC()
		debug.FreeOSMemory()
	}(cmd, ipcSrv)
}

func (d *daemon) stopUI() {
	d.mu.Lock()
	cmd := d.activeCmd
	srv := d.activeIPC
	d.mu.Unlock()
	if cmd != nil && cmd.Process != nil {
		if sigErr := cmd.Process.Signal(syscall.SIGTERM); sigErr != nil {
			_ = sigErr
		}
		exited := false
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			d.mu.Lock()
			done := d.activeCmd != cmd
			d.mu.Unlock()
			if done {
				exited = true
				break
			}
			time.Sleep(25 * time.Millisecond)
		}
		if !exited {
			if killErr := cmd.Process.Signal(syscall.SIGKILL); killErr != nil {
				_ = killErr
			}
			killDeadline := time.Now().Add(1 * time.Second)
			for time.Now().Before(killDeadline) {
				d.mu.Lock()
				done := d.activeCmd != cmd
				d.mu.Unlock()
				if done {
					break
				}
				time.Sleep(25 * time.Millisecond)
			}
		}
	}
	if srv != nil {
		closeQuiet(srv)
	}
}

func resolveUIBin(explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("locate executable: %w", err)
	}
	sibling := filepath.Join(filepath.Dir(exe), "mixtape-desktop-ui")
	if _, err := os.Stat(sibling); err == nil {
		return sibling, nil
	}
	if p, err := exec.LookPath("mixtape-desktop-ui"); err == nil {
		return p, nil
	}
	return sibling, nil
}

func main() {
	// Tune Go GC for ultra-low idle resident RSS (target <= 22 MiB).
	debug.SetGCPercent(gcPercentTarget)
	debug.SetMemoryLimit(memoryLimit)

	socketFlag := flag.String("socket", "", "override Unix control socket path")
	hubFlag := flag.String("hub", "", "paired hub origin (e.g. https://hub.example.ts.net:7443)")
	clientIDFlag := flag.String("client-id", "", "non-secret paired client ID for User-Agent")
	uiBinFlag := flag.String("ui-bin", "", "path to mixtape-desktop-ui binary")
	openPathFlag := flag.String("open-path", "/", "hub path to open on startup or forward to running instance")
	noTrayFlag := flag.Bool("no-tray", false, "disable system tray registration (headless mode)")
	startHiddenFlag := flag.Bool("start-hidden", false, "start resident daemon without opening UI immediately")
	darkModeFlag := flag.Bool("dark-mode", false, "use dark window ground (#0D0C10)")
	autoCloseTestMS := flag.Int("auto-close-test-ms", 0, "optional test timer (ms) to auto-close spawned UI child")
	flag.Parse()

	socketPath := *socketFlag
	if socketPath == "" {
		var err error
		socketPath, err = control.DefaultSocketPath()
		if err != nil {
			fmt.Fprintf(os.Stderr, "mixtape-desktop: %v\n", err)
			os.Exit(1)
		}
	}

	startupCmd := control.Command{Kind: control.KindOpen, Path: "/"}
	if validPath, err := policy.ValidateOpenPath(*openPathFlag); err == nil {
		startupCmd.Path = validPath
	} else {
		fmt.Fprintf(os.Stderr, "mixtape-desktop: invalid --open-path %q: %v\n", *openPathFlag, err)
		os.Exit(2)
	}
	for _, arg := range flag.Args() {
		if len(arg) >= 10 && arg[:10] == "mixtape://" {
			pair, err := policy.ParsePairURI(arg)
			if err != nil {
				fmt.Fprintf(os.Stderr, "mixtape-desktop: invalid pairing URI: %v\n", err)
				os.Exit(2)
			}
			startupCmd = control.Command{Kind: control.KindPair, Pair: pair}
			break
		}
	}

	// Single-instance check: if a live instance responds ok\n, exit 0 cleanly.
	if control.TryActivate(socketPath, startupCmd) {
		os.Exit(0)
	}

	var hubOrigin string
	if *hubFlag != "" {
		var err error
		hubOrigin, err = policy.HubOrigin(*hubFlag)
		if err != nil {
			fmt.Fprintf(os.Stderr, "mixtape-desktop: invalid --hub: %v\n", err)
			os.Exit(2)
		}
	}

	uiBin, err := resolveUIBin(*uiBinFlag)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mixtape-desktop: %v\n", err)
		os.Exit(1)
	}

	ipcDir := filepath.Join(filepath.Dir(socketPath), "ipc")
	if mkErr := os.MkdirAll(ipcDir, 0o700); mkErr != nil {
		fmt.Fprintf(os.Stderr, "mixtape-desktop: create ipc dir: %v\n", mkErr)
		os.Exit(1)
	}
	if chErr := os.Chmod(ipcDir, 0o700); chErr != nil { // #nosec G302 -- directory requires 0700 traverse bit
		fmt.Fprintf(os.Stderr, "mixtape-desktop: chmod ipc dir: %v\n", chErr)
		os.Exit(1)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	d := &daemon{
		hubOrigin:       hubOrigin,
		clientID:        *clientIDFlag,
		uiBin:           uiBin,
		ipcDir:          ipcDir,
		darkMode:        *darkModeFlag,
		autoCloseTestMS: *autoCloseTestMS,
		cancel:          cancel,
	}

	ctrlSrv, err := control.Listen(socketPath, func(cmd control.Command) {
		switch cmd.Kind {
		case control.KindOpen:
			d.openPath(cmd.Path)
		case control.KindPair:
			fmt.Fprintf(os.Stderr, "mixtape-desktop: received pair request for %s\n", cmd.Pair.Hub)
			d.openPath("/")
		}
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "mixtape-desktop: control socket failed: %v\n", err)
		os.Exit(1)
	}
	defer closeQuiet(ctrlSrv)

	var trayHandle tray.Handle
	if !*noTrayFlag {
		var trayErr error
		trayHandle, trayErr = tray.Start(tray.Callbacks{
			OnOpen:        func() { d.openPath("/") },
			OnThisMachine: func() { d.openPath(policy.ThisMachinePath) },
			OnQuit:        d.requestQuit,
		})
		if trayErr != nil {
			fmt.Fprintf(os.Stderr, "mixtape-desktop: tray unavailable (%v); continuing headless\n", trayErr)
		}
	}
	if trayHandle != nil {
		defer closeQuiet(trayHandle)
	}

	if !*startHiddenFlag && d.hubOrigin != "" {
		switch startupCmd.Kind {
		case control.KindOpen:
			d.openPath(startupCmd.Path)
		case control.KindPair:
			d.openPath("/")
		}
	}

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	go func() {
		select {
		case <-sigCh:
			d.requestQuit()
		case <-ctx.Done():
		}
	}()

	if !*noTrayFlag {
		tray.Run(ctx)
	} else {
		<-ctx.Done()
	}

	d.stopUI()
	if err := os.Remove(ipcDir); err != nil && !errors.Is(err, os.ErrNotExist) {
		_ = err
	}
}
