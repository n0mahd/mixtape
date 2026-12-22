package agents

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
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
//   - Bounded file count (MaxFilesPerWorkspace), per-file byte limit (MaxFileBytes),
//     NUL-byte/UTF-8 checks, and total uncompressed byte cap (MaxBundleBytes).
//   - Safe relative path validation plus case-folding and file-vs-directory
//     collision detection (with manifest.json reserved case-insensitively).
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
	return writePortableBundlePlanZip(w, plan)
}

func writePortableBundlePlanZip(
	w io.Writer,
	plan coreagents.PortableBundlePlan,
) (coreagents.PortableBundleManifest, error) {
	if w == nil {
		return coreagents.PortableBundleManifest{}, errors.New("bundle zip writer is nil")
	}
	if len(plan.Files) > coreagents.MaxFilesPerWorkspace {
		return coreagents.PortableBundleManifest{}, fmt.Errorf("refused bundle export: %d files exceeds maximum of %d", len(plan.Files), coreagents.MaxFilesPerWorkspace)
	}

	manifestBytes, err := json.MarshalIndent(plan.Manifest, "", "  ")
	if err != nil {
		return coreagents.PortableBundleManifest{}, fmt.Errorf("encode bundle manifest: %w", err)
	}
	manifestText := string(manifestBytes) + "\n"
	if len(manifestText) > coreagents.MaxFileBytes {
		return coreagents.PortableBundleManifest{}, fmt.Errorf("refused bundle export: manifest.json exceeds %d bytes", coreagents.MaxFileBytes)
	}
	if !utf8.ValidString(manifestText) || strings.ContainsRune(manifestText, 0) {
		return coreagents.PortableBundleManifest{}, errors.New("refused bundle export: manifest.json is not valid NUL-free UTF-8")
	}
	if line, hasSecret := secret.FirstLine(manifestText); hasSecret {
		return coreagents.PortableBundleManifest{}, fmt.Errorf("refused bundle export: manifest.json line %d looks like a secret", line)
	}

	// Independently verify every file entry before writing any zip bytes.
	totalBytes := int64(len(manifestText))
	if totalBytes > coreagents.MaxBundleBytes {
		return coreagents.PortableBundleManifest{}, fmt.Errorf("refused bundle export: uncompressed size exceeds %d bytes", coreagents.MaxBundleBytes)
	}
	folded := map[string]string{strings.ToLower(PortableBundleManifestFile): PortableBundleManifestFile}
	dirs := make(map[string]string)

	for _, f := range plan.Files {
		if err := coreagents.ValidateRemoteRelPath(f.RelPath); err != nil {
			return coreagents.PortableBundleManifest{}, fmt.Errorf("refused unsafe bundle path %q: %w", f.RelPath, err)
		}
		if len(f.Content) > coreagents.MaxFileBytes {
			return coreagents.PortableBundleManifest{}, fmt.Errorf("refused oversized bundle file %q (exceeds %d bytes)", f.RelPath, coreagents.MaxFileBytes)
		}
		if !utf8.ValidString(f.Content) {
			return coreagents.PortableBundleManifest{}, fmt.Errorf("refused non-UTF-8 bundle file %q", f.RelPath)
		}
		if strings.ContainsRune(f.Content, 0) {
			return coreagents.PortableBundleManifest{}, fmt.Errorf("refused NUL-containing bundle file %q", f.RelPath)
		}
		lower := strings.ToLower(f.RelPath)
		if other, dup := folded[lower]; dup {
			return coreagents.PortableBundleManifest{}, fmt.Errorf("refused colliding bundle paths %q and %q", f.RelPath, other)
		}
		if dir, col := dirs[lower]; col {
			return coreagents.PortableBundleManifest{}, fmt.Errorf("refused bundle path %q colliding with directory %q", f.RelPath, dir)
		}
		for i := range len(f.RelPath) {
			if f.RelPath[i] != '/' {
				continue
			}
			dir := f.RelPath[:i]
			dirKey := strings.ToLower(dir)
			if file, col := folded[dirKey]; col {
				return coreagents.PortableBundleManifest{}, fmt.Errorf("refused bundle directory %q colliding with file %q", dir, file)
			}
			if existing, col := dirs[dirKey]; col && existing != dir {
				return coreagents.PortableBundleManifest{}, fmt.Errorf("refused colliding bundle directories %q and %q", dir, existing)
			}
		}
		for i := range len(f.RelPath) {
			if f.RelPath[i] != '/' {
				continue
			}
			dir := f.RelPath[:i]
			dirKey := strings.ToLower(dir)
			if _, exists := dirs[dirKey]; !exists {
				dirs[dirKey] = dir
			}
		}
		folded[lower] = f.RelPath

		if line, hasSecret := secret.FirstLine(f.Content); hasSecret {
			return coreagents.PortableBundleManifest{}, fmt.Errorf("refused bundle entry %q: line %d looks like a secret", f.RelPath, line)
		}
		totalBytes += int64(len(f.Content))
		if totalBytes > coreagents.MaxBundleBytes {
			return coreagents.PortableBundleManifest{}, fmt.Errorf("refused bundle export: uncompressed size exceeds %d bytes", coreagents.MaxBundleBytes)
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
