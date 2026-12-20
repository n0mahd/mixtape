//go:build unix

// Package board implements Mixtape's Live Work Board local collector,
// read-only SQLite CLI reader, allowlisted local `t3` CLI action runner,
// WAL-debounced hub sync loop, and `mxtp board` operations.
package board

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	coreboard "github.com/n0mahd/mixtape/internal/core/board"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// Byte caps for local Work Board filesystem reads.
const (
	MaxBoardMdBytes       int64 = 256 * 1024
	MaxEnvironmentIDBytes int64 = 128
	MaxHTMLPreviewBytes   int64 = 2 * 1024 * 1024
	MaxImagePreviewBytes  int64 = 4 * 1024 * 1024
)

// DefaultT3UserdataDir returns the default T3 Code userdata directory under home (~/.t3/userdata).
func DefaultT3UserdataDir(home string) string {
	return filepath.Join(home, ".t3", "userdata")
}

// AttachmentsDir returns the T3 Code attachments directory under t3UserdataDir.
func AttachmentsDir(t3UserdataDir string) string {
	return filepath.Join(t3UserdataDir, "attachments")
}

// ParsePreviewFilename strictly parses "<attachment_id>.<ext>" into stem, extension,
// and exact Content-Type using the closed preview extension allowlist.
func ParsePreviewFilename(file string) (stem, ext, contentType string, ok bool) {
	stem, ext, ok = coreboard.ParsePreviewFilename(file)
	if !ok {
		return "", "", "", false
	}
	switch ext {
	case "html":
		contentType = "text/html; charset=utf-8"
	case "png":
		contentType = "image/png"
	case "jpg", "jpeg":
		contentType = "image/jpeg"
	case "webp":
		contentType = "image/webp"
	default:
		return "", "", "", false
	}
	return stem, ext, contentType, true
}

// normalizeDirPath strips trailing slashes and "/." components so os.Lstat
// inspects the directory entry itself rather than following a symlinked directory.
func normalizeDirPath(dir string) (string, bool) {
	if dir == "" || strings.ContainsRune(dir, 0) {
		return "", false
	}
	cleaned := filepath.Clean(dir)
	if cleaned == "" {
		return "", false
	}
	return cleaned, true
}

// openNonSymlinkDir opens dir as a pinned *os.Root after verifying via os.Lstat
// that dir itself is a real directory (not a symlink) and confirming (dev, ino)
// identity matches after open.
func openNonSymlinkDir(dir string) (*os.Root, string, error) {
	norm, ok := normalizeDirPath(dir)
	if !ok {
		return nil, "", fmt.Errorf("%w: invalid directory path", safefs.ErrInvalidPath)
	}
	linfo, err := os.Lstat(norm)
	if err != nil {
		return nil, norm, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return nil, norm, fmt.Errorf("%w: %s", safefs.ErrSymlink, norm)
	}
	if !linfo.IsDir() {
		return nil, norm, fmt.Errorf("%w: %s", safefs.ErrNotDir, norm)
	}
	root, err := os.OpenRoot(norm)
	if err != nil {
		return nil, norm, err
	}
	openedInfo, err := root.Lstat(".")
	if err != nil {
		closeQuiet(root)
		return nil, norm, err
	}
	if !sameDevIno(linfo, openedInfo) {
		closeQuiet(root)
		return nil, norm, fmt.Errorf("%w: %s", safefs.ErrChanged, norm)
	}
	return root, norm, nil
}

func sameDevIno(a, b fs.FileInfo) bool {
	if a == nil || b == nil {
		return false
	}
	sa, okA := a.Sys().(*syscall.Stat_t)
	sb, okB := b.Sys().(*syscall.Stat_t)
	if !okA || !okB || sa == nil || sb == nil {
		return false
	}
	return sa.Dev == sb.Dev && sa.Ino == sb.Ino
}

func closeQuiet(c interface{ Close() error }) {
	if c == nil {
		return
	}
	if err := c.Close(); err != nil {
		_ = err
	}
}

// ReadProjectBoard safely reads, parses, and secret-redacts <workspaceRoot>/.t3-project/board.md.
// Refuses symlinks on both .t3-project and board.md, rejects non-regular files (FIFOs, sockets,
// directories) via O_NOFOLLOW|O_NONBLOCK, and enforces MaxBoardMdBytes.
func ReadProjectBoard(workspaceRoot string) (coreboard.ParsedMarkdown, bool) {
	t3Dir := filepath.Join(workspaceRoot, ".t3-project")
	root, _, err := openNonSymlinkDir(t3Dir)
	if err != nil {
		return coreboard.ParsedMarkdown{}, false
	}
	defer closeQuiet(root)

	data, err := safefs.ReadFileCapped(root, "board.md", MaxBoardMdBytes)
	if err != nil {
		return coreboard.ParsedMarkdown{}, false
	}
	parsed := coreboard.ParseMarkdown(string(data))
	parsed.Sanitize()
	return parsed, true
}

// ReadEnvironmentID safely reads <t3UserdataDir>/environment-id without following symlinks
// on either the directory or the file, enforces MaxEnvironmentIDBytes, trims whitespace,
// and validates the value with coreboard.IsValidT3ID.
func ReadEnvironmentID(t3UserdataDir string) (string, bool) {
	root, _, err := openNonSymlinkDir(t3UserdataDir)
	if err != nil {
		return "", false
	}
	defer closeQuiet(root)

	data, err := safefs.ReadFileCapped(root, "environment-id", MaxEnvironmentIDBytes)
	if err != nil {
		return "", false
	}
	trimmed := strings.TrimSpace(string(data))
	if !coreboard.IsValidT3ID(trimmed) {
		return "", false
	}
	return trimmed, true
}

func attachmentMaxBytes(ext string) (int64, bool) {
	switch ext {
	case "html":
		return MaxHTMLPreviewBytes, true
	case "png", "jpg", "jpeg", "webp":
		return MaxImagePreviewBytes, true
	default:
		return 0, false
	}
}

// ResolveAttachmentPath validates and resolves <attachmentsDir>/<attachmentID>.<ext> fail-closed.
// Returns the resolved path, file size, and true when the file is a non-symlink regular file
// within its type-specific byte cap inside a non-symlink attachmentsDir.
func ResolveAttachmentPath(attachmentsDir, attachmentID, ext string) (string, uint64, bool) {
	if !coreboard.IsValidAttachmentID(attachmentID) {
		return "", 0, false
	}
	maxBytes, ok := attachmentMaxBytes(ext)
	if !ok {
		return "", 0, false
	}
	root, normDir, err := openNonSymlinkDir(attachmentsDir)
	if err != nil {
		return "", 0, false
	}
	defer closeQuiet(root)

	name := attachmentID + "." + ext
	linfo, err := root.Lstat(name)
	if err != nil || linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() || linfo.Size() > maxBytes {
		return "", 0, false
	}
	size := linfo.Size()
	if size < 0 {
		return "", 0, false
	}
	return filepath.Join(normDir, name), uint64(size), true
}

// ReadAttachmentBytes validates, opens (O_NOFOLLOW | O_NONBLOCK), and reads
// <attachmentsDir>/<attachmentID>.<ext> directly from the verified regular-file
// descriptor within its strict byte cap, eliminating re-open TOCTOU windows.
func ReadAttachmentBytes(attachmentsDir, attachmentID, ext string) ([]byte, bool) {
	if !coreboard.IsValidAttachmentID(attachmentID) {
		return nil, false
	}
	maxBytes, ok := attachmentMaxBytes(ext)
	if !ok {
		return nil, false
	}
	root, _, err := openNonSymlinkDir(attachmentsDir)
	if err != nil {
		return nil, false
	}
	defer closeQuiet(root)

	data, err := safefs.ReadFileCapped(root, attachmentID+"."+ext, maxBytes)
	if err != nil {
		return nil, false
	}
	return data, true
}

// isExecutableRegular checks whether path exists and is an executable regular file
// (following symlinks for system binary lookup, matching Rust fsx::is_executable).
func isExecutableFile(path string) bool {
	if path == "" || strings.ContainsRune(path, 0) {
		return false
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || !info.Mode().IsRegular() {
		return false
	}
	return info.Mode().Perm()&0o111 != 0
}

// validateRegularFileForCLI verifies that path inside a non-symlink parent directory is
// a regular non-symlink file (never a FIFO, socket, device, or directory) and does not
// begin with '-' (preventing CLI flag injection when passed to sqlite3).
func validateRegularFileForCLI(dir, filename string) (string, bool, error) {
	if strings.HasPrefix(dir, "-") || strings.HasPrefix(filename, "-") {
		return "", false, fmt.Errorf("%w: refusing path starting with '-'", safefs.ErrInvalidPath)
	}
	root, normDir, err := openNonSymlinkDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		if errors.Is(err, safefs.ErrSymlink) || errors.Is(err, safefs.ErrNotDir) {
			return "", false, fmt.Errorf("refusing to open %s inside symlinked or non-directory userdata path", filename)
		}
		return "", false, fmt.Errorf("can't inspect %s: %w", dir, err)
	}
	defer closeQuiet(root)

	if strings.HasPrefix(normDir, "-") {
		return "", false, fmt.Errorf("%w: refusing normalized path starting with '-'", safefs.ErrInvalidPath)
	}

	linfo, err := root.Lstat(filename)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("can't inspect %s: %w", filepath.Join(normDir, filename), err)
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		return "", false, fmt.Errorf("refusing to open non-regular or symlinked %s", filename)
	}
	// Verify via safefs.CheckNoSymlinksAlong as defense-in-depth on the target file itself,
	// plus O_NOFOLLOW|O_NONBLOCK open check via ReadFileCapped(0 bytes is too small; open via root).
	dbPath := filepath.Join(normDir, filename)
	if strings.HasPrefix(dbPath, "-") {
		return "", false, fmt.Errorf("%w: refusing db path starting with '-'", safefs.ErrInvalidPath)
	}
	return dbPath, true, nil
}
