package nativeui

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/n0mahd/mixtape/internal/safefs"
)

const maxPrefsFileSize = 32 * 1024

// UserPrefs stores non-secret Desktop UI preferences persisted atomically to <stateDir>/prefs.json.
type UserPrefs struct {
	ThemeMode     string          `json:"theme_mode,omitempty"`
	DismissedTips map[string]bool `json:"dismissed_tips,omitempty"`
}

// PrefsStore loads and atomically persists non-secret UI preferences under a 0700 state directory.
type PrefsStore struct {
	dir  string
	path string
}

// NewPrefsStore creates a PrefsStore storing prefs.json in dir
// (or <home>/.local/state/mixtape-desktop when dir is empty).
func NewPrefsStore(dir, home string) (*PrefsStore, error) {
	base := strings.TrimSpace(dir)
	if base == "" {
		if strings.TrimSpace(home) == "" {
			return nil, errors.New("nativeui: prefs store requires dir or home")
		}
		base = filepath.Join(filepath.Clean(home), ".local", "state", "mixtape-desktop")
	} else {
		base = filepath.Clean(base)
	}
	return &PrefsStore{
		dir:  base,
		path: filepath.Join(base, "prefs.json"),
	}, nil
}

// Load reads persisted UI preferences, returning an empty UserPrefs if none exist.
func (p *PrefsStore) Load() (UserPrefs, error) {
	if p == nil || p.path == "" {
		return UserPrefs{}, nil
	}
	if err := safefs.CheckNoSymlinksAlong(p.dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return UserPrefs{}, nil
		}
		return UserPrefs{}, err
	}
	raw, err := safefs.ReadBoundedRegular(p.path, maxPrefsFileSize)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return UserPrefs{}, nil
		}
		return UserPrefs{}, err
	}
	var out UserPrefs
	if unmarshalErr := json.Unmarshal(raw, &out); unmarshalErr != nil {
		return UserPrefs{}, fmt.Errorf("parse prefs: %w", unmarshalErr)
	}
	if out.DismissedTips == nil {
		out.DismissedTips = make(map[string]bool)
	}
	return out, nil
}

// Save atomically writes prefs to prefs.json with mode 0600 inside a 0700 directory.
func (p *PrefsStore) Save(prefs UserPrefs) error {
	if p == nil || p.dir == "" {
		return errors.New("nativeui: nil prefs store")
	}
	if err := os.MkdirAll(p.dir, 0o700); err != nil {
		return fmt.Errorf("create prefs dir: %w", err)
	}
	if err := safefs.CheckNoSymlinksAlong(p.dir); err != nil {
		return fmt.Errorf("unsafe prefs dir: %w", err)
	}
	info, err := os.Lstat(p.dir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("prefs path %s is not a regular directory", p.dir)
	}
	if info.Mode().Perm() != 0o700 {
		if chErr := os.Chmod(p.dir, 0o700); chErr != nil { // #nosec G302 -- 0700 private state dir
			return chErr
		}
	}
	data, err := json.MarshalIndent(prefs, "", "  ")
	if err != nil {
		return fmt.Errorf("encode prefs: %w", err)
	}
	data = append(data, '\n')
	return safefs.WriteAtomicPath(p.path, data, 0o600)
}

func themeModeString(m ThemeMode) string {
	switch m {
	case ThemeLight:
		return "light"
	case ThemeDark:
		return "dark"
	case ThemeSystem:
		return "system"
	default:
		return "system"
	}
}

func parseThemeModeString(s string) (ThemeMode, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "light":
		return ThemeLight, true
	case "dark":
		return ThemeDark, true
	case "system", "auto":
		return ThemeSystem, true
	default:
		return ThemeSystem, false
	}
}
