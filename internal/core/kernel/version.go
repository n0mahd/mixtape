package kernel

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// Version is a strict numeric MAJOR.MINOR.PATCH semantic version with an optional
// pre-release identifier (per SemVer 2.0). Build metadata is validated on parse
// and ignored during precedence comparison.
type Version struct {
	Major uint64
	Minor uint64
	Patch uint64
	Pre   string
}

// SemVer is an alias for Version matching Rust's SemVer naming.
type SemVer = Version

// String formats v as MAJOR.MINOR.PATCH or MAJOR.MINOR.PATCH-prerelease.
func (v Version) String() string {
	if v.Pre != "" {
		return fmt.Sprintf("%d.%d.%d-%s", v.Major, v.Minor, v.Patch, v.Pre)
	}
	return fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
}

// ResolveVersion chooses a non-empty stamped version (stripping surrounding whitespace
// and a single optional leading v/V), falling back to fallback otherwise.
func ResolveVersion(stamped, fallback string) string {
	trimmed := strings.TrimSpace(stamped)
	if rest, ok := strings.CutPrefix(trimmed, "v"); ok {
		trimmed = rest
	} else if rest, ok := strings.CutPrefix(trimmed, "V"); ok {
		trimmed = rest
	}
	if trimmed == "" {
		return fallback
	}
	return trimmed
}

// NormalizeVersionDisplay strips surrounding whitespace and a single optional leading
// v/V for consistent display version strings ("0.1.5").
func NormalizeVersionDisplay(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if rest, ok := strings.CutPrefix(trimmed, "v"); ok {
		return rest
	}
	if rest, ok := strings.CutPrefix(trimmed, "V"); ok {
		return rest
	}
	return trimmed
}

// ParseVersion parses a strict MAJOR.MINOR.PATCH[-prerelease][+build] SemVer 2.0 string,
// stripping an optional single leading 'v' or 'V'.
//
// Rejects whitespace, control characters, missing or extra core components, empty
// identifiers, leading zeros on multi-digit numeric core or numeric pre-release
// identifiers, and invalid pre-release/build characters.
func ParseVersion(raw string) (Version, bool) {
	if raw == "" {
		return Version{}, false
	}
	for _, r := range raw {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return Version{}, false
		}
	}
	withoutV := raw
	if rest, ok := strings.CutPrefix(withoutV, "v"); ok {
		withoutV = rest
	} else if rest, ok := strings.CutPrefix(withoutV, "V"); ok {
		withoutV = rest
	}

	withoutBuild := withoutV
	if head, build, hasBuild := strings.Cut(withoutV, "+"); hasBuild {
		if !isValidBuildMetadata(build) {
			return Version{}, false
		}
		withoutBuild = head
	}

	core := withoutBuild
	var pre string
	if c, p, hasPre := strings.Cut(withoutBuild, "-"); hasPre {
		if p == "" {
			return Version{}, false
		}
		for id := range strings.SplitSeq(p, ".") {
			if !isValidPrereleaseID(id) {
				return Version{}, false
			}
		}
		core = c
		pre = p
	}

	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return Version{}, false
	}
	major, okMajor := parseNumericPart(parts[0])
	minor, okMinor := parseNumericPart(parts[1])
	patch, okPatch := parseNumericPart(parts[2])
	if !okMajor || !okMinor || !okPatch {
		return Version{}, false
	}
	return Version{
		Major: major,
		Minor: minor,
		Patch: patch,
		Pre:   pre,
	}, true
}

// ParseSemVer is an alias for ParseVersion.
func ParseSemVer(raw string) (SemVer, bool) {
	return ParseVersion(raw)
}

func isValidBuildMetadata(b string) bool {
	if b == "" {
		return false
	}
	for id := range strings.SplitSeq(b, ".") {
		if id == "" || !allASCIIAlnumOrHyphen(id) {
			return false
		}
	}
	return true
}

func allASCIIAlnumOrHyphen(s string) bool {
	for i := range len(s) {
		c := s[i]
		ok := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '-'
		if !ok {
			return false
		}
	}
	return true
}

func allASCIIDigits(s string) bool {
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isValidPrereleaseID(id string) bool {
	if id == "" || !allASCIIAlnumOrHyphen(id) {
		return false
	}
	if allASCIIDigits(id) {
		return len(id) <= 1 || id[0] != '0'
	}
	return true
}

func parseNumericPart(part string) (uint64, bool) {
	if part == "" || !allASCIIDigits(part) {
		return 0, false
	}
	if len(part) > 1 && part[0] == '0' {
		return 0, false
	}
	v, err := strconv.ParseUint(part, 10, 64)
	if err != nil {
		return 0, false
	}
	return v, true
}

func comparePrerelease(a, b string) int {
	aIDs := strings.Split(a, ".")
	bIDs := strings.Split(b, ".")
	minLen := min(len(aIDs), len(bIDs))
	for i := range minLen {
		ai, bi := aIDs[i], bIDs[i]
		an, aNum := parseNumericPart(ai)
		bn, bNum := parseNumericPart(bi)
		var ord int
		switch {
		case aNum && bNum:
			ord = cmp.Compare(an, bn)
		case aNum && !bNum:
			ord = -1
		case !aNum && bNum:
			ord = 1
		default:
			ord = strings.Compare(ai, bi)
		}
		if ord != 0 {
			return ord
		}
	}
	return cmp.Compare(len(aIDs), len(bIDs))
}

// Compare compares v and other according to SemVer 2.0 precedence rules,
// returning -1, 0, or +1.
func (v Version) Compare(other Version) int {
	if ord := cmp.Compare(v.Major, other.Major); ord != 0 {
		return ord
	}
	if ord := cmp.Compare(v.Minor, other.Minor); ord != 0 {
		return ord
	}
	if ord := cmp.Compare(v.Patch, other.Patch); ord != 0 {
		return ord
	}
	switch {
	case v.Pre == "" && other.Pre == "":
		return 0
	case v.Pre == "" && other.Pre != "":
		return 1
	case v.Pre != "" && other.Pre == "":
		return -1
	default:
		return comparePrerelease(v.Pre, other.Pre)
	}
}

// IsNewer returns true iff both current and candidate parse as valid SemVer 2.0
// strings and candidate is strictly newer than current (equal or older tags never
// offer a downgrade).
func IsNewer(current, candidate string) bool {
	cur, okCur := ParseVersion(current)
	cand, okCand := ParseVersion(candidate)
	if !okCur || !okCand {
		return false
	}
	return cand.Compare(cur) > 0
}
