//go:build unix

// Package git drives the git CLI for Mixtape: committing edits, pushing pinned
// commits, packing and validating pinned trees, unpacking into isolated staging
// repositories, reading many objects over a single git cat-file --batch session,
// and maintaining read-only checked-out copies.
//
// Every git invocation runs without hooks, without interactive prompts, without
// untrusted remote helpers, and with literal pathspecs because repositories may
// hold hostile content.
package git

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	// AppliedRef is the ref that records the commit Mixtape last checked out in
	// one of its copies.
	AppliedRef = "refs/mixtape/applied"

	// MaxPackBytes is the maximum pack size accepted when streaming from or
	// unpacking a hub tree pack (256 MiB).
	MaxPackBytes uint64 = 256 * 1024 * 1024

	// StaleLock is the age after which a git *.lock file in one of Mixtape's
	// copies is considered left behind by a crash.
	StaleLock = 5 * time.Minute
)

// TreeLimits bounds a pinned tree served by the hub or unpacked by mxtp.
type TreeLimits struct {
	// MaxFiles is the maximum number of entries (files and symlinks) in the tree.
	MaxFiles int
	// MaxBytes is the maximum total uncompressed size of all blobs in the tree (bytes).
	MaxBytes uint64
	// MaxSymlinkBytes is the maximum size of a single symlink target blob (bytes).
	MaxSymlinkBytes uint64
}

// DefaultTreeLimits holds the default limits for hub-served trees:
// 20,000 files, 256 MiB uncompressed, 4 KiB per symlink target.
var DefaultTreeLimits = TreeLimits{
	MaxFiles:        20_000,
	MaxBytes:        256 * 1024 * 1024,
	MaxSymlinkBytes: 4096,
}

// Sentinel errors for matching GitError categories with errors.Is.
var (
	// ErrNotARepo reports that a directory is not the top level of a git repository.
	ErrNotARepo = errors.New("not the top level of a git repository")
	// ErrDirty reports that a path has uncommitted changes.
	ErrDirty = errors.New("uncommitted changes")
	// ErrInvalidPath reports a relative path, OID, or remote that is malformed or escapes the repo.
	ErrInvalidPath = errors.New("path must be relative and stay inside the repository")
	// ErrWrongBranch reports that HEAD is not on the required branch.
	ErrWrongBranch = errors.New("wrong branch")
	// ErrNothingToCommit reports that there are no changes to commit.
	ErrNothingToCommit = errors.New("nothing to commit")
	// ErrNoUpstream reports that HEAD is detached or the branch has no upstream to push to.
	ErrNoUpstream = errors.New("branch has no upstream to push to")
	// ErrCommand reports that a git subprocess exited with a non-zero status.
	ErrCommand = errors.New("git command failed")
	// ErrTooLarge reports that a file, blob, tree, or pack exceeds the caller's byte limit.
	ErrTooLarge = errors.New("too large to read")
	// ErrWrongTree reports that a pack or repo does not contain the expected pinned tree.
	ErrWrongTree = errors.New("what it sent isn't the tree the update pins")
	// ErrUnsafeTree reports that a tree contains disallowed entries, unsafe paths, collisions, or escaping symlinks.
	ErrUnsafeTree = errors.New("unsafe tree")
	// ErrTimeout reports that a git command timed out.
	ErrTimeout = errors.New("git command timed out")
	// ErrNotKept reports that preserving local changes in a copy failed.
	ErrNotKept = errors.New("local changes could not be kept")
)

// NotARepoError reports that Path is not the top level of a git repository.
type NotARepoError struct {
	Path string
}

// Error implements the error interface.
func (e *NotARepoError) Error() string {
	return fmt.Sprintf("%s is not the top level of a git repository", e.Path)
}

// Unwrap returns ErrNotARepo.
func (e *NotARepoError) Unwrap() error { return ErrNotARepo }

// DirtyError reports that Path has uncommitted changes.
type DirtyError struct {
	Path string
}

// Error implements the error interface.
func (e *DirtyError) Error() string {
	return fmt.Sprintf("%s has uncommitted changes", e.Path)
}

// Unwrap returns ErrDirty.
func (e *DirtyError) Unwrap() error { return ErrDirty }

// InvalidPathError reports that Path is not a valid relative path, OID, or remote.
type InvalidPathError struct {
	Path string
}

// Error implements the error interface.
func (e *InvalidPathError) Error() string {
	return fmt.Sprintf("path %s must be relative and stay inside the repository", e.Path)
}

// Unwrap returns ErrInvalidPath.
func (e *InvalidPathError) Unwrap() error { return ErrInvalidPath }

// WrongBranchError reports that HEAD is on Actual (or detached when Actual is empty) instead of Expected.
type WrongBranchError struct {
	Expected string
	Actual   string
}

// Error implements the error interface.
func (e *WrongBranchError) Error() string {
	actual := e.Actual
	if actual == "" {
		actual = "detached"
	}
	return fmt.Sprintf("expected branch %s, but HEAD is %s", e.Expected, actual)
}

// Unwrap returns ErrWrongBranch.
func (e *WrongBranchError) Unwrap() error { return ErrWrongBranch }

// NoUpstreamError reports that Branch (or detached HEAD when empty) has no upstream configured.
type NoUpstreamError struct {
	Branch string
}

// Error implements the error interface.
func (e *NoUpstreamError) Error() string {
	branch := e.Branch
	if branch == "" {
		branch = "(detached HEAD)"
	}
	return fmt.Sprintf("branch %s has no upstream to push to", branch)
}

// Unwrap returns ErrNoUpstream.
func (e *NoUpstreamError) Unwrap() error { return ErrNoUpstream }

// CommandError reports that running git with Args failed with Stderr.
type CommandError struct {
	Args   []string
	Stderr string
}

// Error implements the error interface.
func (e *CommandError) Error() string {
	return fmt.Sprintf("git %s failed: %s", strings.Join(e.Args, " "), e.Stderr)
}

// Unwrap returns ErrCommand.
func (e *CommandError) Unwrap() error { return ErrCommand }

// TooLargeError reports that Path exceeded the caller's byte limit with Size bytes.
type TooLargeError struct {
	Path string
	Size uint64
}

// Error implements the error interface.
func (e *TooLargeError) Error() string {
	return fmt.Sprintf("%q is too large to read (%d bytes)", e.Path, e.Size)
}

// Unwrap returns ErrTooLarge.
func (e *TooLargeError) Unwrap() error { return ErrTooLarge }

// UnsafeTreeError reports why a git tree failed safety validation.
type UnsafeTreeError struct {
	Reason string
}

// Error implements the error interface.
func (e *UnsafeTreeError) Error() string {
	return fmt.Sprintf("unsafe tree: %s", e.Reason)
}

// Unwrap returns ErrUnsafeTree.
func (e *UnsafeTreeError) Unwrap() error { return ErrUnsafeTree }

// TimeoutError reports that Action timed out.
type TimeoutError struct {
	Action string
}

// Error implements the error interface.
func (e *TimeoutError) Error() string {
	return fmt.Sprintf("git %s timed out", e.Action)
}

// Unwrap returns ErrTimeout.
func (e *TimeoutError) Unwrap() error { return ErrTimeout }

// NotKeptError reports that keeping local changes in a copy failed.
type NotKeptError struct {
	Reason string
}

// Error implements the error interface.
func (e *NotKeptError) Error() string {
	return fmt.Sprintf("%s, so the copy was left as it is", e.Reason)
}

// Unwrap returns ErrNotKept.
func (e *NotKeptError) Unwrap() error { return ErrNotKept }

// Change describes how a file changed between two commits or trees.
type Change uint8

const (
	// ChangeAdded indicates a file was added.
	ChangeAdded Change = iota + 1
	// ChangeModified indicates a file was modified.
	ChangeModified
	// ChangeDeleted indicates a file was deleted.
	ChangeDeleted
)

// ChangedPath records one file that differs between two commits.
type ChangedPath struct {
	Change Change
	// Path is relative to the repository top, with '/' separators.
	Path string
}

// FileEntry holds one file path and its bytes read by FilesAt.
type FileEntry struct {
	Path string
	Data []byte
}

// FilesAt holds the results of Repo.FilesAt.
type FilesAt struct {
	// Files holds each file successfully read, with its path.
	Files []FileEntry
	// Skipped lists paths that exceeded limits, budget, or were unreadable.
	Skipped []string
}

// CommitTree pairs a commit OID with its root tree OID.
type CommitTree struct {
	Commit string
	Tree   string
}

// RemoteInfo holds HEAD, branch, upstream, and remote details read together
// by Repo.RemoteInfo.
type RemoteInfo struct {
	// Branch is the current branch name, or empty when HEAD is detached.
	Branch string
	// Head is HEAD's commit and tree, or nil before the first commit.
	Head *CommitTree
	// Upstream is the upstream's commit and tree, or nil when the branch tracks nothing.
	Upstream *CommitTree
	// Ahead is the number of commits HEAD has that its upstream lacks, or nil without an upstream.
	Ahead *uint32
	// Remote is branch.<branch>.remote, if configured.
	Remote string
	// Merge is branch.<branch>.merge, if configured.
	Merge string
	// URL is the URL of the tracked remote, or origin's URL if not tracking.
	URL string
	// sshCommand records whether core.sshCommand is set in git config.
	sshCommand bool
}

// TreeEntry represents one entry in a recursive tree listing.
type TreeEntry struct {
	Mode string
	OID  string
	Path string
}

// TreeEntryRef holds the mode and object ID of one side of a TreeChange.
type TreeEntryRef struct {
	Mode string
	OID  string
}

// TreeChange describes one entry that differs between two trees (Repo.DiffTree).
type TreeChange struct {
	Change Change
	// Path is relative to the tree root, with '/' separators.
	Path string
	// Old is the entry before the change, or nil if added.
	Old *TreeEntryRef
	// New is the entry after the change, or nil if deleted.
	New *TreeEntryRef
}

// ModePath pairs a tree entry mode (e.g. "100644") with its repository-relative path.
type ModePath struct {
	Mode string
	Path string
}

// CommitInfo summarizes one commit returned by Repo.CommitsBetween.
type CommitInfo struct {
	ID      string
	Subject string
	ByHub   bool
}

// Object is a sealed sum type representing the response of git cat-file --batch
// or --batch-check for one object name.
//
//sumtype:decl
type Object interface {
	isGitObject()
}

// FoundObject reports that an object exists, with its OID, type, byte size, and
// optional content bytes (present for --batch reads within the caller's limit).
type FoundObject struct {
	OID     string
	Kind    string
	Size    uint64
	Data    []byte
	HasData bool
}

func (FoundObject) isGitObject() {}

// MissingObject reports that an object name does not resolve or is ambiguous.
type MissingObject struct{}

func (MissingObject) isGitObject() {}

// Origin identifies where a version held only in git came from.
type Origin uint8

const (
	// OriginIndex indicates the content was staged in the copy's index.
	OriginIndex Origin = iota + 1
	// OriginCommit indicates the content was in a commit made in the copy.
	OriginCommit
)

// Content is a sealed sum type describing where a LocalChange's bytes live.
//
//sumtype:decl
type Content interface {
	isLocalContent()
}

// OnDiskContent indicates the changed content resides at Path on disk.
type OnDiskContent struct {
	Path string
}

func (OnDiskContent) isLocalContent() {}

// InGitContent indicates the changed content resides only in git (index or commit).
type InGitContent struct {
	Bytes      []byte
	Executable bool
	From       Origin
}

func (InGitContent) isLocalContent() {}

// LocalChange describes one path in a Mixtape copy that differs from the commit
// last checked out there.
type LocalChange struct {
	// Path is relative to the copy root, as raw path bytes on disk.
	Path    string
	Content Content
}

// Recovered is a sealed sum type describing one outcome found by Recover beside a copy.
//
//sumtype:decl
type Recovered interface {
	isRecovered()
}

// RecoveredPutBack reports an old tree that was moved back into place.
type RecoveredPutBack struct {
	Path string
}

func (RecoveredPutBack) isRecovered() {}

// RecoveredUndone reports an interrupted checkout that was undone cleanly.
type RecoveredUndone struct {
	Path string
}

func (RecoveredUndone) isRecovered() {}

// RecoveredLeft reports an old tree whose changes were already kept, left for the owner.
type RecoveredLeft struct {
	Path string
}

func (RecoveredLeft) isRecovered() {}

// RecoveredUnkept reports a new tree moved aside because saves in it could not be kept.
type RecoveredUnkept struct {
	Path string
}

func (RecoveredUnkept) isRecovered() {}

// RecoveredFailed reports an aside directory that could not be recovered, and why.
type RecoveredFailed struct {
	Path   string
	Reason string
}

func (RecoveredFailed) isRecovered() {}
