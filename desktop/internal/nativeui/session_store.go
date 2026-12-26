package nativeui

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/n0mahd/mixtape/desktop/internal/policy"
	"github.com/n0mahd/mixtape/internal/safefs"
)

const (
	httpsSessionCookieName    = "__Host-mixtape"
	loopbackSessionCookieName = "mixtape"
	maxSessionFileSize        = 16 * 1024
)

// sessionCookieNameForOrigin returns the exact session cookie name for hubOrigin:
//   - "__Host-mixtape" for https:// origins
//   - "mixtape" strictly for loopback http:// origins (127.0.0.1, [::1], localhost)
//   - ("", false) for non-loopback http:// or invalid origins (cookies refused)
func sessionCookieNameForOrigin(hubOrigin string) (string, bool) {
	canon, ok := policy.ParseOriginString(hubOrigin)
	if !ok {
		return "", false
	}
	u, err := url.Parse(canon)
	if err != nil {
		return "", false
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return httpsSessionCookieName, true
	case "http":
		host := strings.ToLower(strings.TrimSpace(u.Hostname()))
		if host == "127.0.0.1" || host == "::1" || host == "localhost" {
			return loopbackSessionCookieName, true
		}
		return "", false
	default:
		return "", false
	}
}

// SessionStore persists the paired Hub's __Host-mixtape session cookie in a
// 0700 directory / 0600 regular file using symlink-refusing safefs I/O.
// Cookie bytes are always handled in mutable []byte buffers and wiped on exit.
type SessionStore struct {
	dir  string
	path string
}

// NewSessionStore returns a SessionStore storing session.json inside dir
// (or <home>/.local/state/mixtape-desktop when dir is empty).
func NewSessionStore(dir, home string) (*SessionStore, error) {
	base := strings.TrimSpace(dir)
	if base == "" {
		if strings.TrimSpace(home) == "" {
			return nil, errors.New("nativeui: session store requires dir or home")
		}
		base = filepath.Join(filepath.Clean(home), ".local", "state", "mixtape-desktop")
	} else {
		base = filepath.Clean(base)
	}
	return &SessionStore{
		dir:  base,
		path: filepath.Join(base, "session.json"),
	}, nil
}

// String redacts session store details.
func (s *SessionStore) String() string { return "nativeui.SessionStore(<redacted>)" }

// GoString redacts session store details.
func (s *SessionStore) GoString() string { return "nativeui.SessionStore(<redacted>)" }

func (s *SessionStore) ensurePrivateDir() error {
	if s == nil || s.dir == "" {
		return errors.New("nativeui: nil session store")
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return fmt.Errorf("create session dir: %w", err)
	}
	if err := safefs.CheckNoSymlinksAlong(s.dir); err != nil {
		return fmt.Errorf("unsafe session dir: %w", err)
	}
	info, err := os.Lstat(s.dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("session path %s is not a regular directory", s.dir)
	}
	if info.Mode().Perm() != 0o700 {
		if chErr := os.Chmod(s.dir, 0o700); chErr != nil { // #nosec G302 -- 0700 private state dir
			return chErr
		}
	}
	return nil
}

// Load returns a freshly allocated []byte containing the persisted session cookie
// value for hubOrigin, or (nil, nil) if none exists or the stored origin differs.
// Callers must wipe the returned slice with clear(...) when done.
func (s *SessionStore) Load(hubOrigin string) ([]byte, error) {
	if s == nil || s.path == "" {
		return nil, nil
	}
	wantOrigin, ok := policy.ParseOriginString(hubOrigin)
	if !ok {
		return nil, nil
	}
	if _, allowed := sessionCookieNameForOrigin(wantOrigin); !allowed {
		return nil, nil
	}
	if err := safefs.CheckNoSymlinksAlong(s.dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	raw, err := safefs.ReadBoundedRegular(s.path, maxSessionFileSize)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer clear(raw)

	var rec struct {
		HubOrigin string          `json:"hub_origin"`
		Cookie    json.RawMessage `json:"cookie"`
	}
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, nil
	}
	defer clear(rec.Cookie)

	gotOrigin, ok := policy.ParseOriginString(rec.HubOrigin)
	if !ok || gotOrigin != wantOrigin {
		return nil, nil
	}
	cookieVal, err := decodeJSONStringBytes(rec.Cookie)
	if err != nil || len(cookieVal) == 0 {
		clear(cookieVal)
		return nil, nil
	}
	if !isSafeCookieBytes(cookieVal) {
		clear(cookieVal)
		return nil, nil
	}
	return cookieVal, nil
}

// Save atomically persists cookieVal bound to hubOrigin with mode 0600 inside a 0700 dir.
func (s *SessionStore) Save(hubOrigin string, cookieVal []byte) error {
	if s == nil {
		return errors.New("nativeui: nil session store")
	}
	canonOrigin, ok := policy.ParseOriginString(hubOrigin)
	if !ok {
		return errors.New("nativeui: invalid hub origin for session save")
	}
	if _, allowed := sessionCookieNameForOrigin(canonOrigin); !allowed {
		return errors.New("nativeui: refusing to persist session cookie for non-loopback HTTP origin")
	}
	trimmed := bytes.TrimSpace(cookieVal)
	if len(trimmed) == 0 || !isSafeCookieBytes(trimmed) {
		return errors.New("nativeui: invalid session cookie value")
	}
	if err := s.ensurePrivateDir(); err != nil {
		return err
	}
	buf := encodeSessionJSONBytes(canonOrigin, trimmed)
	defer clear(buf)
	return safefs.WriteAtomicPath(s.path, buf, 0o600)
}

// Clear removes any persisted session file cleanly without following symlinks.
func (s *SessionStore) Clear() error {
	if s == nil || s.path == "" {
		return nil
	}
	if err := safefs.CheckNoSymlinksAlong(s.dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	info, err := os.Lstat(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%w: %s", safefs.ErrSymlink, s.path)
	}
	return os.Remove(s.path)
}

func isSafeCookieBytes(b []byte) bool {
	if len(b) == 0 || len(b) > 4096 {
		return false
	}
	for _, c := range b {
		if c <= 0x20 || c >= 0x7f || c == ';' || c == '"' || c == '\\' {
			return false
		}
	}
	return true
}

func encodeSessionJSONBytes(origin string, cookie []byte) []byte {
	originJSON, _ := json.Marshal(origin)
	// cookie is verified ASCII safe (no quotes, backslashes, or control bytes).
	out := make([]byte, 0, len(originJSON)+len(cookie)+36)
	out = append(out, `{"hub_origin":`...)
	out = append(out, originJSON...)
	out = append(out, `,"cookie":"`...)
	out = append(out, cookie...)
	out = append(out, "\"}\n"...)
	return out
}

// decodeJSONStringBytes decodes a JSON string token into a mutable []byte without
// allocating an immutable Go string for the secret value.
func decodeJSONStringBytes(raw json.RawMessage) ([]byte, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) < 2 || trimmed[0] != '"' || trimmed[len(trimmed)-1] != '"' {
		return nil, errors.New("expected JSON string")
	}
	inner := trimmed[1 : len(trimmed)-1]
	out := make([]byte, 0, len(inner))
	for i := 0; i < len(inner); i++ {
		if inner[i] != '\\' {
			out = append(out, inner[i])
			continue
		}
		i++
		if i >= len(inner) {
			clear(out)
			return nil, errors.New("unterminated escape")
		}
		switch inner[i] {
		case '"', '\\', '/':
			out = append(out, inner[i])
		case 'b':
			out = append(out, '\b')
		case 'f':
			out = append(out, '\f')
		case 'n':
			out = append(out, '\n')
		case 'r':
			out = append(out, '\r')
		case 't':
			out = append(out, '\t')
		default:
			clear(out)
			return nil, errors.New("unsupported escape in session cookie")
		}
	}
	return out, nil
}
