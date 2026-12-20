package harness

import (
	"slices"
	"strings"
)

// SkillEntryKind classifies what sits at <skills folder>/<name>.
type SkillEntryKind int

const (
	// SkillEntryLink is a symlink whose target exists.
	SkillEntryLink SkillEntryKind = iota
	// SkillEntryBrokenLink is a symlink whose target is missing.
	SkillEntryBrokenLink
	// SkillEntryDir is a real directory.
	SkillEntryDir
	// SkillEntryDirDigest is a real directory whose contents were fingerprinted.
	SkillEntryDirDigest
	// SkillEntryFile is a regular file or anything else that isn't a symlink.
	SkillEntryFile
)

// SkillEntry describes what currently sits at a skill's name inside a skills folder.
type SkillEntry struct {
	Kind   SkillEntryKind
	Target string
	Digest string
}

// SkillOpKind classifies a planned skill-link operation.
type SkillOpKind int

const (
	// SkillOpCreateLink creates a new symlink.
	SkillOpCreateLink SkillOpKind = iota
	// SkillOpReplaceLink repoints an existing Mixtape symlink.
	SkillOpReplaceLink
	// SkillOpRemoveLink removes a retired Mixtape symlink.
	SkillOpRemoveLink
	// SkillOpAdoptDir replaces an exact copy directory with a Mixtape symlink.
	SkillOpAdoptDir
)

// SkillOp is one planned symlink mutation in a harness skills folder.
type SkillOp struct {
	Kind   SkillOpKind
	Name   string
	Target string
	From   string
	To     string
	Digest string
}

// SkillConflictKind classifies why Mixtape skipped placing a skill link.
type SkillConflictKind int

const (
	// SkillConflictNotALink means a real file or directory occupies the name.
	SkillConflictNotALink SkillConflictKind = iota
	// SkillConflictForeignLink means a symlink points outside Mixtape's managed roots.
	SkillConflictForeignLink
	// SkillConflictSourceOutsideRoots means the desired source is outside managed roots.
	SkillConflictSourceOutsideRoots
)

// SkillConflict reports an entry Mixtape refused to overwrite.
type SkillConflict struct {
	Kind   SkillConflictKind
	Name   string
	Target string
	Source string
}

// SkillPlan holds the ordered operations and conflicts for one skills folder.
type SkillPlan struct {
	Ops       []SkillOp
	Conflicts []SkillConflict
}

// PlanSkillLinks computes the symlink operations to reconcile folder with desired skills.
func PlanSkillLinks(
	folder string,
	current map[string]SkillEntry,
	desired map[string]string,
	managedRoots []string,
) SkillPlan {
	return PlanSkillLinksAdopting(folder, current, desired, nil, managedRoots)
}

// PlanSkillLinksAdopting behaves like PlanSkillLinks, additionally adopting any real
// directory whose DirDigest matches sourceDigests[name] when the source is inside managedRoots.
func PlanSkillLinksAdopting(
	folder string,
	current map[string]SkillEntry,
	desired map[string]string,
	sourceDigests map[string]string,
	managedRoots []string,
) SkillPlan {
	normRoots := make([]string, len(managedRoots))
	for i, r := range managedRoots {
		normRoots[i] = normalizePath(r)
	}
	managed := func(p string) bool {
		for _, r := range normRoots {
			if pathHasComponentPrefix(p, r) {
				return true
			}
		}
		return false
	}

	var plan SkillPlan

	currentNames := make([]string, 0, len(current))
	for k := range current {
		currentNames = append(currentNames, k)
	}
	slices.Sort(currentNames)

	for _, name := range currentNames {
		entry := current[name]
		var target string
		switch entry.Kind {
		case SkillEntryLink, SkillEntryBrokenLink:
			target = normalizePath(pathJoin(folder, entry.Target))
		case SkillEntryDirDigest:
			if srcRaw, want := desired[name]; want {
				src := normalizePath(srcRaw)
				if d, hasD := sourceDigests[name]; managed(src) && hasD && d == entry.Digest {
					plan.Ops = append(plan.Ops, SkillOp{
						Kind:   SkillOpAdoptDir,
						Name:   name,
						Target: src,
						Digest: entry.Digest,
					})
				} else {
					plan.Conflicts = append(plan.Conflicts, SkillConflict{
						Kind: SkillConflictNotALink,
						Name: name,
					})
				}
			}
			continue
		case SkillEntryDir, SkillEntryFile:
			if _, want := desired[name]; want {
				plan.Conflicts = append(plan.Conflicts, SkillConflict{
					Kind: SkillConflictNotALink,
					Name: name,
				})
			}
			continue
		}

		if !managed(target) {
			if _, want := desired[name]; want {
				plan.Conflicts = append(plan.Conflicts, SkillConflict{
					Kind:   SkillConflictForeignLink,
					Name:   name,
					Target: target,
				})
			}
			continue
		}
		srcRaw, want := desired[name]
		if !want {
			plan.Ops = append(plan.Ops, SkillOp{
				Kind:   SkillOpRemoveLink,
				Name:   name,
				Target: target,
			})
			continue
		}
		src := normalizePath(srcRaw)
		if !managed(src) || src == target {
			continue
		}
		plan.Ops = append(plan.Ops, SkillOp{
			Kind: SkillOpReplaceLink,
			Name: name,
			From: target,
			To:   src,
		})
	}

	desiredNames := make([]string, 0, len(desired))
	for k := range desired {
		desiredNames = append(desiredNames, k)
	}
	slices.Sort(desiredNames)

	for _, name := range desiredNames {
		src := normalizePath(desired[name])
		if !managed(src) {
			plan.Conflicts = append(plan.Conflicts, SkillConflict{
				Kind:   SkillConflictSourceOutsideRoots,
				Name:   name,
				Source: src,
			})
		} else if _, exists := current[name]; !exists {
			plan.Ops = append(plan.Ops, SkillOp{
				Kind:   SkillOpCreateLink,
				Name:   name,
				Target: src,
			})
		}
	}

	return plan
}

// StartsByItself reports whether a path inside a skill folder (relative path segments)
// is auto-executed by a harness (.claude-plugin/..., .mcp.json, or hooks/hooks.json).
func StartsByItself(parts []string) bool {
	if len(parts) == 0 {
		return false
	}
	if strings.EqualFold(parts[0], ".claude-plugin") {
		return true
	}
	if len(parts) == 1 {
		return strings.EqualFold(parts[0], ".mcp.json")
	}
	if len(parts) == 2 {
		return strings.EqualFold(parts[0], "hooks") && strings.EqualFold(parts[1], "hooks.json")
	}
	return false
}

// Pure POSIX path utilities matching Rust's Path::join / Path::parent / Path::starts_with / normalize.

func pathJoin(base, rel string) string {
	if rel == "" {
		return base
	}
	if strings.HasPrefix(rel, "/") || base == "" {
		return rel
	}
	return strings.TrimRight(base, "/") + "/" + rel
}

func pathParent(p string) string {
	trimmed := strings.TrimRight(p, "/")
	if trimmed == "" {
		return "/"
	}
	idx := strings.LastIndexByte(trimmed, '/')
	if idx < 0 {
		return ""
	}
	if idx == 0 {
		return "/"
	}
	return trimmed[:idx]
}

func normalizePath(p string) string {
	abs := strings.HasPrefix(p, "/")
	var stack []string
	for seg := range strings.SplitSeq(p, "/") {
		switch seg {
		case "", ".":
		case "..":
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		default:
			stack = append(stack, seg)
		}
	}
	if abs {
		if len(stack) == 0 {
			return "/"
		}
		return "/" + strings.Join(stack, "/")
	}
	return strings.Join(stack, "/")
}

func pathHasComponentPrefix(p, prefix string) bool {
	if p == prefix {
		return true
	}
	if prefix == "/" {
		return strings.HasPrefix(p, "/")
	}
	if prefix == "" {
		return !strings.HasPrefix(p, "/")
	}
	return strings.HasPrefix(p, prefix+"/")
}
