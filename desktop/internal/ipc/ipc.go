//go:build unix

// Package ipc implements the authenticated private per-child Unix RPC channel and
// daemon -> UI live control event stream between the resident mixtape-desktop daemon
// and ephemeral mixtape-desktop-ui Pure-Go Gio children.
//
// Security properties:
//   - Per-child ephemeral 256-bit random bearer token (crypto/rand) delivered to the child
//     exclusively via an inherited pipe file descriptor (fd 3), never via argv or env.
//   - Per-child private Unix domain socket (0600 inside a 0700 user-owned directory).
//   - Kernel peer UID check (SO_PEERCRED / LOCAL_PEERCRED) on every connection.
//   - Constant-time bearer token verification on every request and event subscription.
//   - Fail-closed window-mode, origin, and untrusted-artifact path enforcement
//     (policy.VerifyMethodOriginForMode) on BOTH child and daemon sides.
package ipc

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/n0mahd/mixtape/desktop/internal/control"
	"github.com/n0mahd/mixtape/desktop/internal/policy"
)

const (
	// MaxMessageBytes caps every IPC request/response frame (64 KiB).
	MaxMessageBytes = 64 * 1024
	// MaxBootstrapBytes caps the inherited pipe bootstrap JSON payload (16 KiB).
	MaxBootstrapBytes = 16 * 1024

	// SubscribeMethod is the internal method used by mixtape-desktop-ui to open a
	// persistent daemon -> child control event stream on the per-child Unix socket.
	SubscribeMethod = "__subscribe__"

	defaultRPCTimeout = 10 * time.Second
	longRPCTimeout    = 310 * time.Second
)

// StructuredError may be implemented by handler errors (such as *passkey.Error) to
// propagate exact WebAuthn error codes and DOMException names over IPC.
type StructuredError interface {
	error
	IPCErrorCode() string
	IPCDOMName() string
}

// Bootstrap is serialized once by the daemon and passed to mixtape-desktop-ui over an
// inherited pipe fd (never argv, never environment variables).
type Bootstrap struct {
	IPCSocket         string            `json:"ipcSocket"`
	Token             string            `json:"token"`
	WindowMode        policy.WindowMode `json:"windowMode,omitempty"`
	HubOrigin         string            `json:"hubOrigin,omitempty"`
	MainOrigin        string            `json:"mainOrigin,omitempty"`
	InitialURL        string            `json:"initialUrl"`
	Home              string            `json:"home,omitempty"`
	ClientID          string            `json:"clientId,omitempty"`
	BackendName       string            `json:"backendName,omitempty"`
	CredentialBackend string            `json:"credentialBackend,omitempty"`
	Title             string            `json:"title,omitempty"`
	Width             int               `json:"width,omitempty"`
	Height            int               `json:"height,omitempty"`
	MinWidth          int               `json:"minWidth,omitempty"`
	MinHeight         int               `json:"minHeight,omitempty"`
	NonResizable      bool              `json:"nonResizable,omitempty"`
	AlwaysOnTop       bool              `json:"alwaysOnTop,omitempty"`
	DarkMode          bool              `json:"darkMode,omitempty"`
	LightMode         bool              `json:"lightMode,omitempty"`
	AutoCloseTestMS   int               `json:"autoCloseTestMs,omitempty"`
	CookieDir         string            `json:"cookieDir,omitempty"`
}

// EffectiveMode returns WindowMode, defaulting empty to policy.ModeHub for backwards compatibility.
func (b Bootstrap) EffectiveMode() policy.WindowMode {
	if b.WindowMode == "" {
		return policy.ModeHub
	}
	return b.WindowMode
}

// String formats Bootstrap with Token redacted.
func (b Bootstrap) String() string {
	return fmt.Sprintf("{IPCSocket:%s Token:[REDACTED] Mode:%s HubOrigin:%s MainOrigin:%s InitialURL:%s ClientID:%s BackendName:%s DarkMode:%t AutoCloseTestMS:%d}",
		b.IPCSocket, b.EffectiveMode(), b.HubOrigin, b.MainOrigin, b.InitialURL, b.ClientID, b.BackendName, b.DarkMode, b.AutoCloseTestMS)
}

// GoString formats Bootstrap for %#v with Token redacted.
func (b Bootstrap) GoString() string {
	return fmt.Sprintf("ipc.Bootstrap{IPCSocket:%q, Token:\"[REDACTED]\", WindowMode:%q, HubOrigin:%q, MainOrigin:%q, InitialURL:%q, ClientID:%q, BackendName:%q, DarkMode:%t, AutoCloseTestMS:%d}",
		b.IPCSocket, b.EffectiveMode(), b.HubOrigin, b.MainOrigin, b.InitialURL, b.ClientID, b.BackendName, b.DarkMode, b.AutoCloseTestMS)
}

// Request is one newline-delimited JSON RPC frame from UI child to resident daemon.
type Request struct {
	Token  string          `json:"token"`
	Method string          `json:"method"`
	URL    string          `json:"url"`
	Params json.RawMessage `json:"params,omitempty"`
}

// String formats Request with Token redacted.
func (r Request) String() string {
	return fmt.Sprintf("{Token:[REDACTED] Method:%s URL:%s}", r.Method, r.URL)
}

// GoString formats Request for %#v with Token redacted.
func (r Request) GoString() string {
	return fmt.Sprintf("ipc.Request{Token:\"[REDACTED]\", Method:%q, URL:%q}", r.Method, r.URL)
}

// Response is one newline-delimited JSON RPC reply from resident daemon to UI child.
type Response struct {
	OK      bool            `json:"ok"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   string          `json:"error,omitempty"`
	Code    string          `json:"code,omitempty"`
	DOMName string          `json:"domName,omitempty"`
}

// ControlEventKind identifies a daemon -> open UI child live control command.
type ControlEventKind string

// Supported daemon -> UI live control event kinds.
const (
	EventNavigate    ControlEventKind = "navigate"
	EventFocus       ControlEventKind = "focus"
	EventReload      ControlEventKind = "reload"
	EventEvalUpdate  ControlEventKind = "eval_update"
	EventMainEvent   ControlEventKind = "main_event"
	EventLocalSynced ControlEventKind = "local_synced"
	EventClose       ControlEventKind = "close"
)

// ControlEvent is one newline-delimited JSON command pushed from the resident daemon
// to an already-open mixtape-desktop-ui child over its authenticated subscription socket.
type ControlEvent struct {
	Kind    ControlEventKind `json:"kind"`
	URL     string           `json:"url,omitempty"`
	Event   string           `json:"event,omitempty"`
	Payload json.RawMessage  `json:"payload,omitempty"`
}

// GenerateToken returns a fresh 256-bit cryptographically random hex token (64 ASCII chars).
func GenerateToken() (string, error) {
	var raw [32]byte
	if _, err := io.ReadFull(rand.Reader, raw[:]); err != nil {
		return "", fmt.Errorf("generate IPC token: %w", err)
	}
	defer clear(raw[:])
	return hex.EncodeToString(raw[:]), nil
}

func closeQuiet(c io.Closer) {
	if err := c.Close(); err != nil {
		_ = err
	}
}

// NewBootstrapPipe encodes cfg onto a pipe whose read end is returned for cmd.ExtraFiles.
// The write end is closed immediately so the child sees EOF after reading cfg.
func NewBootstrapPipe(cfg Bootstrap) (*os.File, error) {
	payload, err := json.Marshal(cfg)
	if err != nil {
		return nil, fmt.Errorf("marshal bootstrap: %w", err)
	}
	defer clear(payload)
	if len(payload) > MaxBootstrapBytes {
		return nil, errors.New("bootstrap payload exceeds safety cap")
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("create bootstrap pipe: %w", err)
	}
	if _, err := w.Write(payload); err != nil {
		closeQuiet(w)
		closeQuiet(r)
		return nil, fmt.Errorf("write bootstrap pipe: %w", err)
	}
	if err := w.Close(); err != nil {
		closeQuiet(r)
		return nil, fmt.Errorf("close bootstrap pipe writer: %w", err)
	}
	return r, nil
}

// ReadBootstrapFD reads and parses the Bootstrap JSON from inherited file descriptor fdNum
// (typically 3, the first entry in exec.Cmd.ExtraFiles) and closes the fd immediately.
func ReadBootstrapFD(fdNum uintptr) (Bootstrap, error) {
	f := os.NewFile(fdNum, "mixtape-bootstrap-pipe")
	if f == nil {
		return Bootstrap{}, fmt.Errorf("invalid bootstrap fd %d", fdNum)
	}
	defer closeQuiet(f)

	data, err := io.ReadAll(io.LimitReader(f, MaxBootstrapBytes+1))
	if err != nil {
		return Bootstrap{}, fmt.Errorf("read bootstrap fd: %w", err)
	}
	defer clear(data)
	if len(data) == 0 || len(data) > MaxBootstrapBytes {
		return Bootstrap{}, errors.New("bootstrap payload missing or oversized")
	}
	var cfg Bootstrap
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Bootstrap{}, fmt.Errorf("parse bootstrap JSON: %w", err)
	}
	mode := cfg.EffectiveMode()
	if cfg.IPCSocket == "" || len(cfg.Token) != 64 {
		return Bootstrap{}, errors.New("bootstrap JSON missing required IPC fields")
	}
	switch mode {
	case policy.ModeHub:
		if cfg.HubOrigin == "" {
			return Bootstrap{}, errors.New("bootstrap JSON missing hubOrigin for hub mode")
		}
	case policy.ModeMain, policy.ModePasskeyPrompt:
		if cfg.MainOrigin == "" {
			return Bootstrap{}, errors.New("bootstrap JSON missing mainOrigin for local mode")
		}
	default:
		return Bootstrap{}, fmt.Errorf("unsupported bootstrap window mode %q", mode)
	}
	return cfg, nil
}

// Handler services an authenticated, origin-verified IPC method call on the daemon.
type Handler func(method string, pageURL string, params json.RawMessage) (any, error)

// ServerConfig configures an authenticated per-child IPC server.
type ServerConfig struct {
	SocketDir  string
	Mode       policy.WindowMode
	HubOrigin  string
	MainOrigin string
	Handler    Handler
}

type serverState struct {
	closed atomic.Bool
	wg     sync.WaitGroup

	subMu   sync.Mutex
	subConn *net.UnixConn
}

// Server serves authenticated per-child IPC calls and live control events over a private 0600 Unix socket.
type Server struct {
	socketPath string
	token      []byte
	mode       policy.WindowMode
	hubOrigin  string
	mainOrigin string
	listener   *net.UnixListener
	handler    Handler
	state      *serverState
}

// String formats Server with its ephemeral bearer token redacted.
func (s Server) String() string {
	return fmt.Sprintf("{socketPath:%s token:[REDACTED] mode:%s hubOrigin:%s mainOrigin:%s}", s.socketPath, s.mode, s.hubOrigin, s.mainOrigin)
}

// GoString formats Server for %#v with its ephemeral bearer token redacted.
func (s Server) GoString() string {
	return fmt.Sprintf("ipc.Server{socketPath:%q, token:\"[REDACTED]\", mode:%q, hubOrigin:%q, mainOrigin:%q}", s.socketPath, s.mode, s.hubOrigin, s.mainOrigin)
}

// MarshalText redacts Server Token if formatted as text.
func (s Server) MarshalText() ([]byte, error) {
	return []byte(s.String()), nil
}

func verifyPrivateSocketDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("inspect IPC socket dir %s: %w", dir, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("refusing IPC socket in non-directory or symlink %s", dir)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("refusing IPC socket dir %s with overly permissive mode %04o (require 0700-only)", dir, perm)
	}
	return nil
}

// NewServer creates a fresh ModeHub IPC server inside socketDir.
func NewServer(socketDir, hubOrigin string, handler Handler) (*Server, string, error) {
	return NewServerWithConfig(ServerConfig{
		SocketDir: socketDir,
		Mode:      policy.ModeHub,
		HubOrigin: hubOrigin,
		Handler:   handler,
	})
}

// NewServerWithConfig creates a fresh 256-bit token and private 0600 Unix socket inside cfg.SocketDir.
func NewServerWithConfig(cfg ServerConfig) (*Server, string, error) {
	if cfg.Handler == nil {
		return nil, "", errors.New("nil IPC handler")
	}
	mode := cfg.Mode
	if mode == "" {
		mode = policy.ModeHub
	}
	var canonicalHub, canonicalMain string
	switch mode {
	case policy.ModeHub:
		var ok bool
		canonicalHub, ok = policy.ParseOriginString(cfg.HubOrigin)
		if !ok {
			return nil, "", fmt.Errorf("invalid hub origin %q", cfg.HubOrigin)
		}
	case policy.ModeMain, policy.ModePasskeyPrompt:
		var ok bool
		canonicalMain, ok = policy.ParseOriginString(cfg.MainOrigin)
		if !ok {
			return nil, "", fmt.Errorf("invalid local origin %q", cfg.MainOrigin)
		}
	default:
		return nil, "", fmt.Errorf("unsupported window mode %q", mode)
	}

	if _, lstatErr := os.Lstat(cfg.SocketDir); lstatErr == nil {
		if err := verifyPrivateSocketDir(cfg.SocketDir); err != nil {
			return nil, "", err
		}
	} else if !errors.Is(lstatErr, os.ErrNotExist) {
		return nil, "", fmt.Errorf("inspect IPC socket dir %s: %w", cfg.SocketDir, lstatErr)
	}

	token, err := GenerateToken()
	if err != nil {
		return nil, "", err
	}
	var suffix [6]byte
	if _, randErr := io.ReadFull(rand.Reader, suffix[:]); randErr != nil {
		return nil, "", fmt.Errorf("generate socket suffix: %w", randErr)
	}
	sockPath := filepath.Join(cfg.SocketDir, fmt.Sprintf("u-%s.sock", hex.EncodeToString(suffix[:])))
	ln, _, err := control.BindUnixSocket(sockPath)
	if err != nil {
		return nil, "", err
	}
	if err := verifyPrivateSocketDir(cfg.SocketDir); err != nil {
		closeQuiet(ln)
		if rmErr := os.Remove(sockPath); rmErr != nil {
			_ = rmErr
		}
		return nil, "", err
	}
	s := &Server{
		socketPath: sockPath,
		token:      []byte(token),
		mode:       mode,
		hubOrigin:  canonicalHub,
		mainOrigin: canonicalMain,
		listener:   ln,
		handler:    cfg.Handler,
		state:      &serverState{},
	}
	s.state.wg.Add(1)
	go s.acceptLoop()
	return s, token, nil
}

// SocketPath returns the private Unix socket path.
func (s *Server) SocketPath() string {
	return s.socketPath
}

// Mode returns the Server's WindowMode.
func (s *Server) Mode() policy.WindowMode {
	return s.mode
}

// HubOrigin returns the Server's canonical hub origin (empty for local modes).
func (s *Server) HubOrigin() string {
	return s.hubOrigin
}

// SendEvent pushes a live ControlEvent to the currently subscribed UI child, returning
// true iff the event was written cleanly to an active child connection.
func (s *Server) SendEvent(ev ControlEvent) bool {
	if s == nil || s.state == nil || s.state.closed.Load() {
		return false
	}
	wire, err := json.Marshal(ev)
	if err != nil {
		return false
	}
	wire = append(wire, '\n')
	if len(wire) > MaxMessageBytes {
		return false
	}

	s.state.subMu.Lock()
	defer s.state.subMu.Unlock()
	if s.state.subConn == nil {
		return false
	}
	if err := s.state.subConn.SetWriteDeadline(time.Now().Add(2 * time.Second)); err != nil {
		closeQuiet(s.state.subConn)
		s.state.subConn = nil
		return false
	}
	if _, err := s.state.subConn.Write(wire); err != nil {
		closeQuiet(s.state.subConn)
		s.state.subConn = nil
		return false
	}
	return true
}

// HasSubscriber reports whether a UI child is currently connected to the live event stream.
func (s *Server) HasSubscriber() bool {
	if s == nil || s.state == nil {
		return false
	}
	s.state.subMu.Lock()
	defer s.state.subMu.Unlock()
	return s.state.subConn != nil
}

// Close shuts down the IPC socket, closes any subscribed stream, clears the ephemeral
// bearer token, and unlinks the socket.
func (s *Server) Close() error {
	if s == nil || s.state == nil || !s.state.closed.CompareAndSwap(false, true) {
		return nil
	}
	s.state.subMu.Lock()
	if s.state.subConn != nil {
		closeQuiet(s.state.subConn)
		s.state.subConn = nil
	}
	s.state.subMu.Unlock()

	err := s.listener.Close()
	s.state.wg.Wait()
	clear(s.token)
	if info, lstatErr := os.Lstat(s.socketPath); lstatErr == nil && info.Mode()&os.ModeSymlink == 0 && info.Mode()&os.ModeSocket != 0 {
		if rmErr := os.Remove(s.socketPath); rmErr != nil {
			_ = rmErr
		}
	}
	return err
}

func (s *Server) acceptLoop() {
	defer s.state.wg.Done()
	for {
		conn, err := s.listener.AcceptUnix()
		if err != nil {
			if s.state.closed.Load() || errors.Is(err, net.ErrClosed) {
				return
			}
			continue
		}
		if s.state.closed.Load() {
			closeQuiet(conn)
			return
		}
		s.state.wg.Add(1)
		go func(c *net.UnixConn) {
			defer s.state.wg.Done()
			s.handleConn(c)
		}(conn)
	}
}

func (s *Server) handleConn(conn *net.UnixConn) {
	if err := conn.SetDeadline(time.Now().Add(defaultRPCTimeout)); err != nil {
		closeQuiet(conn)
		return
	}

	if err := control.VerifyUnixPeerUID(conn); err != nil {
		writeResponse(conn, Response{
			OK:      false,
			Error:   "peer UID mismatch",
			Code:    "security_error",
			DOMName: "SecurityError",
		})
		closeQuiet(conn)
		return
	}

	line, err := bufio.NewReaderSize(io.LimitReader(conn, MaxMessageBytes+1), MaxMessageBytes+1).ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		writeResponse(conn, Response{OK: false, Error: "failed to read IPC request", Code: "invalid_input", DOMName: "TypeError"})
		closeQuiet(conn)
		return
	}
	if len(line) == 0 || len(line) > MaxMessageBytes {
		clear(line)
		writeResponse(conn, Response{OK: false, Error: "IPC request empty or exceeds 64 KiB cap", Code: "invalid_input", DOMName: "TypeError"})
		closeQuiet(conn)
		return
	}

	var req Request
	unmarshalErr := json.Unmarshal(line, &req)
	clear(line)
	if unmarshalErr != nil {
		writeResponse(conn, Response{OK: false, Error: "malformed IPC JSON", Code: "invalid_input", DOMName: "TypeError"})
		closeQuiet(conn)
		return
	}

	reqToken := []byte(req.Token)
	tokenOK := subtle.ConstantTimeCompare(reqToken, s.token) == 1
	clear(reqToken)
	if !tokenOK {
		writeResponse(conn, Response{
			OK:      false,
			Error:   "invalid IPC bearer token",
			Code:    "security_error",
			DOMName: "SecurityError",
		})
		closeQuiet(conn)
		return
	}

	// Persistent live daemon -> UI control event subscription.
	if req.Method == SubscribeMethod {
		if dlErr := conn.SetDeadline(time.Time{}); dlErr != nil {
			closeQuiet(conn)
			return
		}
		writeResponse(conn, Response{OK: true})
		s.state.subMu.Lock()
		if s.state.closed.Load() {
			s.state.subMu.Unlock()
			closeQuiet(conn)
			return
		}
		if s.state.subConn != nil {
			closeQuiet(s.state.subConn)
		}
		s.state.subConn = conn
		s.state.subMu.Unlock()
		return
	}

	defer closeQuiet(conn)

	if policyErr := policy.VerifyMethodOriginForMode(s.mode, req.Method, req.URL, s.hubOrigin, s.mainOrigin); policyErr != nil {
		writeResponse(conn, Response{
			OK:      false,
			Error:   policyErr.Error(),
			Code:    "security_error",
			DOMName: "SecurityError",
		})
		return
	}

	if isLongMethod(req.Method) {
		if wdlErr := conn.SetWriteDeadline(time.Now().Add(longRPCTimeout)); wdlErr != nil {
			return
		}
	}

	res, err := s.handler(req.Method, req.URL, req.Params)
	if err != nil {
		code := "not_allowed"
		domName := "NotAllowedError"
		var se StructuredError
		if errors.As(err, &se) {
			code = se.IPCErrorCode()
			domName = se.IPCDOMName()
		} else if errors.Is(err, policy.ErrSecurity) {
			code = "security_error"
			domName = "SecurityError"
		}
		writeResponse(conn, Response{
			OK:      false,
			Error:   err.Error(),
			Code:    code,
			DOMName: domName,
		})
		return
	}

	raw, err := json.Marshal(res)
	if err != nil {
		writeResponse(conn, Response{OK: false, Error: "failed to serialize IPC response", Code: "store_error", DOMName: "UnknownError"})
		return
	}
	writeResponse(conn, Response{OK: true, Result: raw})
}

func isLongMethod(method string) bool {
	switch method {
	case "passkey_create",
		"passkey_get",
		"install_linux_passkey_helper",
		"sync_now",
		"cli_status",
		"sync_cookies_now",
		"set_cookie_consent",
		"launch_cookie_browser",
		"set_t3_overlay",
		"set_herdr_overlay",
		"set_board_remote_actions",
		"apply_app_theme",
		"remove_app_theme",
		"connect_local_hub",
		"pair_machine",
		"setup_local_hub",
		"check_for_updates",
		"install_app_update":
		return true
	default:
		return false
	}
}

func writeResponse(conn net.Conn, resp Response) {
	b, err := json.Marshal(resp)
	if err != nil {
		return
	}
	b = append(b, '\n')
	if _, werr := conn.Write(b); werr != nil {
		_ = werr
	}
}

type clientState struct {
	tokenMu sync.RWMutex
}

// Client is used by mixtape-desktop-ui to issue authenticated RPC calls and receive live
// control events from the resident daemon.
type Client struct {
	socketPath string
	token      []byte
	mode       policy.WindowMode
	hubOrigin  string
	mainOrigin string
	state      *clientState
}

// String formats Client with its ephemeral bearer token redacted.
func (c Client) String() string {
	return fmt.Sprintf("{socketPath:%s token:[REDACTED] mode:%s hubOrigin:%s mainOrigin:%s}", c.socketPath, c.mode, c.hubOrigin, c.mainOrigin)
}

// GoString formats Client for %#v with its ephemeral bearer token redacted.
func (c Client) GoString() string {
	return fmt.Sprintf("ipc.Client{socketPath:%q, token:\"[REDACTED]\", mode:%q, hubOrigin:%q, mainOrigin:%q}", c.socketPath, c.mode, c.hubOrigin, c.mainOrigin)
}

// MarshalText redacts Client Token if formatted as text.
func (c Client) MarshalText() ([]byte, error) {
	return []byte(c.String()), nil
}

// NewClient constructs an IPC client from the child's inherited Bootstrap config.
func NewClient(cfg Bootstrap) *Client {
	return &Client{
		socketPath: cfg.IPCSocket,
		token:      []byte(cfg.Token),
		mode:       cfg.EffectiveMode(),
		hubOrigin:  cfg.HubOrigin,
		mainOrigin: cfg.MainOrigin,
		state:      &clientState{},
	}
}

func (c *Client) readToken() (string, error) {
	if c == nil {
		return "", errors.New("nil IPC client")
	}
	if c.state != nil {
		c.state.tokenMu.RLock()
		defer c.state.tokenMu.RUnlock()
	}
	if len(c.token) == 0 {
		return "", errors.New("IPC client closed")
	}
	return string(c.token), nil
}

// Close zeros the ephemeral bearer token held by the client.
func (c *Client) Close() {
	if c == nil {
		return
	}
	if c.state != nil {
		c.state.tokenMu.Lock()
		defer c.state.tokenMu.Unlock()
	}
	clear(c.token)
	c.token = nil
}

// Call enforces policy.VerifyMethodOriginForMode locally first (defense-in-depth), then
// sends an authenticated request to the resident daemon over the private Unix socket.
func (c *Client) Call(method, nativePageURL string, params json.RawMessage) (Response, error) {
	if err := policy.VerifyMethodOriginForMode(c.mode, method, nativePageURL, c.hubOrigin, c.mainOrigin); err != nil {
		return Response{
			OK:      false,
			Error:   err.Error(),
			Code:    "security_error",
			DOMName: "SecurityError",
		}, err
	}
	return c.CallRaw(method, nativePageURL, params)
}

// CallRaw sends the RPC without client-side pre-filtering (used in tests to verify the
// daemon enforces the exact same origin/path checks fail-closed).
func (c *Client) CallRaw(method, pageURL string, params json.RawMessage) (Response, error) {
	tok, err := c.readToken()
	if err != nil {
		return Response{}, err
	}
	req := Request{
		Token:  tok,
		Method: method,
		URL:    pageURL,
		Params: params,
	}
	wire, err := json.Marshal(req)
	if err != nil {
		return Response{}, fmt.Errorf("marshal IPC request: %w", err)
	}
	origWire := wire
	defer func() {
		clear(origWire)
		clear(wire)
	}()
	wire = append(wire, '\n')
	if len(wire) > MaxMessageBytes {
		return Response{}, errors.New("IPC request exceeds 64 KiB cap")
	}

	timeout := defaultRPCTimeout
	if isLongMethod(method) {
		timeout = longRPCTimeout
	}

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	d := net.Dialer{Timeout: defaultRPCTimeout}
	conn, err := d.DialContext(ctx, "unix", c.socketPath)
	if err != nil {
		return Response{}, fmt.Errorf("dial daemon IPC: %w", err)
	}
	defer closeQuiet(conn)
	if deadlineErr := conn.SetDeadline(time.Now().Add(timeout)); deadlineErr != nil {
		return Response{}, fmt.Errorf("set IPC deadline: %w", deadlineErr)
	}

	if _, writeErr := conn.Write(wire); writeErr != nil {
		return Response{}, fmt.Errorf("write IPC request: %w", writeErr)
	}
	line, err := bufio.NewReaderSize(io.LimitReader(conn, MaxMessageBytes+1), MaxMessageBytes+1).ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return Response{}, fmt.Errorf("read IPC response: %w", err)
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		return Response{}, fmt.Errorf("parse IPC response: %w", err)
	}
	if !resp.OK {
		return resp, &RPCError{Msg: resp.Error, Code: resp.Code, DOMName: resp.DOMName}
	}
	return resp, nil
}

// RPCError preserves structured error codes and WebAuthn DOMNames returned by the daemon.
type RPCError struct {
	Msg     string
	Code    string
	DOMName string
}

// Error implements error.
func (e *RPCError) Error() string { return e.Msg }

// IPCErrorCode returns the structured error code.
func (e *RPCError) IPCErrorCode() string {
	if e.Code == "" {
		return "not_allowed"
	}
	return e.Code
}

// IPCDOMName returns the WebAuthn DOMException name.
func (e *RPCError) IPCDOMName() string {
	if e.DOMName == "" {
		return "NotAllowedError"
	}
	return e.DOMName
}

// Subscribe connects to the daemon's live control event stream and invokes onEvent for
// every ControlEvent until ctx is canceled or the daemon closes the socket.
func (c *Client) Subscribe(ctx context.Context, onEvent func(ControlEvent)) error {
	tok, err := c.readToken()
	if err != nil {
		return err
	}
	req := Request{
		Token:  tok,
		Method: SubscribeMethod,
	}
	wire, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("marshal subscribe request: %w", err)
	}
	origWire := wire
	defer func() {
		clear(origWire)
		clear(wire)
	}()
	wire = append(wire, '\n')

	d := net.Dialer{Timeout: defaultRPCTimeout}
	conn, err := d.DialContext(ctx, "unix", c.socketPath)
	if err != nil {
		return fmt.Errorf("dial daemon control stream: %w", err)
	}
	defer closeQuiet(conn)

	subDone := make(chan struct{})
	defer close(subDone)
	go func() {
		select {
		case <-ctx.Done():
			closeQuiet(conn)
		case <-subDone:
		}
	}()

	if dlErr := conn.SetWriteDeadline(time.Now().Add(defaultRPCTimeout)); dlErr != nil {
		return dlErr
	}
	if _, wErr := conn.Write(wire); wErr != nil {
		return fmt.Errorf("write subscribe request: %w", wErr)
	}
	if dlErr := conn.SetDeadline(time.Time{}); dlErr != nil {
		return dlErr
	}

	reader := bufio.NewReaderSize(conn, MaxMessageBytes+1)
	ackLine, err := reader.ReadBytes('\n')
	if err != nil {
		return fmt.Errorf("read subscribe ack: %w", err)
	}
	var ack Response
	if err := json.Unmarshal(ackLine, &ack); err != nil || !ack.OK {
		return errors.New("daemon rejected control stream subscription")
	}

	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 && len(line) <= MaxMessageBytes {
			var ev ControlEvent
			if uErr := json.Unmarshal(line, &ev); uErr == nil && onEvent != nil {
				onEvent(ev)
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) || ctx.Err() != nil {
				return nil
			}
			return readErr
		}
	}
}
