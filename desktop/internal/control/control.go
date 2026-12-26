//go:build unix

// Package control implements Mixtape Desktop's single-instance Unix control socket.
//
// Wire protocol (1024-byte cap, 2-second I/O timeout, same-UID peer check):
//   - "open\n" or "open /<safe-rel-path>\n" -> replies "ok\n"
//   - "pair mixtape://pair?hub=...&code=...\n" -> replies "ok\n"
//   - JSON object line {"kind":...,"display_env":{...}}\n -> replies "ok\n"
//   - any invalid/oversized command -> replies "err\n"
package control

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/n0mahd/mixtape/desktop/internal/policy"
)

const (
	// MaxCommandBytes is the maximum wire command length including trailing newline.
	MaxCommandBytes = 1024

	socketIOTimeout = 2 * time.Second
)

// Kind identifies a control socket command.
type Kind string

const (
	// KindOpen opens/focuses the desktop app at a validated relative hub path.
	KindOpen Kind = "open"
	// KindPair opens the pairing flow prefilled with a validated mixtape://pair URI.
	KindPair Kind = "pair"
)

// Command is a validated command received on startup argv or the single-instance Unix socket.
type Command struct {
	Kind       Kind              `json:"kind"`
	Path       string            `json:"path,omitempty"`
	Pair       policy.PairInput  `json:"pair,omitempty"`
	DisplayEnv map[string]string `json:"display_env,omitempty"`
}

type wireCommand struct {
	Kind       Kind              `json:"kind"`
	Path       string            `json:"path,omitempty"`
	Pair       *policy.PairInput `json:"pair,omitempty"`
	DisplayEnv map[string]string `json:"display_env,omitempty"`
}

// ResolveSocketPath resolves the single-instance socket path matching desktop/src/control_socket.rs:
//  1. $XDG_RUNTIME_DIR/mixtape-desktop.sock (when set & absolute)
//  2. $XDG_STATE_HOME/mixtape-desktop/control.sock (when set & absolute)
//  3. <home>/.local/state/mixtape-desktop/control.sock
func ResolveSocketPath(home, xdgRuntimeDir, xdgStateHome string) string {
	if xdgRuntimeDir != "" && filepath.IsAbs(xdgRuntimeDir) {
		return filepath.Join(xdgRuntimeDir, "mixtape-desktop.sock")
	}
	if xdgStateHome != "" && filepath.IsAbs(xdgStateHome) {
		return filepath.Join(xdgStateHome, "mixtape-desktop", "control.sock")
	}
	return filepath.Join(home, ".local", "state", "mixtape-desktop", "control.sock")
}

// DefaultSocketPath resolves the control socket path from the current process environment.
func DefaultSocketPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve home dir: %w", err)
	}
	return ResolveSocketPath(home, os.Getenv("XDG_RUNTIME_DIR"), os.Getenv("XDG_STATE_HOME")), nil
}

// ParseCommand parses a single wire command line (capped at MaxCommandBytes).
func ParseCommand(raw string) (Command, error) {
	if len(raw) > MaxCommandBytes {
		return Command{}, errors.New("command too long")
	}
	line := strings.TrimSuffix(raw, "\n")
	line = strings.TrimSuffix(line, "\r")
	for i := range len(line) {
		b := line[i]
		if b < 0x20 || b == 0x7f {
			return Command{}, errors.New("command contains control characters")
		}
	}
	if strings.HasPrefix(line, "{") {
		return parseJSONCommand(line)
	}
	if line == "open" {
		return Command{Kind: KindOpen, Path: "/"}, nil
	}
	if rest, ok := strings.CutPrefix(line, "open "); ok {
		valid, err := policy.ValidateOpenPath(rest)
		if err != nil {
			return Command{}, err
		}
		return Command{Kind: KindOpen, Path: valid}, nil
	}
	if uri, ok := strings.CutPrefix(line, "pair "); ok {
		parsed, err := policy.ParsePairURI(uri)
		if err != nil {
			return Command{}, fmt.Errorf("invalid pair URI: %w", err)
		}
		return Command{Kind: KindPair, Pair: parsed}, nil
	}
	return Command{}, errors.New("unsupported command")
}

func parseJSONCommand(line string) (Command, error) {
	dec := json.NewDecoder(strings.NewReader(line))
	dec.DisallowUnknownFields()
	var wc wireCommand
	if err := dec.Decode(&wc); err != nil {
		return Command{}, fmt.Errorf("invalid JSON command: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return Command{}, errors.New("unexpected trailing data in JSON command")
	}
	displayEnv := ValidateDisplayEnv(wc.DisplayEnv)
	switch wc.Kind {
	case KindOpen:
		p := wc.Path
		if p == "" {
			p = "/"
		}
		valid, err := policy.ValidateOpenPath(p)
		if err != nil {
			return Command{}, err
		}
		return Command{Kind: KindOpen, Path: valid, DisplayEnv: displayEnv}, nil
	case KindPair:
		if wc.Pair == nil {
			return Command{}, errors.New("missing pair payload")
		}
		hub, err := policy.HubOrigin(wc.Pair.Hub)
		if err != nil {
			return Command{}, fmt.Errorf("invalid pair hub: %w", err)
		}
		code, err := policy.PairingCode(wc.Pair.Code)
		if err != nil {
			return Command{}, fmt.Errorf("invalid pair code: %w", err)
		}
		return Command{
			Kind:       KindPair,
			Pair:       policy.PairInput{Hub: hub, Code: code},
			DisplayEnv: displayEnv,
		}, nil
	default:
		return Command{}, errors.New("unsupported command")
	}
}

// FormatWireCommand encodes a Command as a single newline-terminated wire line.
func FormatWireCommand(cmd Command) (string, error) {
	displayEnv := ValidateDisplayEnv(cmd.DisplayEnv)
	switch cmd.Kind {
	case KindOpen:
		valid, err := policy.ValidateOpenPath(cmd.Path)
		if err != nil {
			return "", err
		}
		if len(displayEnv) == 0 {
			return "open " + valid + "\n", nil
		}
		raw, err := json.Marshal(wireCommand{
			Kind:       KindOpen,
			Path:       valid,
			DisplayEnv: displayEnv,
		})
		if err != nil {
			return "", err
		}
		line := string(raw) + "\n"
		if len(line) > MaxCommandBytes {
			return "", fmt.Errorf("encoded open command exceeds %d bytes", MaxCommandBytes)
		}
		return line, nil
	case KindPair:
		hub, err := policy.HubOrigin(cmd.Pair.Hub)
		if err != nil {
			return "", err
		}
		code, err := policy.PairingCode(cmd.Pair.Code)
		if err != nil {
			return "", err
		}
		if len(displayEnv) == 0 {
			q := url.Values{}
			q.Set("hub", hub)
			q.Set("code", code)
			line := "pair mixtape://pair?" + q.Encode() + "\n"
			if len(line) > MaxCommandBytes {
				return "", fmt.Errorf("encoded pair command exceeds %d bytes", MaxCommandBytes)
			}
			return line, nil
		}
		pair := policy.PairInput{Hub: hub, Code: code}
		raw, err := json.Marshal(wireCommand{
			Kind:       KindPair,
			Pair:       &pair,
			DisplayEnv: displayEnv,
		})
		if err != nil {
			return "", err
		}
		line := string(raw) + "\n"
		if len(line) > MaxCommandBytes {
			return "", fmt.Errorf("encoded pair command exceeds %d bytes", MaxCommandBytes)
		}
		return line, nil
	default:
		return "", fmt.Errorf("unknown command kind %q", cmd.Kind)
	}
}

func dialUnixTimeout(socketPath string, timeout time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	d := net.Dialer{Timeout: timeout}
	return d.DialContext(ctx, "unix", socketPath)
}

func closeQuiet(c io.Closer) {
	if err := c.Close(); err != nil {
		_ = err
	}
}

func removeQuiet(path string) {
	if err := os.Remove(path); err != nil {
		_ = err
	}
}

func writeQuiet(conn net.Conn, msg string) {
	if _, err := conn.Write([]byte(msg)); err != nil {
		_ = err
	}
}

func sendWireCommand(socketPath, wire string) (ok, rejected bool) {
	conn, err := dialUnixTimeout(socketPath, socketIOTimeout)
	if err != nil {
		return false, false
	}
	defer closeQuiet(conn)
	if setErr := conn.SetDeadline(time.Now().Add(socketIOTimeout)); setErr != nil {
		return false, false
	}
	if _, writeErr := conn.Write([]byte(wire)); writeErr != nil {
		return false, false
	}
	var buf [32]byte
	n, err := conn.Read(buf[:])
	if err != nil && !errors.Is(err, io.EOF) {
		return false, false
	}
	resp := string(buf[:n])
	if strings.HasPrefix(resp, "ok\n") || resp == "ok" {
		return true, false
	}
	return false, strings.HasPrefix(resp, "err\n") || resp == "err"
}

// TryActivate attempts to deliver cmd to an already-running instance on socketPath.
// Returns true iff a live instance accepted the command and replied "ok\n".
func TryActivate(socketPath string, cmd Command) bool {
	wire, err := FormatWireCommand(cmd)
	if err != nil {
		return false
	}
	if ok, rejected := sendWireCommand(socketPath, wire); ok {
		return true
	} else if !rejected || len(ValidateDisplayEnv(cmd.DisplayEnv)) == 0 {
		return false
	}
	// Backwards-compatibility fallback for an older resident daemon that only
	// speaks plain-text "open"/"pair" wire lines.
	legacyCmd := cmd
	legacyCmd.DisplayEnv = nil
	legacyWire, err := FormatWireCommand(legacyCmd)
	if err != nil {
		return false
	}
	ok, _ := sendWireCommand(socketPath, legacyWire)
	return ok
}

// PrepareSocketParent ensures the parent directory of socketPath exists, is a real non-symlink
// directory owned by the current effective UID, and is not group- or world-writable.
func PrepareSocketParent(socketPath string) (uint32, error) {
	parent := filepath.Dir(socketPath)
	if parent == "" || parent == "." {
		return 0, errors.New("socket path has no parent directory")
	}
	myUID := uint32(os.Geteuid()) // #nosec G115

	created := false
	if _, err := os.Lstat(parent); errors.Is(err, os.ErrNotExist) {
		if mkErr := os.MkdirAll(parent, 0o700); mkErr != nil {
			return 0, fmt.Errorf("create socket parent %s: %w", parent, mkErr)
		}
		created = true
	}

	info, err := os.Lstat(parent)
	if err != nil {
		return 0, fmt.Errorf("inspect socket parent %s: %w", parent, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return 0, fmt.Errorf("refusing socket in non-directory or symlink %s", parent)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, fmt.Errorf("unable to verify owner of %s", parent)
	}
	if st.Uid != myUID {
		return 0, fmt.Errorf("refusing socket in directory %s owned by UID %d (expected %d)", parent, st.Uid, myUID)
	}
	if created || filepath.Base(parent) == "mixtape-desktop" {
		if chmodErr := os.Chmod(parent, 0o700); chmodErr != nil { // #nosec G302 -- directory requires 0700 traverse bit
			return 0, fmt.Errorf("chmod socket parent %s: %w", parent, chmodErr)
		}
	}
	refreshed, err := os.Lstat(parent)
	if err != nil {
		return 0, fmt.Errorf("re-check socket parent %s: %w", parent, err)
	}
	if refreshed.Mode().Perm()&0o022 != 0 {
		return 0, fmt.Errorf("refusing socket in group/world-writable directory %s (mode %04o)", parent, refreshed.Mode().Perm())
	}
	return myUID, nil
}

// BindUnixSocket safely binds a 0600 Unix domain socket at socketPath, refusing symlinks,
// non-sockets, foreign-UID sockets, or live sockets already owned by another instance.
func BindUnixSocket(socketPath string) (*net.UnixListener, uint32, error) {
	myUID, err := PrepareSocketParent(socketPath)
	if err != nil {
		return nil, 0, err
	}

	if info, lstatErr := os.Lstat(socketPath); lstatErr == nil {
		if info.Mode()&os.ModeSymlink != 0 || info.Mode()&os.ModeSocket == 0 {
			return nil, 0, fmt.Errorf("refusing to replace symlink or non-socket at %s", socketPath)
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		if !ok || st.Uid != myUID {
			return nil, 0, fmt.Errorf("refusing to replace socket owned by another UID at %s", socketPath)
		}
		// Probe whether another instance is actively listening on this socket.
		if conn, dialErr := dialUnixTimeout(socketPath, 250*time.Millisecond); dialErr == nil {
			closeQuiet(conn)
			return nil, 0, fmt.Errorf("another instance is already listening on %s", socketPath)
		}
		if rmErr := os.Remove(socketPath); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return nil, 0, fmt.Errorf("remove stale socket %s: %w", socketPath, rmErr)
		}
	} else if !errors.Is(lstatErr, os.ErrNotExist) {
		return nil, 0, fmt.Errorf("inspect socket path %s: %w", socketPath, lstatErr)
	}

	addr, err := net.ResolveUnixAddr("unix", socketPath)
	if err != nil {
		return nil, 0, fmt.Errorf("resolve unix addr %s: %w", socketPath, err)
	}
	ln, err := net.ListenUnix("unix", addr)
	if err != nil {
		return nil, 0, fmt.Errorf("listen unix %s: %w", socketPath, err)
	}
	ln.SetUnlinkOnClose(false)
	if chmodErr := os.Chmod(socketPath, 0o600); chmodErr != nil {
		closeQuiet(ln)
		removeQuiet(socketPath)
		return nil, 0, fmt.Errorf("chmod socket %s: %w", socketPath, chmodErr)
	}
	return ln, myUID, nil
}

// Server listens on the single-instance Unix control socket and dispatches validated commands.
type Server struct {
	path     string
	uid      uint32
	listener *net.UnixListener
	handler  func(Command)
	closed   atomic.Bool
	wg       sync.WaitGroup
}

// Listen binds socketPath (0600 inside a 0700/user-owned dir) and starts accepting commands.
func Listen(socketPath string, handler func(Command)) (*Server, error) {
	if handler == nil {
		return nil, errors.New("nil control command handler")
	}
	ln, myUID, err := BindUnixSocket(socketPath)
	if err != nil {
		return nil, err
	}
	s := &Server{
		path:     socketPath,
		uid:      myUID,
		listener: ln,
		handler:  handler,
	}
	s.wg.Add(1)
	go s.acceptLoop()
	return s, nil
}

// Path returns the bound socket path.
func (s *Server) Path() string {
	return s.path
}

// Close stops accepting connections, waits for the accept loop to exit, and removes the socket.
func (s *Server) Close() error {
	if !s.closed.CompareAndSwap(false, true) {
		return nil
	}
	err := s.listener.Close()
	s.wg.Wait()
	if info, lstatErr := os.Lstat(s.path); lstatErr == nil && info.Mode()&os.ModeSymlink == 0 && info.Mode()&os.ModeSocket != 0 {
		removeQuiet(s.path)
	}
	return err
}

func (s *Server) acceptLoop() {
	defer s.wg.Done()
	for {
		conn, err := s.listener.AcceptUnix()
		if err != nil {
			if s.closed.Load() || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		if s.closed.Load() {
			closeQuiet(conn)
			return
		}
		s.handleConn(conn)
	}
}

func (s *Server) handleConn(conn *net.UnixConn) {
	defer closeQuiet(conn)
	if err := conn.SetDeadline(time.Now().Add(socketIOTimeout)); err != nil {
		return
	}

	if err := verifyPeerUID(conn, s.uid); err != nil {
		writeQuiet(conn, "err\n")
		return
	}

	// Read at most MaxCommandBytes + 1 bytes to detect oversized inputs fail-closed.
	lr := io.LimitReader(conn, MaxCommandBytes+1)
	reader := bufio.NewReaderSize(lr, MaxCommandBytes+1)
	line, err := reader.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		writeQuiet(conn, "err\n")
		return
	}
	if len(line) == 0 || len(line) > MaxCommandBytes {
		writeQuiet(conn, "err\n")
		return
	}

	cmd, err := ParseCommand(line)
	if err != nil {
		writeQuiet(conn, "err\n")
		return
	}
	if _, err := conn.Write([]byte("ok\n")); err != nil {
		return
	}
	s.handler(cmd)
}
