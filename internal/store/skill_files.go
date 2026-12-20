//go:build unix

package store

import (
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/safefs"
)

// Skill file editing constants matching crates/mixtape-fs/src/skill_files.rs.
const (
	MaxSkillFileBytes = 256 * 1024
	MaxSkillPathBytes = 512
	SkillMDName       = "SKILL.md"
)

// SkillFileErrorKind categorizes skill file operation errors.
type SkillFileErrorKind uint8

const (
	// SkillFileErrBadPath indicates a disallowed relative path.
	SkillFileErrBadPath SkillFileErrorKind = iota + 1
	// SkillFileErrLink indicates a symlink was encountered.
	SkillFileErrLink
	// SkillFileErrMissing indicates the file or skill folder is missing.
	SkillFileErrMissing
	// SkillFileErrExists indicates the target file already exists.
	SkillFileErrExists
	// SkillFileErrNotText indicates binary or non-UTF-8 content.
	SkillFileErrNotText
	// SkillFileErrTooBig indicates content exceeds MaxSkillFileBytes.
	SkillFileErrTooBig
	// SkillFileErrSkillMD indicates an attempt to rename or delete SKILL.md.
	SkillFileErrSkillMD
	// SkillFileErrChanged indicates the file changed since it was opened.
	SkillFileErrChanged
	// SkillFileErrNotInstallable indicates the change would make the skill uninstallable.
	SkillFileErrNotInstallable
	// SkillFileErrIO indicates an underlying filesystem error.
	SkillFileErrIO
)

// SkillFileError explains why a skill file operation failed.
type SkillFileError struct {
	Kind    SkillFileErrorKind
	Detail  string
	Wrapped error
}

func (e *SkillFileError) Error() string {
	switch e.Kind {
	case SkillFileErrBadPath:
		return fmt.Sprintf("%s isn't an allowed path. Use a plain path inside the skill, such as scripts/run.sh (no .., no leading /, no name starting with a dot)", e.Detail)
	case SkillFileErrLink:
		return fmt.Sprintf("%s is a link. Only real files can be changed", e.Detail)
	case SkillFileErrMissing:
		return fmt.Sprintf("%s isn't in this skill any more", e.Detail)
	case SkillFileErrExists:
		return fmt.Sprintf("%s already exists in this skill", e.Detail)
	case SkillFileErrNotText:
		return fmt.Sprintf("%s isn't text (UTF-8 without NUL bytes), so it can't be edited here", e.Detail)
	case SkillFileErrTooBig:
		return fmt.Sprintf("%s would be over 256 KiB, the most the editor takes", e.Detail)
	case SkillFileErrSkillMD:
		return "SKILL.md can't be renamed or deleted: every skill needs one"
	case SkillFileErrChanged:
		return fmt.Sprintf("%s changed since you opened it. Your text is below; copy what you need and reload", e.Detail)
	case SkillFileErrNotInstallable:
		return fmt.Sprintf("Machines would stop installing this skill: %s", e.Detail)
	case SkillFileErrIO:
		return e.Detail
	}
	return e.Detail
}

// Unwrap returns the wrapped error, if any.
func (e *SkillFileError) Unwrap() error { return e.Wrapped }

// OpenedSkillFile holds a skill file opened for editing.
type OpenedSkillFile struct {
	Text       string
	Executable bool
	Hash       string
}

func skillFileFromLibrary(rel string, err error) *SkillFileError {
	var libErr *LibraryError
	if errors.As(err, &libErr) {
		switch libErr.Kind {
		case LibraryErrSymlink:
			return &SkillFileError{Kind: SkillFileErrLink, Detail: libErr.Detail, Wrapped: err}
		case LibraryErrBadPath:
			return &SkillFileError{Kind: SkillFileErrBadPath, Detail: rel, Wrapped: err}
		case LibraryErrMissing:
			return &SkillFileError{Kind: SkillFileErrMissing, Detail: rel, Wrapped: err}
		case LibraryErrExists:
			return &SkillFileError{Kind: SkillFileErrExists, Detail: rel, Wrapped: err}
		case LibraryErrTooBig, LibraryErrChanged, LibraryErrInvalid, LibraryErrIO:
			return &SkillFileError{Kind: SkillFileErrIO, Detail: libErr.Error(), Wrapped: err}
		}
	}
	return &SkillFileError{Kind: SkillFileErrIO, Detail: err.Error(), Wrapped: err}
}

// CheckSkillFilePath validates a skill-relative path (plain segments separated by '/',
// no leading/trailing '/', no '//', no '.', '..', hidden names, NUL, CR/LF, or '\').
func CheckSkillFilePath(rel string) error {
	if rel == "" || len(rel) > MaxSkillPathBytes ||
		strings.ContainsAny(rel, "\x00\\\r\n") ||
		strings.HasPrefix(rel, "/") || strings.HasSuffix(rel, "/") ||
		strings.Contains(rel, "//") {
		return &SkillFileError{Kind: SkillFileErrBadPath, Detail: rel}
	}
	for seg := range strings.SplitSeq(rel, "/") {
		if seg == "" || seg == "." || seg == ".." || strings.HasPrefix(seg, ".") {
			return &SkillFileError{Kind: SkillFileErrBadPath, Detail: rel}
		}
	}
	return nil
}

// CheckSkillFileText validates UTF-8 text without NUL bytes within MaxSkillFileBytes.
func CheckSkillFileText(rel, text string) error {
	if strings.ContainsRune(text, 0) {
		return &SkillFileError{Kind: SkillFileErrNotText, Detail: rel}
	}
	if len(text) > MaxSkillFileBytes {
		return &SkillFileError{Kind: SkillFileErrTooBig, Detail: rel}
	}
	return nil
}

func fullSkillFileRel(folder, file string) (string, error) {
	if _, err := checkRepoRel(folder); err != nil {
		return "", &SkillFileError{Kind: SkillFileErrBadPath, Detail: folder}
	}
	if err := CheckSkillFilePath(file); err != nil {
		return "", err
	}
	return folder + "/" + file, nil
}

func skillFilePart(at, rel, file string) string {
	folder := strings.TrimSuffix(rel, file)
	return strings.TrimPrefix(at, folder)
}

func lookSkillFile(root, rel, file string) (os.FileInfo, error) {
	dir, err := openRepoRoot(root)
	if err != nil {
		return nil, skillFileFromLibrary(file, err)
	}
	defer closeQuiet(dir)

	parts, err := checkRepoRel(rel)
	if err != nil {
		return nil, &SkillFileError{Kind: SkillFileErrBadPath, Detail: file}
	}
	if lErr := refuseLinksInRoot(dir, parts); lErr != nil {
		var libErr *LibraryError
		if errors.As(lErr, &libErr) && libErr.Kind == LibraryErrSymlink {
			return nil, &SkillFileError{Kind: SkillFileErrLink, Detail: skillFilePart(libErr.Detail, rel, file), Wrapped: lErr}
		}
		return nil, skillFileFromLibrary(file, lErr)
	}
	info, err := dir.Lstat(rel)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil //nolint:nilnil // absent skill file returns (nil, nil)
		}
		return nil, &SkillFileError{Kind: SkillFileErrIO, Detail: err.Error(), Wrapped: err}
	}
	return info, nil
}

func checkSkillFolder(root, folder string) error {
	dir, err := openRepoRoot(root)
	if err != nil {
		return skillFileFromLibrary(folder, err)
	}
	defer closeQuiet(dir)

	parts, err := checkRepoRel(folder)
	if err != nil {
		return &SkillFileError{Kind: SkillFileErrBadPath, Detail: folder}
	}
	if lErr := refuseLinksInRoot(dir, parts); lErr != nil {
		return skillFileFromLibrary(folder, lErr)
	}
	info, err := dir.Lstat(folder)
	if err != nil || !info.IsDir() {
		return &SkillFileError{Kind: SkillFileErrMissing, Detail: folder}
	}
	return nil
}

func existingSkillFile(root, folder, file string) (rel string, executable bool, err error) {
	if folderErr := checkSkillFolder(root, folder); folderErr != nil {
		return "", false, folderErr
	}
	rel, err = fullSkillFileRel(folder, file)
	if err != nil {
		return "", false, err
	}
	info, err := lookSkillFile(root, rel, file)
	if err != nil {
		return "", false, err
	}
	if info == nil {
		return "", false, &SkillFileError{Kind: SkillFileErrMissing, Detail: file}
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", false, &SkillFileError{Kind: SkillFileErrLink, Detail: file}
	}
	if !info.Mode().IsRegular() {
		return "", false, &SkillFileError{Kind: SkillFileErrMissing, Detail: file}
	}
	if info.Size() > MaxSkillFileBytes {
		return "", false, &SkillFileError{Kind: SkillFileErrTooBig, Detail: file}
	}
	return rel, info.Mode().Perm()&0o111 != 0, nil
}

func vacantSkillFile(root, folder, file string) (string, error) {
	if err := checkSkillFolder(root, folder); err != nil {
		return "", err
	}
	rel, err := fullSkillFileRel(folder, file)
	if err != nil {
		return "", err
	}
	parts := strings.Split(file, "/")
	at := folder
	for _, seg := range parts[:len(parts)-1] {
		at = at + "/" + seg
		info, lErr := lookSkillFile(root, at, file)
		if lErr != nil {
			return "", lErr
		}
		if info != nil && !info.IsDir() {
			return "", &SkillFileError{Kind: SkillFileErrBadPath, Detail: file}
		}
	}
	info, err := lookSkillFile(root, rel, file)
	if err != nil {
		return "", err
	}
	if info != nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return "", &SkillFileError{Kind: SkillFileErrLink, Detail: file}
		}
		return "", &SkillFileError{Kind: SkillFileErrExists, Detail: file}
	}
	return rel, nil
}

// ReadSkillFileText reads a text file inside folder of root for editing.
func ReadSkillFileText(root, folder, file string) (OpenedSkillFile, error) {
	rel, executable, err := existingSkillFile(root, folder, file)
	if err != nil {
		return OpenedSkillFile{}, err
	}
	dir, err := openRepoRoot(root)
	if err != nil {
		return OpenedSkillFile{}, skillFileFromLibrary(file, err)
	}
	defer closeQuiet(dir)

	data, err := dir.ReadFileCapped(rel, MaxSkillFileBytes)
	if err != nil {
		if errors.Is(err, safefs.ErrTooLarge) {
			return OpenedSkillFile{}, &SkillFileError{Kind: SkillFileErrTooBig, Detail: file, Wrapped: err}
		}
		if errors.Is(err, safefs.ErrSymlink) {
			return OpenedSkillFile{}, &SkillFileError{Kind: SkillFileErrLink, Detail: file, Wrapped: err}
		}
		return OpenedSkillFile{}, &SkillFileError{Kind: SkillFileErrIO, Detail: err.Error(), Wrapped: err}
	}
	if !utf8.Valid(data) {
		return OpenedSkillFile{}, &SkillFileError{Kind: SkillFileErrNotText, Detail: file}
	}
	text := string(data)
	if strings.ContainsRune(text, 0) {
		return OpenedSkillFile{}, &SkillFileError{Kind: SkillFileErrNotText, Detail: file}
	}
	return OpenedSkillFile{
		Text:       text,
		Executable: executable,
		Hash:       ContentHash(text),
	}, nil
}

func skillInstallable(root, folder string) error {
	return InstallableFolder(filepath.Join(root, filepath.FromSlash(folder)), SkillMDName, root)
}

func keepSkillInstallable(root, folder string, before bool) error {
	if err := skillInstallable(root, folder); err != nil && before {
		return &SkillFileError{Kind: SkillFileErrNotInstallable, Detail: err.Error(), Wrapped: err}
	}
	return nil
}

func pruneEmptySkillDirs(root, folder, rel string) {
	dir, err := openRepoRoot(root)
	if err != nil {
		return
	}
	defer closeQuiet(dir)

	at := path.Dir(rel)
	for at != "." && at != folder && strings.HasPrefix(at, folder+"/") {
		if rmErr := dir.Remove(at); rmErr != nil {
			break
		}
		at = path.Dir(at)
	}
}

// SaveSkillFile overwrites file inside folder of root if its content hash still
// matches expected, preserving its execute bit.
func SaveSkillFile(root, folder, file, text, expected string) error {
	if err := CheckSkillFileText(file, text); err != nil {
		return err
	}
	before := skillInstallable(root, folder) == nil
	opened, err := ReadSkillFileText(root, folder, file)
	if err != nil {
		return err
	}
	if opened.Hash != expected {
		return &SkillFileError{Kind: SkillFileErrChanged, Detail: file}
	}
	if opened.Text == text {
		return nil
	}
	rel, err := fullSkillFileRel(folder, file)
	if err != nil {
		return err
	}
	if err := WriteFileMode(root, rel, []byte(text), opened.Executable); err != nil {
		return skillFileFromLibrary(file, err)
	}
	return keepSkillInstallable(root, folder, before)
}

// CheckAddSkillFile validates adding file without writing.
func CheckAddSkillFile(root, folder, file, text string) error {
	if err := CheckSkillFileText(file, text); err != nil {
		return err
	}
	_, err := vacantSkillFile(root, folder, file)
	return err
}

// AddSkillFile creates a new non-executable text file inside folder of root.
func AddSkillFile(root, folder, file, text string) error {
	if err := CheckSkillFileText(file, text); err != nil {
		return err
	}
	before := skillInstallable(root, folder) == nil
	rel, err := vacantSkillFile(root, folder, file)
	if err != nil {
		return err
	}
	if err := WriteFileMode(root, rel, []byte(text), false); err != nil {
		return skillFileFromLibrary(file, err)
	}
	return keepSkillInstallable(root, folder, before)
}

// CheckRenameSkillFile validates renaming from to to without writing, returning
// whether from is executable.
func CheckRenameSkillFile(root, folder, from, to string) (bool, error) {
	if from == SkillMDName || to == SkillMDName {
		return false, &SkillFileError{Kind: SkillFileErrSkillMD}
	}
	_, executable, err := existingSkillFile(root, folder, from)
	if err != nil {
		return false, err
	}
	if from == to {
		return false, &SkillFileError{Kind: SkillFileErrExists, Detail: to}
	}
	if _, err := vacantSkillFile(root, folder, to); err != nil {
		return false, err
	}
	return executable, nil
}

// RenameSkillFile moves from to to inside folder of root, creating missing parent
// directories, pruning emptied ones, and keeping the execute bit.
func RenameSkillFile(root, folder, from, to string) error {
	if _, err := CheckRenameSkillFile(root, folder, from, to); err != nil {
		return err
	}
	before := skillInstallable(root, folder) == nil
	fromRel, err := fullSkillFileRel(folder, from)
	if err != nil {
		return err
	}
	toRel, err := fullSkillFileRel(folder, to)
	if err != nil {
		return err
	}
	dir, err := openRepoRoot(root)
	if err != nil {
		return skillFileFromLibrary(from, err)
	}
	defer closeQuiet(dir)

	if parent := path.Dir(toRel); parent != "." {
		if mkErr := dir.MkdirAll(parent, 0o755); mkErr != nil {
			return &SkillFileError{Kind: SkillFileErrIO, Detail: mkErr.Error(), Wrapped: mkErr}
		}
	}
	if _, err := vacantSkillFile(root, folder, to); err != nil {
		return err
	}
	if renErr := dir.Rename(fromRel, toRel); renErr != nil {
		return &SkillFileError{Kind: SkillFileErrIO, Detail: renErr.Error(), Wrapped: renErr}
	}
	pruneEmptySkillDirs(root, folder, fromRel)
	return keepSkillInstallable(root, folder, before)
}

// CheckDeleteSkillFile validates deleting file without writing.
func CheckDeleteSkillFile(root, folder, file string) error {
	if file == SkillMDName {
		return &SkillFileError{Kind: SkillFileErrSkillMD}
	}
	_, _, err := existingSkillFile(root, folder, file)
	return err
}

// DeleteSkillFile deletes file inside folder of root and prunes emptied subdirectories.
func DeleteSkillFile(root, folder, file string) error {
	if err := CheckDeleteSkillFile(root, folder, file); err != nil {
		return err
	}
	before := skillInstallable(root, folder) == nil
	rel, err := fullSkillFileRel(folder, file)
	if err != nil {
		return err
	}
	dir, err := openRepoRoot(root)
	if err != nil {
		return skillFileFromLibrary(file, err)
	}
	defer closeQuiet(dir)

	if rmErr := dir.Remove(rel); rmErr != nil {
		return &SkillFileError{Kind: SkillFileErrIO, Detail: rmErr.Error(), Wrapped: rmErr}
	}
	pruneEmptySkillDirs(root, folder, rel)
	return keepSkillInstallable(root, folder, before)
}

// SkillFilesTouched returns the repo-relative paths for files inside folder.
func SkillFilesTouched(folder string, files []string) []string {
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = folder + "/" + f
	}
	return out
}
