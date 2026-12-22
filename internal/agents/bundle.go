package agents

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
	"unicode/utf8"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/secret"
)

// portableBundleEpoch is the fixed UTC timestamp stamped on every entry of a
// portable bundle zip so exports are byte-for-byte deterministic.
var portableBundleEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// PortableBundleManifestFile is the top-level JSON manifest path inside a portable zip bundle.
const PortableBundleManifestFile = "manifest.json"

// WritePortableBundleZip streams a deterministic, secret-free portable `.zip`
// archive of ws (covering cats) to w using stdlib archive/zip.
//
// Invariants enforced:
//   - Fixed UTC timestamps (portableBundleEpoch) and sorted entry order for
//     byte-for-byte reproducibility.
//   - Strict regular non-executable 0644 file permissions on every zip entry.
//   - Safe relative path validation (no absolute paths, traversal, or backslashes).
//   - Independent secret.FirstLine check before writing EVERY zip entry
//     (including manifest.json).
func WritePortableBundleZip(
	w io.Writer,
	ws coreagents.WorkspaceView,
	cats coreagents.MigrationCategories,
) (coreagents.PortableBundleManifest, error) {
	if w == nil {
		return coreagents.PortableBundleManifest{}, errors.New("bundle zip writer is nil")
	}

	plan, err := coreagents.PlanPortableBundle(ws, cats)
	if err != nil {
		return coreagents.PortableBundleManifest{}, err
	}

	manifestBytes, err := json.MarshalIndent(plan.Manifest, "", "  ")
	if err != nil {
		return coreagents.PortableBundleManifest{}, fmt.Errorf("encode bundle manifest: %w", err)
	}
	manifestText := string(manifestBytes) + "\n"
	if line, hasSecret := secret.FirstLine(manifestText); hasSecret {
		return coreagents.PortableBundleManifest{}, fmt.Errorf("refused bundle export: manifest.json line %d looks like a secret", line)
	}

	// Independently verify every file entry before writing any zip bytes.
	seen := map[string]struct{}{PortableBundleManifestFile: {}}
	for _, f := range plan.Files {
		if err := coreagents.ValidateRemoteRelPath(f.RelPath); err != nil {
			return coreagents.PortableBundleManifest{}, fmt.Errorf("refused unsafe bundle path %q: %w", f.RelPath, err)
		}
		if _, dup := seen[f.RelPath]; dup {
			return coreagents.PortableBundleManifest{}, fmt.Errorf("refused duplicate bundle path %q", f.RelPath)
		}
		seen[f.RelPath] = struct{}{}
		if !utf8.ValidString(f.Content) {
			return coreagents.PortableBundleManifest{}, fmt.Errorf("refused non-UTF-8 bundle file %q", f.RelPath)
		}
		if line, hasSecret := secret.FirstLine(f.Content); hasSecret {
			return coreagents.PortableBundleManifest{}, fmt.Errorf("refused bundle entry %q: line %d looks like a secret", f.RelPath, line)
		}
	}

	zw := zip.NewWriter(w)
	writeEntry := func(relPath, content string) error {
		hdr := &zip.FileHeader{
			Name:     relPath,
			Method:   zip.Deflate,
			Modified: portableBundleEpoch,
		}
		hdr.SetMode(0o644)
		ew, createErr := zw.CreateHeader(hdr)
		if createErr != nil {
			return fmt.Errorf("create zip entry %q: %w", relPath, createErr)
		}
		if _, wErr := io.WriteString(ew, content); wErr != nil {
			return fmt.Errorf("write zip entry %q: %w", relPath, wErr)
		}
		return nil
	}

	if err := writeEntry(PortableBundleManifestFile, manifestText); err != nil {
		closeQuiet(zw)
		return coreagents.PortableBundleManifest{}, err
	}
	for _, f := range plan.Files {
		if err := writeEntry(f.RelPath, f.Content); err != nil {
			closeQuiet(zw)
			return coreagents.PortableBundleManifest{}, err
		}
	}

	if err := zw.Close(); err != nil {
		return coreagents.PortableBundleManifest{}, fmt.Errorf("finalize bundle zip: %w", err)
	}
	return plan.Manifest, nil
}
