//go:build unix

package git_test

import (
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/git"
)

func TestWithRoutineSyncTrailer(t *testing.T) {
	got := git.WithRoutineSyncTrailer("Backup routines", "t3", "dev-box")
	want := "Backup routines\n\nMixtape-Change: routine-sync\nMixtape-Source: t3\nMixtape-Machine: dev-box"
	if got != want {
		t.Fatalf("WithRoutineSyncTrailer = %q, want %q", got, want)
	}

	// Sanitization strips control chars and non-slug runes from source.
	sanitized := git.WithRoutineSyncTrailer("Backup routines\n\n", "  t3\x00\n-src!@# ", "  box\n\t1  ")
	wantSanitized := "Backup routines\n\nMixtape-Change: routine-sync\nMixtape-Source: t3-src\nMixtape-Machine: box1"
	if sanitized != wantSanitized {
		t.Fatalf("sanitized = %q, want %q", sanitized, wantSanitized)
	}

	// Empty sanitized source/machine omit optional trailer lines.
	bare := git.WithRoutineSyncTrailer("Backup routines", "\x00UPPER!@#", "\n\r\t")
	if bare != "Backup routines\n\nMixtape-Change: routine-sync" {
		t.Fatalf("bare = %q", bare)
	}

	// Length cap at 64 runes.
	capped := git.WithRoutineSyncTrailer("Sync", strings.Repeat("a", 80), strings.Repeat("b", 80))
	wantCapped := "Sync\n\nMixtape-Change: routine-sync\nMixtape-Source: " + strings.Repeat("a", 64) + "\nMixtape-Machine: " + strings.Repeat("b", 64)
	if capped != wantCapped {
		t.Fatalf("capped = %q, want %q", capped, wantCapped)
	}

	// Idempotent if a Mixtape-Change trailer is already present.
	if again := git.WithRoutineSyncTrailer(got, "manual", "other"); again != got {
		t.Fatalf("not idempotent: %q", again)
	}
}
