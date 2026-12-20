//go:build unix

package git

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/safefs"
)

var stageSeq atomic.Uint32

// ValidateTree checks that tree is complete and safe to serve or unpack:
//   - within limits (entry count, total uncompressed bytes, symlink target size);
//   - every entry is a plain file (100644), executable (100755), or symlink (120000),
//     never a gitlink (160000) or special/unknown mode;
//   - every path is relative, normalized, and has no '..', '.', leading '/', '\', NUL,
//     or case-insensitive '.git' component;
//   - no two paths collide when ASCII case is folded (protecting case-insensitive
//     filesystems such as APFS/NTFS);
//   - every symlink target (including chained symlinks resolved case-insensitively)
//     stays inside the tree and never targets '.git'.
func (r *Repo) ValidateTree(tree string, limits TreeLimits) error {
	if err := CheckOID(tree); err != nil {
		return err
	}
	if !r.HasTree(tree) {
		return ErrWrongTree
	}
	out, err := r.git([]string{"ls-tree", "-r", "-l", "-z", tree}, localTimeout)
	if err != nil {
		return err
	}

	type symlinkEntry struct {
		components [][]byte
		oid        string
	}

	var (
		count      int
		totalBytes uint64
		symlinks   []symlinkEntry
		folded     = newCaseFolded()
	)

	for _, entry := range bytes.Split(out.stdout, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		count++
		if count > limits.MaxFiles {
			return &UnsafeTreeError{Reason: fmt.Sprintf("tree has more than %d files", limits.MaxFiles)}
		}
		tab := bytes.IndexByte(entry, '\t')
		if tab < 0 {
			return &UnsafeTreeError{Reason: "malformed tree entry"}
		}
		metaBytes := entry[:tab]
		if !utf8.Valid(metaBytes) {
			return &UnsafeTreeError{Reason: "non-UTF-8 tree metadata"}
		}
		pathBytes := entry[tab+1:]
		parts := strings.Fields(string(metaBytes))
		if len(parts) != 4 {
			return &UnsafeTreeError{Reason: "malformed tree metadata"}
		}
		mode, kind, oid, sizeStr := parts[0], parts[1], parts[2], parts[3]

		components, pathErr := validateTreePath(pathBytes)
		if pathErr != nil {
			return pathErr
		}
		if foldErr := folded.insert(components); foldErr != nil {
			return foldErr
		}
		if (mode != "100644" && mode != "100755" && mode != "120000") || kind != "blob" {
			return &UnsafeTreeError{Reason: fmt.Sprintf("disallowed entry mode %s (%s) at %s", mode, kind, string(pathBytes))}
		}
		if oidErr := CheckOID(oid); oidErr != nil {
			return oidErr
		}
		size, parseErr := strconv.ParseUint(sizeStr, 10, 64)
		if parseErr != nil {
			return &UnsafeTreeError{Reason: fmt.Sprintf("unreadable blob size for %s", string(pathBytes))}
		}
		if size > math.MaxUint64-totalBytes {
			totalBytes = math.MaxUint64
		} else {
			totalBytes += size
		}
		if totalBytes > limits.MaxBytes {
			return &TooLargeError{Path: tree, Size: totalBytes}
		}
		if mode == "120000" {
			if size > limits.MaxSymlinkBytes {
				return &UnsafeTreeError{Reason: fmt.Sprintf("symlink target too large at %s", string(pathBytes))}
			}
			symlinks = append(symlinks, symlinkEntry{components: components, oid: oid})
		}
	}

	if len(symlinks) > 0 {
		oids := make([]string, len(symlinks))
		for i, s := range symlinks {
			oids[i] = s.oid
		}
		targets, batchErr := r.batchBlobs(oids, limits.MaxSymlinkBytes)
		if batchErr != nil {
			return batchErr
		}
		linkMap := make(map[string]symlinkNode, len(symlinks))
		keys := make([]string, 0, len(symlinks))
		for i, s := range symlinks {
			f := foldComponents(s.components)
			k := foldedKey(f)
			linkMap[k] = symlinkNode{foldedPath: f, target: targets[i]}
			keys = append(keys, k)
		}
		if symErr := validateSymlinks(keys, linkMap); symErr != nil {
			return symErr
		}
	}
	return nil
}

func (r *Repo) batchBlobs(oids []string, max uint64) ([][]byte, error) {
	if r.objects != nil {
		blobs := make([][]byte, 0, len(oids))
		for _, oid := range oids {
			if err := CheckOID(oid); err != nil {
				return nil, err
			}
			obj, _, err := r.object(oid, max)
			if err != nil {
				var tooLarge *TooLargeError
				if errors.As(err, &tooLarge) {
					return nil, &TooLargeError{Path: "symlink", Size: tooLarge.Size}
				}
				return nil, err
			}
			found, ok := obj.(FoundObject)
			if !ok || found.Kind != "blob" || !found.HasData {
				return nil, &UnsafeTreeError{Reason: "missing blob in cat-file --batch"}
			}
			blobs = append(blobs, found.Data)
		}
		return blobs, nil
	}

	var input strings.Builder
	for _, oid := range oids {
		if err := CheckOID(oid); err != nil {
			return nil, err
		}
		input.WriteString(oid)
		input.WriteByte('\n')
	}
	out, err := r.runInput([]string{"cat-file", "--batch"}, []byte(input.String()), localTimeout)
	if err != nil {
		return nil, err
	}
	if !out.success {
		return nil, commandError([]string{"cat-file", "--batch"}, out)
	}

	data := out.stdout
	pos := 0
	blobs := make([][]byte, 0, len(oids))
	for range len(oids) {
		nl := bytes.IndexByte(data[pos:], '\n')
		if nl < 0 {
			return nil, &UnsafeTreeError{Reason: "truncated cat-file --batch output"}
		}
		headerBytes := data[pos : pos+nl]
		if !utf8.Valid(headerBytes) {
			return nil, &UnsafeTreeError{Reason: "malformed cat-file header"}
		}
		pos += nl + 1
		parts := strings.Split(string(headerBytes), " ")
		if len(parts) < 3 {
			return nil, &UnsafeTreeError{Reason: "missing blob in cat-file --batch"}
		}
		kind, sizeStr := parts[1], parts[2]
		if kind != "blob" {
			return nil, &UnsafeTreeError{Reason: fmt.Sprintf("expected blob for symlink, got %s", kind)}
		}
		sizeU64, parseErr := strconv.ParseUint(sizeStr, 10, 64)
		if parseErr != nil {
			return nil, &UnsafeTreeError{Reason: "malformed blob size"}
		}
		if sizeU64 > max {
			return nil, &TooLargeError{Path: "symlink", Size: sizeU64}
		}
		if sizeU64 > uint64(math.MaxInt) {
			return nil, &TooLargeError{Path: "symlink", Size: sizeU64}
		}
		size := int(sizeU64)
		if pos+size+1 > len(data) || data[pos+size] != '\n' {
			return nil, &UnsafeTreeError{Reason: "truncated blob in cat-file --batch"}
		}
		blob := make([]byte, size)
		copy(blob, data[pos:pos+size])
		blobs = append(blobs, blob)
		pos += size + 1
	}
	return blobs, nil
}

// ImportPack reads a git pack stream into this repository with
// git index-pack --stdin --strict, refusing inputs larger than max bytes.
// Returns the imported pack's OID name (for DropPack).
func (r *Repo) ImportPack(pack io.Reader, max uint64) (string, error) {
	const pipeCap int64 = 64 * 1024

	maxArg := fmt.Sprintf("--max-input-size=%d", max)
	args := []string{"index-pack", "--stdin", "--strict", maxArg}

	ctx, cancel := context.WithTimeout(context.Background(), pushTimeout)
	defer cancel()

	cmd := r.buildCommand(ctx, args, true)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		closeIgnored(stdin)
		return "", err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		closeIgnored(stdin)
		closeIgnored(stdout)
		return "", err
	}

	if startErr := cmd.Start(); startErr != nil {
		closeIgnored(stdin)
		closeIgnored(stdout)
		closeIgnored(stderr)
		return "", startErr
	}

	// Drain stdout and stderr concurrently so index-pack can never block on a full pipe.
	var (
		outBuf bytes.Buffer
		errBuf bytes.Buffer
		wg     sync.WaitGroup
	)
	wg.Add(2)
	go func() {
		defer wg.Done()
		if _, copyErr := io.Copy(&outBuf, io.LimitReader(stdout, pipeCap)); copyErr != nil {
			_ = copyErr
		}
		if _, drainErr := io.Copy(io.Discard, stdout); drainErr != nil {
			_ = drainErr
		}
	}()
	go func() {
		defer wg.Done()
		if _, copyErr := io.Copy(&errBuf, io.LimitReader(stderr, pipeCap)); copyErr != nil {
			_ = copyErr
		}
		if _, drainErr := io.Copy(io.Discard, stderr); drainErr != nil {
			_ = drainErr
		}
	}()

	copied, copyErr := copyBoundedPack(stdin, pack, max)
	closeIgnored(stdin)

	killAndWait := func() {
		if cmd.Process != nil {
			if killErr := cmd.Process.Kill(); killErr != nil {
				_ = killErr
			}
		}
		wg.Wait()
		if waitErr := cmd.Wait(); waitErr != nil {
			_ = waitErr
		}
	}

	if copied > max {
		killAndWait()
		return "", &TooLargeError{Path: "pack", Size: copied}
	}
	if copyErr != nil && !isBrokenPipe(copyErr) {
		killAndWait()
		return "", copyErr
	}

	wg.Wait()
	waitErr := cmd.Wait()

	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "", &TimeoutError{Action: describe(args)}
	}
	if waitErr != nil {
		stderrStr := strings.TrimSpace(errBuf.String())
		if strings.Contains(stderrStr, "maximum input size") || strings.Contains(stderrStr, "too big") {
			return "", &TooLargeError{Path: "pack", Size: max}
		}
		cp := make([]string, len(args))
		copy(cp, args)
		return "", &CommandError{Args: cp, Stderr: stderrStr}
	}

	text := trimmed(outBuf.Bytes())
	name := text
	if stripped, ok := strings.CutPrefix(text, "pack\t"); ok {
		name = stripped
	} else if stripped, ok := strings.CutPrefix(text, "keep\t"); ok {
		name = stripped
	}
	if oidErr := CheckOID(name); oidErr != nil {
		return "", oidErr
	}
	return name, nil
}

func copyBoundedPack(dst io.Writer, src io.Reader, max uint64) (uint64, error) {
	buf := make([]byte, 32*1024)
	var total uint64
	for {
		n, readErr := src.Read(buf)
		if n > 0 {
			chunk := uint64(n)
			if chunk > math.MaxUint64-total {
				total = math.MaxUint64
			} else {
				total += chunk
			}
			if total > max {
				return total, nil
			}
			if _, writeErr := dst.Write(buf[:n]); writeErr != nil {
				return total, writeErr
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return total, nil
			}
			return total, readErr
		}
	}
}

// ImportVerifiedPack unpacks pack into an isolated staging repo beside this
// copy, verifies expectedTree completely against limits, and moves the pack
// files into this copy's .git/objects/pack only if all checks pass.
func (r *Repo) ImportVerifiedPack(pack io.Reader, expectedTree string, maxPack uint64, limits TreeLimits) error {
	_, err := r.ImportVerifiedPackNamed(pack, expectedTree, maxPack, limits)
	return err
}

// ImportVerifiedPackNamed is like ImportVerifiedPack and returns the imported
// pack name so the caller can remove it with DropPack if a higher-level check
// rejects the tree.
func (r *Repo) ImportVerifiedPackNamed(pack io.Reader, expectedTree string, maxPack uint64, limits TreeLimits) (string, error) {
	return r.importStaged(pack, expectedTree, maxPack, limits, false)
}

// ImportVerifiedPackOnto unpacks a delta or full pack into a staging repo that
// borrows this copy's existing objects read-only via objects/info/alternates,
// validates the complete expectedTree against limits, and moves the verified
// pack files into this copy.
func (r *Repo) ImportVerifiedPackOnto(pack io.Reader, expectedTree string, maxPack uint64, limits TreeLimits) (string, error) {
	return r.importStaged(pack, expectedTree, maxPack, limits, true)
}

func (r *Repo) importStaged(pack io.Reader, expectedTree string, maxPack uint64, limits TreeLimits, borrowObjects bool) (string, error) {
	if err := CheckOID(expectedTree); err != nil {
		return "", err
	}
	stage, err := newStageRepo(r.root)
	if err != nil {
		return "", err
	}
	defer stage.close()

	if borrowObjects {
		if altErr := stage.borrowObjectsOf(r.root); altErr != nil {
			return "", altErr
		}
	}
	name, err := stage.repo.ImportPack(pack, maxPack)
	if err != nil {
		return "", err
	}
	if valErr := stage.repo.ValidateTree(expectedTree, limits); valErr != nil {
		return "", valErr
	}

	srcDir := filepath.Join(stage.repo.root, ".git", "objects", "pack")
	dstDir := filepath.Join(r.root, ".git", "objects", "pack")
	if mkErr := os.MkdirAll(dstDir, 0o750); mkErr != nil {
		return "", mkErr
	}
	// Move .pack before .idx so git never observes an index without its pack.
	for _, ext := range []string{"pack", "rev", "idx"} {
		file := fmt.Sprintf("pack-%s.%s", name, ext)
		src := filepath.Join(srcDir, file)
		if _, statErr := os.Stat(src); statErr == nil {
			if renErr := os.Rename(src, filepath.Join(dstDir, file)); renErr != nil {
				return "", renErr
			}
		}
	}
	return name, nil
}

// DropPack removes the pack files imported under name from .git/objects/pack.
func (r *Repo) DropPack(name string) error {
	if err := CheckOID(name); err != nil {
		return err
	}
	dir := filepath.Join(r.root, ".git", "objects", "pack")
	for _, ext := range []string{"pack", "idx", "rev", "keep"} {
		if rmErr := os.Remove(filepath.Join(dir, fmt.Sprintf("pack-%s.%s", name, ext))); rmErr != nil {
			_ = rmErr
		}
	}
	return nil
}

// TreePack streams a git pack of one tree produced by git pack-objects.
// Reading past maxBytes or encountering a non-zero exit returns an error.
// Callers should always call Close to ensure the child process is reaped.
type TreePack struct {
	cmd      *exec.Cmd
	stdout   io.ReadCloser
	sent     uint64
	maxBytes uint64
	done     bool
}

// PackTree starts streaming a tree-only pack (trees and blobs, no commits) of
// tree, capped at maxBytes.
func (r *Repo) PackTree(tree string, maxBytes uint64) (*TreePack, error) {
	return r.PackTreeSince(tree, "", maxBytes)
}

// PackTreeSince starts streaming a tree-only pack of tree excluding objects
// reachable from have (when have is non-empty and differs from tree), capped at
// maxBytes.
func (r *Repo) PackTreeSince(tree, have string, maxBytes uint64) (*TreePack, error) {
	if err := CheckOID(tree); err != nil {
		return nil, err
	}
	if have != "" {
		if err := CheckOID(have); err != nil {
			return nil, err
		}
	}
	input := tree + "\n"
	if have != "" && have != tree {
		input = tree + "\n^" + have + "\n"
	}

	cmd := r.buildCommand(context.Background(), []string{"pack-objects", "--stdout", "--revs", "-q"}, true)
	cmd.Stderr = nil

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		closeIgnored(stdin)
		return nil, err
	}
	if startErr := cmd.Start(); startErr != nil {
		closeIgnored(stdin)
		closeIgnored(stdout)
		return nil, startErr
	}

	_, writeErr := io.WriteString(stdin, input)
	closeErr := stdin.Close()
	if writeErr != nil || closeErr != nil {
		closeIgnored(stdout)
		if cmd.Process != nil {
			if killErr := cmd.Process.Kill(); killErr != nil {
				_ = killErr
			}
		}
		if waitErr := cmd.Wait(); waitErr != nil {
			_ = waitErr
		}
		return nil, errors.New("git pack-objects didn't start")
	}

	return &TreePack{
		cmd:      cmd,
		stdout:   stdout,
		maxBytes: maxBytes,
	}, nil
}

// Read streams bytes from the pack while enforcing the configured maxBytes cap.
func (tp *TreePack) Read(p []byte) (int, error) {
	if tp.done {
		return 0, io.EOF
	}
	n, err := tp.stdout.Read(p)
	if n > 0 {
		chunk := uint64(n)
		if chunk > math.MaxUint64-tp.sent {
			tp.sent = math.MaxUint64
		} else {
			tp.sent += chunk
		}
		if tp.sent > tp.maxBytes {
			tp.abort()
			return 0, fmt.Errorf("tree pack exceeds limit of %d bytes", tp.maxBytes)
		}
	}
	if errors.Is(err, io.EOF) {
		tp.done = true
		closeIgnored(tp.stdout)
		if waitErr := tp.cmd.Wait(); waitErr != nil {
			return n, fmt.Errorf("git pack-objects failed: %w", waitErr)
		}
		return n, io.EOF
	}
	if err != nil {
		tp.abort()
		return n, err
	}
	return n, nil
}

// Close terminates and reaps the underlying git pack-objects child if still running.
func (tp *TreePack) Close() error {
	if tp == nil || tp.done {
		return nil
	}
	tp.abort()
	return nil
}

func (tp *TreePack) abort() {
	tp.done = true
	closeIgnored(tp.stdout)
	if tp.cmd != nil && tp.cmd.Process != nil {
		if killErr := tp.cmd.Process.Kill(); killErr != nil {
			_ = killErr
		}
	}
	if tp.cmd != nil {
		if waitErr := tp.cmd.Wait(); waitErr != nil {
			_ = waitErr
		}
	}
}

type stageRepo struct {
	dir  string
	repo *Repo
}

func newStageRepo(copyRoot string) (*stageRepo, error) {
	parent := filepath.Dir(copyRoot)
	name := filepath.Base(copyRoot)
	if parent == "" || parent == copyRoot || name == "" || name == "." || name == "/" {
		return nil, &InvalidPathError{Path: copyRoot}
	}
	if err := safefs.CheckNoSymlinksAlong(parent); err != nil {
		return nil, err
	}
	n := stageSeq.Add(1) - 1
	dir := filepath.Join(parent, fmt.Sprintf(".%s.stage-%d-%d", name, os.Getpid(), n))
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, err
	}
	repo := &Repo{root: dir}
	if _, err := repo.git([]string{"init", "--quiet"}, localTimeout); err != nil {
		if rmErr := os.RemoveAll(dir); rmErr != nil {
			_ = rmErr
		}
		return nil, err
	}
	return &stageRepo{dir: dir, repo: repo}, nil
}

func (s *stageRepo) borrowObjectsOf(copyRoot string) error {
	objects, err := filepath.EvalSymlinks(filepath.Join(copyRoot, ".git", "objects"))
	if err != nil {
		return err
	}
	if strings.ContainsRune(objects, '\n') {
		return &InvalidPathError{Path: objects}
	}
	infoDir := filepath.Join(s.repo.root, ".git", "objects", "info")
	if mkErr := os.MkdirAll(infoDir, 0o750); mkErr != nil {
		return mkErr
	}
	return safefs.WriteAtomicPath(filepath.Join(infoDir, "alternates"), []byte(objects+"\n"), 0o600)
}

func (s *stageRepo) close() {
	if s == nil || s.dir == "" {
		return
	}
	if rmErr := os.RemoveAll(s.dir); rmErr != nil {
		_ = rmErr
	}
}

func validateTreePath(path []byte) ([][]byte, error) {
	if len(path) == 0 ||
		bytes.IndexByte(path, 0) >= 0 ||
		path[0] == '/' ||
		path[0] == '\\' ||
		path[len(path)-1] == '/' {
		return nil, &UnsafeTreeError{Reason: fmt.Sprintf("unsafe path %q", string(path))}
	}
	rawSegs := bytes.Split(path, []byte{'/'})
	parts := make([][]byte, 0, len(rawSegs))
	for _, seg := range rawSegs {
		if len(seg) == 0 ||
			bytes.Equal(seg, []byte(".")) ||
			bytes.Equal(seg, []byte("..")) ||
			eqASCIIFold(seg, ".git") ||
			bytes.IndexByte(seg, '\\') >= 0 {
			return nil, &UnsafeTreeError{Reason: fmt.Sprintf("unsafe path %q", string(path))}
		}
		cp := make([]byte, len(seg))
		copy(cp, seg)
		parts = append(parts, cp)
	}
	return parts, nil
}

func eqASCIIFold(b []byte, lowerTarget string) bool {
	if len(b) != len(lowerTarget) {
		return false
	}
	for i := range len(b) {
		c := b[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != lowerTarget[i] {
			return false
		}
	}
	return true
}

func toLowerASCII(b []byte) []byte {
	out := make([]byte, len(b))
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		out[i] = c
	}
	return out
}

func foldComponents(parts [][]byte) [][]byte {
	out := make([][]byte, len(parts))
	for i, p := range parts {
		out[i] = toLowerASCII(p)
	}
	return out
}

func foldedKey(parts [][]byte) string {
	var b strings.Builder
	for i, p := range parts {
		if i > 0 {
			b.WriteByte(0)
		}
		b.Write(p)
	}
	return b.String()
}

func joinPathBytes(parts [][]byte) string {
	var b strings.Builder
	for i, p := range parts {
		if i > 0 {
			b.WriteByte('/')
		}
		b.Write(p)
	}
	return b.String()
}

type caseFolded struct {
	files map[string]struct{}
	dirs  map[string]struct{}
}

func newCaseFolded() *caseFolded {
	return &caseFolded{
		files: make(map[string]struct{}),
		dirs:  make(map[string]struct{}),
	}
}

func (c *caseFolded) insert(parts [][]byte) error {
	folded := foldComponents(parts)
	fullKey := foldedKey(folded)
	clash := func(what string) error {
		return &UnsafeTreeError{Reason: fmt.Sprintf("%s %s on a filesystem that ignores case", joinPathBytes(parts), what)}
	}
	if _, exists := c.files[fullKey]; exists {
		return clash("collides with another path")
	}
	if _, exists := c.dirs[fullKey]; exists {
		return clash("collides with another path")
	}
	for end := 1; end < len(folded); end++ {
		dirKey := foldedKey(folded[:end])
		if _, exists := c.files[dirKey]; exists {
			return clash("sits under a file of the same name")
		}
		c.dirs[dirKey] = struct{}{}
	}
	c.files[fullKey] = struct{}{}
	return nil
}

type symlinkNode struct {
	foldedPath [][]byte
	target     []byte
}

func validateSymlinks(keys []string, symlinks map[string]symlinkNode) error {
	const maxHops = 40
	for _, key := range keys {
		node := symlinks[key]
		linkPath := node.foldedPath
		stack := make([][]byte, len(linkPath)-1)
		copy(stack, linkPath[:len(linkPath)-1])

		queue, err := parseSymlinkTarget(linkPath, node.target)
		if err != nil {
			return err
		}
		hops := 0
		for len(queue) > 0 {
			seg := queue[0]
			queue = queue[1:]
			if len(seg) == 0 || bytes.Equal(seg, []byte(".")) {
				continue
			}
			if bytes.Equal(seg, []byte("..")) {
				if len(stack) == 0 {
					return &UnsafeTreeError{Reason: fmt.Sprintf("symlink %s escapes the tree", joinPathBytes(linkPath))}
				}
				stack = stack[:len(stack)-1]
				continue
			}
			if eqASCIIFold(seg, ".git") {
				return &UnsafeTreeError{Reason: fmt.Sprintf("symlink %s points into .git", joinPathBytes(linkPath))}
			}
			stack = append(stack, toLowerASCII(seg))
			if chained, ok := symlinks[foldedKey(stack)]; ok {
				hops++
				if hops > maxHops {
					return &UnsafeTreeError{Reason: fmt.Sprintf("symlink loop at %s", joinPathBytes(linkPath))}
				}
				nextSegs, nextErr := parseSymlinkTarget(stack, chained.target)
				if nextErr != nil {
					return nextErr
				}
				stack = stack[:len(stack)-1]
				combined := make([][]byte, 0, len(nextSegs)+len(queue))
				combined = append(combined, nextSegs...)
				combined = append(combined, queue...)
				queue = combined
			}
		}
	}
	return nil
}

func parseSymlinkTarget(linkPath [][]byte, target []byte) ([][]byte, error) {
	if len(target) == 0 ||
		bytes.IndexByte(target, 0) >= 0 ||
		target[0] == '/' ||
		target[0] == '\\' ||
		bytes.IndexByte(target, '\\') >= 0 {
		return nil, &UnsafeTreeError{Reason: fmt.Sprintf("symlink %s has an absolute or invalid target", joinPathBytes(linkPath))}
	}
	raw := bytes.Split(target, []byte{'/'})
	out := make([][]byte, len(raw))
	for i, s := range raw {
		cp := make([]byte, len(s))
		copy(cp, s)
		out[i] = cp
	}
	return out, nil
}
