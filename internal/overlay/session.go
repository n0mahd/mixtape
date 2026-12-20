//go:build unix

package overlay

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/n0mahd/mixtape/internal/crypto"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// Overlay session discovery constants matching crates/mixtape-client/src/t3_overlay/session.rs.
const (
	SessionVersion  uint32 = 1
	SessionFileName        = "overlay-session.json"
	maxSessionBytes int64  = 16 * 1024
)

// Session holds the parsed local overlay session discovery metadata.
// Token is wrapped in SecretToken so formatting or accidental JSON marshaling redacts/refuses it.
type Session struct {
	Version uint32
	Port    uint16
	BaseURL string
	Token   SecretToken
	PID     uint32
}

// String implements fmt.Stringer and redacts Token.
func (s Session) String() string {
	return fmt.Sprintf("Session{version:%d port:%d baseUrl:%q token:<redacted> pid:%d}",
		s.Version, s.Port, s.BaseURL, s.PID)
}

// GoString implements fmt.GoStringer and redacts Token.
func (s Session) GoString() string {
	return s.String()
}

// MarshalJSON refuses accidental JSON marshaling of Session (disk serialization uses sessionDiskJSON).
func (s Session) MarshalJSON() ([]byte, error) {
	return nil, crypto.ErrSecretSerialization
}

// MarshalText refuses accidental text marshaling of Session.
func (s Session) MarshalText() ([]byte, error) {
	return nil, crypto.ErrSecretSerialization
}

type sessionDiskJSON struct {
	Version uint32 `json:"version"`
	Port    uint16 `json:"port"`
	BaseURL string `json:"baseUrl"`
	Token   string `json:"token"`
	PID     uint32 `json:"pid"`
}

// SessionPath returns <state_dir>/run/overlay-session.json for paths.
func SessionPath(paths Paths) string {
	return filepath.Join(paths.StateDir(), "run", SessionFileName)
}

// ReadSession reads and validates <state_dir>/run/overlay-session.json without following symlinks.
func ReadSession(paths Paths) (Session, error) {
	path := SessionPath(paths)
	if err := safefs.CheckNoSymlinksAlong(path); err != nil {
		return Session{}, fmt.Errorf("refusing to read %s: %w", path, err)
	}
	data, err := safefs.ReadBoundedRegular(path, maxSessionBytes)
	if err != nil {
		return Session{}, fmt.Errorf("couldn't read %s: %w", path, err)
	}
	defer clear(data)

	var disk sessionDiskJSON
	if err := json.Unmarshal(data, &disk); err != nil {
		return Session{}, fmt.Errorf("%s isn't valid overlay session JSON: %w", path, err)
	}
	return Session{
		Version: disk.Version,
		Port:    disk.Port,
		BaseURL: disk.BaseURL,
		Token:   NewSecretToken(disk.Token),
		PID:     disk.PID,
	}, nil
}

// SessionGuard owns a published 0600 overlay-session.json file and removes it on Cleanup
// ONLY when the file on disk still matches this process's pid and constant-time token.
type SessionGuard struct {
	path   string
	token  SecretToken
	pid    uint32
	active bool
}

// String implements fmt.Stringer and redacts the session token.
func (g SessionGuard) String() string {
	return fmt.Sprintf("SessionGuard{path:%q token:<redacted> pid:%d active:%t}", g.path, g.pid, g.active)
}

// GoString implements fmt.GoStringer and redacts the session token.
func (g SessionGuard) GoString() string {
	return g.String()
}

// PublishSession atomically writes <state_dir>/run/overlay-session.json (mode 0600 in a
// 0700 symlink-refused run/ directory) for the current process.
func PublishSession(paths Paths, port uint16, token SecretToken) (*SessionGuard, error) {
	pid := os.Getpid()
	if pid < 0 {
		pid = 0
	}
	return PublishSessionWithPID(paths, port, token, uint32(pid))
}

// PublishSessionWithPID writes overlay-session.json with an explicit pid (useful for tests).
func PublishSessionWithPID(paths Paths, port uint16, token SecretToken, pid uint32) (*SessionGuard, error) {
	path := SessionPath(paths)
	runDir := filepath.Dir(path)

	if err := safefs.CheckNoSymlinksAlong(path); err != nil {
		return nil, fmt.Errorf("refusing to write %s: %w", path, err)
	}
	if err := ensurePrivateDir(runDir, 0o700); err != nil {
		return nil, fmt.Errorf("couldn't secure %s: %w", runDir, err)
	}
	if err := safefs.CheckNoSymlinksAlong(path); err != nil {
		return nil, fmt.Errorf("refusing to write %s: %w", path, err)
	}

	disk := sessionDiskJSON{
		Version: SessionVersion,
		Port:    port,
		BaseURL: fmt.Sprintf("http://127.0.0.1:%d/__mixtape__/api", port),
		Token:   token.Expose(),
		PID:     pid,
	}
	raw, err := json.MarshalIndent(disk, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("couldn't encode overlay session JSON: %w", err)
	}
	raw = append(raw, '\n')
	defer clear(raw)

	if err := safefs.WriteAtomicPath(path, raw, 0o600); err != nil {
		return nil, fmt.Errorf("couldn't write %s: %w", path, err)
	}
	return &SessionGuard{
		path:   path,
		token:  NewSecretToken(token.Expose()),
		pid:    pid,
		active: true,
	}, nil
}

// Path returns the published overlay-session.json path.
func (g *SessionGuard) Path() string {
	if g == nil {
		return ""
	}
	return g.path
}

// Cleanup removes overlay-session.json ONLY if it is still a non-symlink regular file
// matching this guard's exact pid and constant-time token. Returns true if removed.
func (g *SessionGuard) Cleanup() bool {
	if g == nil || !g.active {
		return false
	}
	g.active = false
	defer g.token.Zero()

	if err := safefs.CheckNoSymlinksAlong(g.path); err != nil {
		return false
	}
	data, err := safefs.ReadBoundedRegular(g.path, maxSessionBytes)
	if err != nil {
		return false
	}
	defer clear(data)

	var current sessionDiskJSON
	if err := json.Unmarshal(data, &current); err != nil {
		return false
	}
	if current.PID != g.pid || !sameSecret([]byte(current.Token), g.token.Bytes()) {
		return false
	}
	// Re-check symlinks right before unlink.
	if err := safefs.CheckNoSymlinksAlong(g.path); err != nil {
		return false
	}
	if err := os.Remove(g.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false
	}
	return true
}
