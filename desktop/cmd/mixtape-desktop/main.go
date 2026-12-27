//go:build unix

// Command mixtape-desktop is the ultra-light resident tray, IPC, passkey, updater, and
// control-socket daemon for Mixtape Desktop (Two-Process Split).
//
// On Linux it compiles with CGO_ENABLED=0 (zero GTK, zero WebKit linked). On macOS it
// links only AppKit/LocalAuthentication/Security/Foundation (zero WebKit.framework).
// When the user opens Mixtape, it spawns the ephemeral native WebView child
// (mixtape-desktop-ui) authenticated with a per-child 256-bit bearer token passed over an
// inherited pipe fd. When the window closes, the child exits 0 and the OS kernel reclaims
// 100% of WebKit RAM while the resident daemon stays <= 22 MiB RSS.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/n0mahd/mixtape/desktop/internal/app"
	"github.com/n0mahd/mixtape/desktop/internal/control"
	"github.com/n0mahd/mixtape/desktop/internal/policy"
	"github.com/n0mahd/mixtape/desktop/internal/tray"
)

const (
	gcPercentTarget = 20
	memoryLimit     = 12 << 20 // 12 MiB soft Go runtime memory limit
)

func init() {
	// Lock the main goroutine to OS thread 0 so macOS AppKit / NSApplication run loop
	// executes on the main OS thread as required by Cocoa.
	runtime.LockOSThread()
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

func parseStartupPairArg(args []string) (policy.PairInput, bool, error) {
	for _, arg := range args {
		if len(arg) >= 10 && strings.EqualFold(arg[:10], "mixtape://") {
			pair, err := policy.ParsePairURI(arg)
			if err != nil {
				return policy.PairInput{}, false, err
			}
			return pair, true, nil
		}
	}
	return policy.PairInput{}, false, nil
}

func main() {
	// Tune Go GC for ultra-low idle resident RSS (target <= 22 MiB).
	debug.SetGCPercent(gcPercentTarget)
	debug.SetMemoryLimit(memoryLimit)

	socketFlag := flag.String("socket", "", "override Unix control socket path")
	hubFlag := flag.String("hub", "", "override paired hub origin (e.g. https://hub.example.ts.net:7443)")
	clientIDFlag := flag.String("client-id", "", "non-secret paired client ID for User-Agent")
	uiBinFlag := flag.String("ui-bin", "", "path to mixtape-desktop-ui binary")
	openPathFlag := flag.String("open-path", "/", "hub path to open on startup or forward to running instance")
	noTrayFlag := flag.Bool("no-tray", false, "disable system tray registration (headless mode)")
	startHiddenFlag := flag.Bool("start-hidden", false, "start resident daemon without opening UI immediately")
	darkModeFlag := flag.Bool("dark-mode", false, "force dark theme (overrides system preference)")
	lightModeFlag := flag.Bool("light-mode", false, "force light theme (overrides system preference)")
	autoCloseTestMS := flag.Int("auto-close-test-ms", 0, "optional test timer (ms) to auto-close spawned UI child")
	flag.Parse()

	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		fmt.Fprintf(os.Stderr, "mixtape-desktop: HOME is not set\n")
		os.Exit(1)
	}

	socketPath := *socketFlag
	if socketPath == "" {
		socketPath, err = control.DefaultSocketPath()
		if err != nil {
			fmt.Fprintf(os.Stderr, "mixtape-desktop: %v\n", err)
			os.Exit(1)
		}
	}

	startupCmd := control.Command{Kind: control.KindOpen, Path: "/"}
	if validPath, vErr := policy.ValidateOpenPath(*openPathFlag); vErr == nil {
		startupCmd.Path = validPath
	} else {
		fmt.Fprintf(os.Stderr, "mixtape-desktop: invalid --open-path %q: %v\n", *openPathFlag, vErr)
		os.Exit(2)
	}
	var initialPendingPair *policy.PairInput
	parsedPair, hasPair, pairErr := parseStartupPairArg(flag.Args())
	if pairErr != nil {
		fmt.Fprintf(os.Stderr, "mixtape-desktop: invalid pairing URI: %v\n", pairErr)
		os.Exit(2)
	}
	if hasPair {
		startupCmd = control.Command{Kind: control.KindPair, Pair: parsedPair}
		cp := parsedPair
		initialPendingPair = &cp
	}
	if runtime.GOOS == "linux" {
		startupCmd.DisplayEnv = control.SanitizeDisplayEnv(os.Environ())
	}

	// Single-instance check: if a live instance responds ok\n, exit 0 cleanly.
	if control.TryActivate(socketPath, startupCmd) {
		os.Exit(0)
	}

	var hubOrigin string
	if *hubFlag != "" {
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

	var quitOnce sync.Once
	requestQuit := func() {
		quitOnce.Do(cancel)
	}

	var ctrlMu sync.Mutex
	var ctrlSrv *control.Server
	var d *app.Daemon

	releaseControl := func() {
		ctrlMu.Lock()
		srv := ctrlSrv
		ctrlSrv = nil
		ctrlMu.Unlock()
		if srv != nil {
			if closeErr := srv.Close(); closeErr != nil {
				_ = closeErr
			}
		}
	}
	rebindControl := func() error {
		srv, bindErr := control.Listen(socketPath, func(cmd control.Command) {
			d.HandleControlCommand(cmd)
		})
		if bindErr != nil {
			return bindErr
		}
		ctrlMu.Lock()
		ctrlSrv = srv
		ctrlMu.Unlock()
		return nil
	}

	d = app.NewDaemon(app.Config{
		Home:              home,
		HubOriginOverride: hubOrigin,
		ClientIDOverride:  *clientIDFlag,
		UIBin:             uiBin,
		IPCDir:            ipcDir,
		SocketPath:        socketPath,
		DarkMode:          *darkModeFlag,
		LightMode:         *lightModeFlag,
		AutoCloseTestMS:   *autoCloseTestMS,
		PendingPair:       initialPendingPair,
		OnQuit:            requestQuit,
		ReleaseControl:    releaseControl,
		RebindControl:     rebindControl,
	})

	if err := rebindControl(); err != nil {
		// Another instance may have won the bind race between probe and bind.
		if control.TryActivate(socketPath, startupCmd) {
			os.Exit(0)
		}
		fmt.Fprintf(os.Stderr, "mixtape-desktop: control socket failed: %v\n", err)
		os.Exit(1)
	}
	defer releaseControl()

	var trayHandle tray.Handle
	if !*noTrayFlag {
		var trayErr error
		trayHandle, trayErr = tray.Start(tray.Callbacks{
			OnOpen:          d.ShowMixtape,
			OnHome:          d.ShowHubHome,
			OnReload:        d.ReloadHub,
			OnThisMachine:   func() { d.ShowThisMachineSection("") },
			OnOpenInBrowser: d.OpenHubInBrowser,
			OnSync:          func() { go func() { _ = d.RunSync() }() },
			OnUpdates:       d.TriggerTrayUpdates,
			OnQuit:          requestQuit,
			OnReopen:        d.ShowMixtape,
		})
		if trayErr != nil {
			fmt.Fprintf(os.Stderr, "mixtape-desktop: tray unavailable (%v); continuing headless\n", trayErr)
		}
	}
	if trayHandle != nil {
		defer func() {
			if closeErr := trayHandle.Close(); closeErr != nil {
				_ = closeErr
			}
		}()
		d.SetTray(trayHandle)
	}

	d.StartPollers(ctx)

	go func() {
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		select {
		case <-timer.C:
			debug.FreeOSMemory()
		case <-ctx.Done():
		}
	}()

	if !*startHiddenFlag {
		d.HandleControlCommand(startupCmd)
	}

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)
	go func() {
		select {
		case <-sigCh:
			requestQuit()
		case <-ctx.Done():
		}
	}()

	if !*noTrayFlag {
		tray.Run(ctx)
	} else {
		<-ctx.Done()
	}

	d.Shutdown()
	if rmErr := os.Remove(ipcDir); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
		_ = rmErr
	}
}
