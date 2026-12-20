//go:build unix

// Package ipc implements the authenticated private per-child Unix RPC channel between the
// resident mixtape-desktop daemon and the ephemeral mixtape-desktop-ui WebView child.
//
// Security properties:
//   - Per-child ephemeral 256-bit random bearer token (crypto/rand) delivered to the child
//     exclusively via an inherited pipe file descriptor (fd 3), never via argv or env.
//   - Per-child private Unix domain socket (0600 inside a 0700 user-owned directory).
//   - Kernel peer UID check (SO_PEERCRED / LOCAL_PEERCRED) on every connection.
//   - Constant-time bearer token verification on every request.
//   - Fail-closed origin and untrusted-artifact path enforcement (policy.VerifyMethodOrigin)
//     on BOTH child and daemon sides.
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

	"github.com/n0mahd/mixtape/desktop-go/internal/control"
	"github.com/n0mahd/mixtape/desktop-go/internal/policy"
)

const (
	// MaxMessageBytes caps every IPC request/response frame (64 KiB).
	MaxMessageBytes = 64 * 1024
	// MaxBootstrapBytes caps the inherited pipe bootstrap JSON payload (16 KiB).
	MaxBootstrapBytes = 16 * 1024

	rpcTimeout = 5 * time.Second
)

// Bootstrap is serialized once by the daemon and passed to mixtape-desktop-ui over an
// inherited pipe fd (never argv, never environment variables).
type Bootstrap struct {
	IPCSocket       string `json:"ipcSocket"`
	Token           string `json:"token"`
	HubOrigin       string `json:"hubOrigin"`
	InitialURL      string `json:"initialUrl"`
	ClientID        string `json:"clientId,omitempty"`
	BackendName     string `json:"backendName"`
	DarkMode        bool   `json:"darkMode,omitempty"`
	AutoCloseTestMS int    `json:"autoCloseTestMs,omitempty"`
}

// String formats Bootstrap with Token redacted.
func (b Bootstrap) String() string {
	return fmt.Sprintf("{IPCSocket:%s Token:[REDACTED] HubOrigin:%s InitialURL:%s ClientID:%s BackendName:%s DarkMode:%t AutoCloseTestMS:%d}",
		b.IPCSocket, b.HubOrigin, b.InitialURL, b.ClientID, b.BackendName, b.DarkMode, b.AutoCloseTestMS)
}

// GoString formats Bootstrap for %#v with Token redacted.
func (b Bootstrap) GoString() string {
	return fmt.Sprintf("ipc.Bootstrap{IPCSocket:%q, Token:\"[REDACTED]\", HubOrigin:%q, InitialURL:%q, ClientID:%q, BackendName:%q, DarkMode:%t, AutoCloseTestMS:%d}",
		b.IPCSocket, b.HubOrigin, b.InitialURL, b.ClientID, b.BackendName, b.DarkMode, b.AutoCloseTestMS)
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
	return fmt.Sprintf("{Token:[REDACTED] Method:%s URL:%s Params:%s}", r.Method, r.URL, string(r.Params))
}

// GoString formats Request for %#v with Token redacted.
func (r Request) GoString() string {
	return fmt.Sprintf("ipc.Request{Token:\"[REDACTED]\", Method:%q, URL:%q, Params:%q}", r.Method, r.URL, string(r.Params))
}

// Response is one newline-delimited JSON RPC reply from resident daemon to UI child.
type Response struct {
	OK      bool            `json:"ok"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   string          `json:"error,omitempty"`
	Code    string          `json:"code,omitempty"`
	DOMName string          `json:"domName,omitempty"`
}

// GenerateToken returns a fresh 256-bit cryptographically random hex token (64 ASCII chars).
func GenerateToken() (string, error) {
	var raw [32]byte
	if _, err := io.ReadFull(rand.Reader, raw[:]); err != nil {
		return "", fmt.Errorf("generate IPC token: %w", err)
	}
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
	if cfg.IPCSocket == "" || len(cfg.Token) != 64 || cfg.HubOrigin == "" {
		return Bootstrap{}, errors.New("bootstrap JSON missing required fields")
	}
	return cfg, nil
}

// Handler services an authenticated, origin-verified IPC method call on the daemon.
type Handler func(method string, pageURL string, params json.RawMessage) (any, error)

type serverState struct {
	closed atomic.Bool
	wg     sync.WaitGroup
}

// Server serves authenticated per-child IPC calls over a private 0600 Unix socket.
type Server struct {
	socketPath string
	token      []byte
	hubOrigin  string
	listener   *net.UnixListener
	handler    Handler
	state      *serverState
}

// String formats Server with its ephemeral bearer token redacted.
func (s Server) String() string {
	return fmt.Sprintf("{socketPath:%s token:[REDACTED] hubOrigin:%s}", s.socketPath, s.hubOrigin)
}

// GoString formats Server for %#v with its ephemeral bearer token redacted.
func (s Server) GoString() string {
	return fmt.Sprintf("ipc.Server{socketPath:%q, token:\"[REDACTED]\", hubOrigin:%q}", s.socketPath, s.hubOrigin)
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

// NewServer creates a fresh 256-bit token and private 0600 Unix socket inside socketDir
// (which is verified/created as 0700 owned by current UID).
func NewServer(socketDir, hubOrigin string, handler Handler) (*Server, string, error) {
	if handler == nil {
		return nil, "", errors.New("nil IPC handler")
	}
	canonicalOrigin, ok := policy.ParseOriginString(hubOrigin)
	if !ok {
		return nil, "", fmt.Errorf("invalid hub origin %q", hubOrigin)
	}
	// If socketDir already exists, verify strict 0700-only permissions before creating a socket.
	if _, lstatErr := os.Lstat(socketDir); lstatErr == nil {
		if err := verifyPrivateSocketDir(socketDir); err != nil {
			return nil, "", err
		}
	} else if !errors.Is(lstatErr, os.ErrNotExist) {
		return nil, "", fmt.Errorf("inspect IPC socket dir %s: %w", socketDir, lstatErr)
	}

	token, err := GenerateToken()
	if err != nil {
		return nil, "", err
	}
	var suffix [6]byte
	if _, randErr := io.ReadFull(rand.Reader, suffix[:]); randErr != nil {
		return nil, "", fmt.Errorf("generate socket suffix: %w", randErr)
	}
	sockPath := filepath.Join(socketDir, fmt.Sprintf("u-%s.sock", hex.EncodeToString(suffix[:])))
	ln, _, err := control.BindUnixSocket(sockPath)
	if err != nil {
		return nil, "", err
	}
	if err := verifyPrivateSocketDir(socketDir); err != nil {
		closeQuiet(ln)
		if rmErr := os.Remove(sockPath); rmErr != nil {
			_ = rmErr
		}
		return nil, "", err
	}
	s := &Server{
		socketPath: sockPath,
		token:      []byte(token),
		hubOrigin:  canonicalOrigin,
		listener:   ln,
		handler:    handler,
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

// Close shuts down the IPC socket, clears the ephemeral bearer token, and unlinks the socket.
func (s *Server) Close() error {
	if s == nil || s.state == nil || !s.state.closed.CompareAndSwap(false, true) {
		return nil
	}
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
	defer closeQuiet(conn)
	if err := conn.SetDeadline(time.Now().Add(rpcTimeout)); err != nil {
		return
	}

	if err := control.VerifyUnixPeerUID(conn); err != nil {
		writeResponse(conn, Response{
			OK:      false,
			Error:   "peer UID mismatch",
			Code:    "security_error",
			DOMName: "SecurityError",
		})
		return
	}

	line, err := bufio.NewReaderSize(io.LimitReader(conn, MaxMessageBytes+1), MaxMessageBytes+1).ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		writeResponse(conn, Response{OK: false, Error: "failed to read IPC request", Code: "invalid_input", DOMName: "TypeError"})
		return
	}
	if len(line) == 0 || len(line) > MaxMessageBytes {
		writeResponse(conn, Response{OK: false, Error: "IPC request empty or exceeds 64 KiB cap", Code: "invalid_input", DOMName: "TypeError"})
		return
	}

	var req Request
	if unmarshalErr := json.Unmarshal(line, &req); unmarshalErr != nil {
		writeResponse(conn, Response{OK: false, Error: "malformed IPC JSON", Code: "invalid_input", DOMName: "TypeError"})
		return
	}

	if subtle.ConstantTimeCompare([]byte(req.Token), s.token) != 1 {
		writeResponse(conn, Response{
			OK:      false,
			Error:   "invalid IPC bearer token",
			Code:    "security_error",
			DOMName: "SecurityError",
		})
		return
	}

	if policyErr := policy.VerifyMethodOrigin(req.Method, req.URL, s.hubOrigin); policyErr != nil {
		writeResponse(conn, Response{
			OK:      false,
			Error:   policyErr.Error(),
			Code:    "security_error",
			DOMName: "SecurityError",
		})
		return
	}

	res, err := s.handler(req.Method, req.URL, req.Params)
	if err != nil {
		code := "not_allowed"
		domName := "NotAllowedError"
		if errors.Is(err, policy.ErrSecurity) {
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

// Client is used by mixtape-desktop-ui to issue authenticated RPC calls to the resident daemon.
type Client struct {
	socketPath string
	token      []byte
	hubOrigin  string
}

// String formats Client with its ephemeral bearer token redacted.
func (c Client) String() string {
	return fmt.Sprintf("{socketPath:%s token:[REDACTED] hubOrigin:%s}", c.socketPath, c.hubOrigin)
}

// GoString formats Client for %#v with its ephemeral bearer token redacted.
func (c Client) GoString() string {
	return fmt.Sprintf("ipc.Client{socketPath:%q, token:\"[REDACTED]\", hubOrigin:%q}", c.socketPath, c.hubOrigin)
}

// NewClient constructs an IPC client from the child's inherited Bootstrap config.
func NewClient(cfg Bootstrap) *Client {
	return &Client{
		socketPath: cfg.IPCSocket,
		token:      []byte(cfg.Token),
		hubOrigin:  cfg.HubOrigin,
	}
}

// Close zeros the ephemeral bearer token held by the client.
func (c *Client) Close() {
	if c != nil {
		clear(c.token)
		c.token = nil
	}
}

// Call enforces policy.VerifyMethodOrigin locally first (defense-in-depth), then sends
// an authenticated request to the resident daemon over the private Unix socket.
func (c *Client) Call(method, nativePageURL string, params json.RawMessage) (Response, error) {
	if err := policy.VerifyMethodOrigin(method, nativePageURL, c.hubOrigin); err != nil {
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
	req := Request{
		Token:  string(c.token),
		Method: method,
		URL:    pageURL,
		Params: params,
	}
	wire, err := json.Marshal(req)
	if err != nil {
		return Response{}, fmt.Errorf("marshal IPC request: %w", err)
	}
	defer clear(wire)
	wire = append(wire, '\n')
	if len(wire) > MaxMessageBytes {
		return Response{}, errors.New("IPC request exceeds 64 KiB cap")
	}

	ctx, cancel := context.WithTimeout(context.Background(), rpcTimeout)
	defer cancel()
	d := net.Dialer{Timeout: rpcTimeout}
	conn, err := d.DialContext(ctx, "unix", c.socketPath)
	if err != nil {
		return Response{}, fmt.Errorf("dial daemon IPC: %w", err)
	}
	defer closeQuiet(conn)
	if deadlineErr := conn.SetDeadline(time.Now().Add(rpcTimeout)); deadlineErr != nil {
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
		return resp, errors.New(resp.Error)
	}
	return resp, nil
}
