package catalog

import (
	"fmt"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/kernel"
)

// MaxEditBytes is the maximum file size Mixtape will save via the editor.
const MaxEditBytes = 512 * 1024

// EditTarget is the sealed sum type identifying an item the owner can edit by hand.
//
//sumtype:decl
type EditTarget interface {
	isEditTarget()
}

// EditSkill targets a skill's SKILL.md.
type EditSkill struct {
	Home SkillHome
	Name kernel.Slug
}

func (EditSkill) isEditTarget() {}

// EditMemory targets a store memory note.
type EditMemory struct {
	Name string
	File string
}

func (EditMemory) isEditTarget() {}

// EditInstructions targets a global or project instruction file.
type EditInstructions struct {
	Scope kernel.Scope
	File  string
}

func (EditInstructions) isEditTarget() {}

// RepoKind is the sealed sum type identifying which git repository an edit lands in.
//
//sumtype:decl
type RepoKind interface {
	isRepoKind()
	RequiredBranch() (string, bool)
	MayPush(pushSetting bool) bool
}

// RepoKnowledge is the private Knowledge repository.
type RepoKnowledge struct{}

func (RepoKnowledge) isRepoKind() {}

// RequiredBranch returns ("", false) for Knowledge.
func (RepoKnowledge) RequiredBranch() (string, bool) { return "", false }

// MayPush always returns false for Knowledge (pushed when an update is sent).
func (RepoKnowledge) MayPush(bool) bool { return false }

// RepoPublicSkills is the public Skills repository (never auto-pushed by Mixtape).
type RepoPublicSkills struct{}

func (RepoPublicSkills) isRepoKind() {}

// RequiredBranch returns ("", false) for PublicSkills.
func (RepoPublicSkills) RequiredBranch() (string, bool) { return "", false }

// MayPush always returns false for PublicSkills (Decision 0022).
func (RepoPublicSkills) MayPush(bool) bool { return false }

// RepoProject is a registered project repository (commits to "main").
type RepoProject struct{ Slug kernel.Slug }

func (RepoProject) isRepoKind() {}

// RequiredBranch returns ("main", true) for a registered project (Decision 0003).
func (RepoProject) RequiredBranch() (string, bool) { return "main", true }

// MayPush returns pushSetting for project repositories.
func (RepoProject) MayPush(pushSetting bool) bool { return pushSetting }

// EditRejectedKind categorizes why PrepareEdit rejected text.
type EditRejectedKind uint8

const (
	// EditErrTooLarge indicates text exceeded MaxEditBytes.
	EditErrTooLarge EditRejectedKind = iota + 1
	// EditErrUnclosedFrontmatter indicates a Markdown file has an unclosed --- block.
	EditErrUnclosedFrontmatter
	// EditErrBinary indicates text contains a NUL byte.
	EditErrBinary
)

// EditRejectedError explains why an editor save was refused.
type EditRejectedError struct {
	Kind EditRejectedKind
}

func (e EditRejectedError) Error() string {
	switch e.Kind {
	case EditErrTooLarge:
		return fmt.Sprintf("the file is larger than Mixtape saves (%d bytes)", MaxEditBytes)
	case EditErrUnclosedFrontmatter:
		return "the frontmatter block (---) is never closed"
	case EditErrBinary:
		return "the file contains a NUL byte"
	}
	return "edit rejected"
}

// PrepareEdit normalizes browser form text (CRLF/CR -> LF, single trailing newline)
// and validates size, NUL-freedom, and Markdown frontmatter closure.
func PrepareEdit(text string, markdown bool) (string, error) {
	out := strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	if strings.ContainsRune(out, '\x00') {
		return "", EditRejectedError{Kind: EditErrBinary}
	}
	for strings.HasSuffix(out, "\n\n") {
		out = out[:len(out)-1]
	}
	if out != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	if len(out) > MaxEditBytes {
		return "", EditRejectedError{Kind: EditErrTooLarge}
	}
	if markdown {
		if _, _, _, err := SplitFrontmatter(out); err != nil {
			return "", EditRejectedError{Kind: EditErrUnclosedFrontmatter}
		}
	}
	return out, nil
}
