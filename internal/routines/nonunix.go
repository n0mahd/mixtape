//go:build !unix

// Package routines provides Mixtape's I/O adapters for scheduled tasks and routines.
package routines

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	coreroutines "github.com/n0mahd/mixtape/internal/core/routines"
)

// DefaultSQLiteTimeout is the default wall-clock timeout for one sqlite3 query.
const DefaultSQLiteTimeout = 5 * time.Second

// T3CollectOptions configures one read-only T3 Code scheduled_tasks collection pass.
type T3CollectOptions struct {
	UserdataDir string
	Machine     string
	SQLite3Bin  string
	Timeout     time.Duration
	Now         func() time.Time
}

// DefaultT3UserdataDir returns the default T3 Code userdata directory under home.
func DefaultT3UserdataDir(home string) string {
	return filepath.Join(home, ".t3", "userdata")
}

// CollectT3Routines is unsupported on non-Unix platforms.
func CollectT3Routines(_ context.Context, _ T3CollectOptions) (coreroutines.RemoteSnapshot, error) {
	return coreroutines.RemoteSnapshot{}, errors.New("t3 routines collector is only supported on Unix platforms")
}
