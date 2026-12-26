//go:build unix

package updater

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	maxPAXHeaderBytes = 64 * 1024
	maxLongNameBytes  = 4096
)

type tarEntryMeta struct {
	path  string
	isDir bool
	size  int64
	mode  os.FileMode
}

type pendingTarExt struct {
	paxPath     string
	hasPAXPath  bool
	paxSize     int64
	hasPAXSize  bool
	gnuLongName string
	hasGNULong  bool
}

func (p pendingTarExt) isEmpty() bool {
	return !p.hasPAXPath && !p.hasPAXSize && !p.hasGNULong
}

func tarPad(size int64) int64 {
	rem := size % 512
	if rem == 0 {
		return 0
	}
	return 512 - rem
}

func parseOctalField(field []byte) (int64, error) {
	if len(field) > 0 && field[0]&0x80 != 0 {
		if field[0] == 0xff {
			return 0, errors.New("negative tar numeric field is not allowed")
		}
		val := uint64(field[0] & 0x7f)
		for _, b := range field[1:] {
			if val > (^uint64(0))>>8 {
				return 0, errors.New("tar numeric field overflow")
			}
			val = (val << 8) | uint64(b)
		}
		if val > (1<<63 - 1) {
			return 0, errors.New("tar numeric field overflow")
		}
		return int64(val), nil
	}
	end := bytes.IndexByte(field, 0)
	if end == -1 {
		end = len(field)
	}
	if !utf8.Valid(field[:end]) {
		return 0, errors.New("tar header contains non-UTF-8 numeric field")
	}
	s := strings.TrimSpace(string(field[:end]))
	if s == "" {
		return 0, nil
	}
	v, err := strconv.ParseInt(s, 8, 64)
	if err != nil || v < 0 {
		return 0, fmt.Errorf("invalid octal tar field %q", s)
	}
	return v, nil
}

func verifyTarChecksum(block *[512]byte) error {
	stored, err := parseOctalField(block[148:156])
	if err != nil {
		return err
	}
	var unsignedSum int64
	var signedSum int64
	for i, b := range block {
		v := b
		if i >= 148 && i < 156 {
			v = ' '
		}
		unsignedSum += int64(v)
		signedSum += int64(int8(v))
	}
	if stored != unsignedSum && stored != signedSum {
		return errors.New("invalid tar header checksum")
	}
	return nil
}

func parseCStrField(field []byte) (string, error) {
	end := bytes.IndexByte(field, 0)
	if end == -1 {
		end = len(field)
	}
	if !utf8.Valid(field[:end]) {
		return "", errors.New("tar header contains non-UTF-8 path")
	}
	return string(field[:end]), nil
}

func parsePAXRecords(data []byte, allowPath bool) (path string, hasPath bool, size int64, hasSize bool, err error) {
	offset := 0
	for offset < len(data) {
		rest := data[offset:]
		sp := bytes.IndexByte(rest, ' ')
		if sp <= 0 {
			return "", false, 0, false, errors.New("malformed PAX extended header")
		}
		recLen, parseErr := strconv.Atoi(string(rest[:sp]))
		if parseErr != nil || recLen <= sp+2 || recLen > len(rest) {
			return "", false, 0, false, errors.New("out-of-bounds PAX header record")
		}
		record := rest[sp+1 : recLen]
		if len(record) == 0 || record[len(record)-1] != '\n' {
			return "", false, 0, false, errors.New("pax header record missing newline")
		}
		body := record[:len(record)-1]
		eq := bytes.IndexByte(body, '=')
		if eq <= 0 {
			return "", false, 0, false, errors.New("pax header record missing '='")
		}
		if !utf8.Valid(body[:eq]) {
			return "", false, 0, false, errors.New("non-UTF-8 PAX header key")
		}
		key := string(body[:eq])
		valBytes := body[eq+1:]
		switch key {
		case "linkpath":
			return "", false, 0, false, errors.New("refusing archive containing PAX linkpath entry")
		case "path":
			if !allowPath {
				return "", false, 0, false, errors.New("refusing archive with PAX global path override")
			}
			if len(valBytes) > maxLongNameBytes {
				return "", false, 0, false, errors.New("archive path exceeds maximum length")
			}
			if !utf8.Valid(valBytes) {
				return "", false, 0, false, errors.New("non-UTF-8 PAX path")
			}
			path = string(valBytes)
			hasPath = true
		case "size":
			if !utf8.Valid(valBytes) {
				return "", false, 0, false, errors.New("non-UTF-8 PAX size")
			}
			parsedSize, sErr := strconv.ParseInt(string(valBytes), 10, 64)
			if sErr != nil || parsedSize < 0 {
				return "", false, 0, false, errors.New("invalid PAX size value")
			}
			size = parsedSize
			hasSize = true
		}
		offset += recLen
	}
	return path, hasPath, size, hasSize, nil
}

// ValidateArchiveEntryPath validates and normalizes a single tar entry path against
// traversal, special segments, AppleDouble ._*, and the platform allowlist.
func ValidateArchiveEntryPath(rawPath string, isDir bool, platform DesktopPlatform) (string, error) {
	if rawPath == "" {
		return "", errors.New("refusing archive with empty entry path")
	}
	for i := range len(rawPath) {
		b := rawPath[i]
		if b == 0 || b == '\\' || b < 0x20 || b == 0x7f {
			return "", fmt.Errorf("refusing archive entry with unsafe characters: %q", rawPath)
		}
	}
	if strings.HasPrefix(rawPath, "/") {
		return "", fmt.Errorf("refusing archive entry with absolute path: %q", rawPath)
	}
	normalized := rawPath
	if isDir {
		normalized = strings.TrimSuffix(rawPath, "/")
	} else if strings.HasSuffix(rawPath, "/") {
		return "", fmt.Errorf("refusing regular file archive entry ending with '/': %q", rawPath)
	}
	if normalized == "" {
		return "", errors.New("refusing archive entry resolving to root")
	}
	for seg := range strings.SplitSeq(normalized, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, "._") {
			return "", fmt.Errorf("refusing archive entry with unsafe path segment: %q", rawPath)
		}
	}

	if platform.IsLinux() {
		if isDir || strings.Contains(normalized, "/") {
			return "", fmt.Errorf("refusing unexpected directory or nested path in Linux archive: %q", normalized)
		}
		switch normalized {
		case "mixtape-desktop", "mixtape-desktop-ui", "mixtape-passkey-helper", "mixtape.desktop", "icon-512.png":
			return normalized, nil
		default:
			return "", fmt.Errorf("refusing unexpected file in Linux desktop archive: %q", normalized)
		}
	}

	if normalized == "Mixtape.app" {
		if !isDir {
			return "", errors.New("refusing non-directory Mixtape.app entry in archive")
		}
		return normalized, nil
	}
	if !strings.HasPrefix(normalized, "Mixtape.app/") {
		return "", fmt.Errorf("refusing archive entry outside Mixtape.app: %q", normalized)
	}
	return normalized, nil
}

func skipExact(r io.Reader, n int64) error {
	if n == 0 {
		return nil
	}
	copied, err := io.CopyN(io.Discard, r, n)
	if err != nil || copied != n {
		return errors.New("unexpected EOF while reading tar archive")
	}
	return nil
}

func readBlockOrEOF(r io.Reader, block *[512]byte) (bool, error) {
	n, err := io.ReadFull(r, block[:])
	if errors.Is(err, io.EOF) && n == 0 {
		return false, nil
	}
	if err != nil {
		return false, errors.New("truncated tar archive")
	}
	return true, nil
}

func isZeroBlock(b *[512]byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}

func consumeTarExt(typeflag byte, headerSize int64, gz io.Reader, pending *pendingTarExt) (bool, error) {
	switch typeflag {
	case 'x':
		if headerSize < 0 || headerSize > maxPAXHeaderBytes {
			return false, errors.New("pax extended header exceeds safety limit")
		}
		data := make([]byte, int(headerSize))
		if _, err := io.ReadFull(gz, data); err != nil {
			return false, fmt.Errorf("couldn't read PAX header: %w", err)
		}
		if err := skipExact(gz, tarPad(headerSize)); err != nil {
			return false, err
		}
		p, hasP, s, hasS, err := parsePAXRecords(data, true)
		if err != nil {
			return false, err
		}
		if hasP {
			pending.paxPath = p
			pending.hasPAXPath = true
		}
		if hasS {
			pending.paxSize = s
			pending.hasPAXSize = true
		}
		return true, nil
	case 'g':
		if headerSize < 0 || headerSize > maxPAXHeaderBytes {
			return false, errors.New("pax global header exceeds safety limit")
		}
		data := make([]byte, int(headerSize))
		if _, err := io.ReadFull(gz, data); err != nil {
			return false, fmt.Errorf("couldn't read PAX global header: %w", err)
		}
		if err := skipExact(gz, tarPad(headerSize)); err != nil {
			return false, err
		}
		if _, _, _, _, err := parsePAXRecords(data, false); err != nil {
			return false, err
		}
		return true, nil
	case 'L':
		if headerSize < 0 || headerSize > maxLongNameBytes {
			return false, errors.New("gnu long filename exceeds safety limit")
		}
		data := make([]byte, int(headerSize))
		if _, err := io.ReadFull(gz, data); err != nil {
			return false, fmt.Errorf("couldn't read GNU long filename: %w", err)
		}
		if err := skipExact(gz, tarPad(headerSize)); err != nil {
			return false, err
		}
		data = bytes.TrimRight(data, "\x00")
		if !utf8.Valid(data) {
			return false, errors.New("gnu long filename is not valid UTF-8")
		}
		pending.gnuLongName = string(data)
		pending.hasGNULong = true
		return true, nil
	case 0, '0', '5':
		return false, nil
	case '1':
		return false, errors.New("refusing archive containing hardlink entry")
	case '2':
		return false, errors.New("refusing archive containing symlink entry")
	case '3', '4':
		return false, errors.New("refusing archive containing device node entry")
	case '6':
		return false, errors.New("refusing archive containing FIFO entry")
	case 'K':
		return false, errors.New("refusing archive containing GNU long-link entry")
	default:
		return false, fmt.Errorf("refusing archive containing unsupported entry type 0x%02x", typeflag)
	}
}

func walkTarGz(archivePath string, platform DesktopPlatform, onEntry func(tarEntryMeta, io.Reader) error) ([]tarEntryMeta, error) {
	f, err := os.Open(archivePath) // #nosec G304 -- validated archive path in private staging dir
	if err != nil {
		return nil, fmt.Errorf("couldn't open archive %s: %w", archivePath, err)
	}
	defer func() {
		if closeErr := f.Close(); closeErr != nil {
			_ = closeErr
		}
	}()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("couldn't open gzip stream: %w", err)
	}
	defer func() {
		if closeErr := gz.Close(); closeErr != nil {
			_ = closeErr
		}
	}()

	var entries []tarEntryMeta
	seen := make(map[string]struct{})
	var totalBytes int64
	var pending pendingTarExt
	var block [512]byte

	for {
		got, err := readBlockOrEOF(gz, &block)
		if err != nil {
			return nil, fmt.Errorf("couldn't read archive header: %w", err)
		}
		if !got || isZeroBlock(&block) {
			break
		}
		if csumErr := verifyTarChecksum(&block); csumErr != nil {
			return nil, csumErr
		}
		headerSize, err := parseOctalField(block[124:136])
		if err != nil {
			return nil, err
		}
		isExt, err := consumeTarExt(block[156], headerSize, gz, &pending)
		if err != nil {
			return nil, err
		}
		if isExt {
			continue
		}

		linkName, err := parseCStrField(block[157:257])
		if err != nil {
			return nil, err
		}
		if linkName != "" {
			return nil, errors.New("refusing archive entry with non-empty link target")
		}
		isDir := block[156] == '5'
		var rawName string
		switch {
		case pending.hasPAXPath:
			rawName = pending.paxPath
			pending.hasPAXPath = false
			pending.paxPath = ""
			pending.hasGNULong = false
			pending.gnuLongName = ""
		case pending.hasGNULong:
			rawName = pending.gnuLongName
			pending.hasGNULong = false
			pending.gnuLongName = ""
		default:
			name, nErr := parseCStrField(block[0:100])
			if nErr != nil {
				return nil, nErr
			}
			prefix := ""
			if string(block[257:263]) == "ustar\x00" {
				p, pErr := parseCStrField(block[345:500])
				if pErr != nil {
					return nil, pErr
				}
				prefix = p
			}
			if prefix == "" {
				rawName = name
			} else {
				rawName = prefix + "/" + name
			}
		}

		size := headerSize
		if pending.hasPAXSize {
			size = pending.paxSize
			pending.hasPAXSize = false
			pending.paxSize = 0
		}
		if isDir && size != 0 {
			return nil, fmt.Errorf("refusing directory entry with non-zero payload: %q", rawName)
		}
		modeRaw, err := parseOctalField(block[100:108])
		if err != nil {
			return nil, err
		}
		path, err := ValidateArchiveEntryPath(rawName, isDir, platform)
		if err != nil {
			return nil, err
		}
		if _, dup := seen[path]; dup {
			return nil, fmt.Errorf("refusing archive with duplicate entry %q", path)
		}
		seen[path] = struct{}{}
		if len(entries) >= MaxArchiveEntries {
			return nil, errors.New("archive contains too many entries")
		}
		if size > MaxExtractedBytes-totalBytes {
			return nil, errors.New("archive uncompressed payload exceeds safety limit")
		}
		totalBytes += size

		meta := tarEntryMeta{
			path:  path,
			isDir: isDir,
			size:  size,
			mode:  os.FileMode(modeRaw & 0o777), // #nosec G115
		}
		lr := &io.LimitedReader{R: gz, N: size}
		if err := onEntry(meta, lr); err != nil {
			return nil, err
		}
		if lr.N > 0 {
			if err := skipExact(lr, lr.N); err != nil {
				return nil, err
			}
		}
		if err := skipExact(gz, tarPad(size)); err != nil {
			return nil, err
		}
		entries = append(entries, meta)
	}

	if !pending.isEmpty() {
		return nil, errors.New("refusing archive with dangling extended header")
	}
	if len(entries) == 0 {
		return nil, errors.New("refusing empty release archive")
	}
	return entries, nil
}

// ValidateAndExtractArchive performs a two-pass validation and safe extraction of archivePath
// into extractDir, verifying every tar entry before creating a single file on disk and
// auditing the extracted tree with Lstat afterwards.
func ValidateAndExtractArchive(archivePath, extractDir string, platform DesktopPlatform) error {
	// Pass 1: validate EVERY header, path, and size cap before writing a single byte.
	entries, err := walkTarGz(archivePath, platform, func(meta tarEntryMeta, r io.Reader) error {
		n, copyErr := io.Copy(io.Discard, r)
		if copyErr != nil {
			return fmt.Errorf("couldn't read archive payload: %w", copyErr)
		}
		if n != meta.size {
			return fmt.Errorf("truncated archive payload for %s", meta.path)
		}
		return nil
	})
	if err != nil {
		return err
	}

	requiredBin := "mixtape-desktop"
	requiredUIBin := "mixtape-desktop-ui"
	if platform.IsMacOS() {
		requiredBin = "Mixtape.app/Contents/MacOS/mixtape-desktop"
		requiredUIBin = "Mixtape.app/Contents/MacOS/mixtape-desktop-ui"
	}
	hasRequired := false
	hasRequiredUI := false
	for _, e := range entries {
		if e.isDir || e.size <= 0 {
			continue
		}
		if e.path == requiredBin {
			hasRequired = true
		}
		if e.path == requiredUIBin {
			hasRequiredUI = true
		}
	}
	if !hasRequired {
		return fmt.Errorf("release archive did not contain a valid %s", requiredBin)
	}
	if !hasRequiredUI {
		return fmt.Errorf("release archive is missing the required UI companion binary (%s) and may be an incompatible legacy release archive; nothing was changed", requiredUIBin)
	}

	// Pass 2: extract validated entries with O_CREATE|O_EXCL and clamped modes.
	_, err = walkTarGz(archivePath, platform, func(meta tarEntryMeta, r io.Reader) error {
		dest := filepath.Join(extractDir, filepath.FromSlash(meta.path))
		if ancErr := ensureRelativeAncestorsSafe(extractDir, meta.path); ancErr != nil {
			return ancErr
		}
		if meta.isDir {
			if mkErr := os.MkdirAll(dest, 0o755); mkErr != nil { // #nosec G301 -- app bundle dir
				return fmt.Errorf("couldn't create directory %s: %w", dest, mkErr)
			}
			return nil
		}
		if mkErr := os.MkdirAll(filepath.Dir(dest), 0o755); mkErr != nil { // #nosec G301 -- app bundle dir
			return fmt.Errorf("couldn't create directory %s: %w", filepath.Dir(dest), mkErr)
		}
		safeMode := (meta.mode & 0o755) | 0o600
		out, openErr := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, safeMode) // #nosec G304 -- validated archive entry path
		if openErr != nil {
			return fmt.Errorf("couldn't extract %s: %w", dest, openErr)
		}
		written, copyErr := io.Copy(out, r)
		if copyErr != nil {
			if closeErr := out.Close(); closeErr != nil {
				_ = closeErr
			}
			return fmt.Errorf("couldn't write extracted %s: %w", dest, copyErr)
		}
		if written != meta.size {
			if closeErr := out.Close(); closeErr != nil {
				_ = closeErr
			}
			return fmt.Errorf("truncated payload while extracting %s: expected %d bytes, got %d", meta.path, meta.size, written)
		}
		if chmodErr := out.Chmod(safeMode); chmodErr != nil {
			if closeErr := out.Close(); closeErr != nil {
				_ = closeErr
			}
			return fmt.Errorf("couldn't set permissions on %s: %w", dest, chmodErr)
		}
		if syncErr := out.Sync(); syncErr != nil {
			if closeErr := out.Close(); closeErr != nil {
				_ = closeErr
			}
			return fmt.Errorf("couldn't sync extracted %s: %w", dest, syncErr)
		}
		return out.Close()
	})
	if err != nil {
		return err
	}

	if err := verifyExtractedTree(extractDir); err != nil {
		return err
	}
	if !isNonEmptyRegularFile(filepath.Join(extractDir, filepath.FromSlash(requiredBin))) {
		return fmt.Errorf("extracted release archive is missing regular file %s", requiredBin)
	}
	if !isNonEmptyRegularFile(filepath.Join(extractDir, filepath.FromSlash(requiredUIBin))) {
		return fmt.Errorf("extracted release archive is missing the required UI companion binary (%s); nothing was changed", requiredUIBin)
	}
	return nil
}

func ensureRelativeAncestorsSafe(root, relSlash string) error {
	parts := strings.Split(relSlash, "/")
	cur := root
	for _, part := range parts[:len(parts)-1] {
		cur = filepath.Join(cur, part)
		info, err := os.Lstat(cur)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("couldn't inspect %s: %w", cur, err)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Errorf("refusing symlink or non-directory ancestor %s", cur)
		}
	}
	return nil
}

func verifyExtractedTree(root string) error {
	rootInfo, err := os.Lstat(root)
	if err != nil || rootInfo.Mode()&os.ModeSymlink != 0 || !rootInfo.IsDir() {
		return fmt.Errorf("refusing unsafe extracted root %s", root)
	}
	stack := []string{root}
	for len(stack) > 0 {
		dir := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		entries, err := os.ReadDir(dir)
		if err != nil {
			return fmt.Errorf("couldn't read extracted directory %s: %w", dir, err)
		}
		for _, e := range entries {
			p := filepath.Join(dir, e.Name())
			info, err := os.Lstat(p)
			if err != nil {
				return fmt.Errorf("couldn't stat %s: %w", p, err)
			}
			if info.Mode()&os.ModeSymlink != 0 || (!info.Mode().IsRegular() && !info.IsDir()) {
				return fmt.Errorf("refusing extracted archive containing unsafe entry %s", p)
			}
			if info.IsDir() {
				stack = append(stack, p)
			}
		}
	}
	return nil
}
