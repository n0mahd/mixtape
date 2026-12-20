package harness

import "slices"

// Base indicates whether a switch file's paths are relative to Home or Repo.
type Base int

const (
	// BaseHome means paths are relative to the user's home directory.
	BaseHome Base = iota
	// BaseRepo means paths are relative to the repository root.
	BaseRepo
)

// SwitchFile describes where an agent stores per-skill switch overrides for a reach.
type SwitchFile struct {
	Base       Base
	Candidates []string
	Create     string
}

// SwitchFileFor returns where kind keeps skill switches at reach, if supported.
func SwitchFileFor(kind Kind, reach Reach) (SwitchFile, bool) {
	if reach == ReachCommands || reach == ReachAgents {
		return SwitchFile{}, false
	}
	one := func(base Base, file string) SwitchFile {
		return SwitchFile{
			Base:       base,
			Candidates: []string{file},
			Create:     file,
		}
	}
	switch kind {
	case HarnessClaudeCode:
		if reach == ReachHome {
			return one(BaseHome, ".claude/settings.json"), true
		}
		return one(BaseRepo, ".claude/settings.local.json"), true
	case HarnessCodex:
		return one(BaseHome, ".codex/config.toml"), true
	case HarnessOpenCode:
		if reach == ReachHome {
			return SwitchFile{
				Base: BaseHome,
				Candidates: []string{
					".config/opencode/opencode.jsonc",
					".config/opencode/opencode.json",
				},
				Create: ".config/opencode/opencode.jsonc",
			}, true
		}
	case HarnessPi:
		if reach == ReachHome {
			return one(BaseHome, ".pi/agent/settings.json"), true
		}
	case HarnessGemini:
		if reach == ReachHome {
			return one(BaseHome, ".gemini/settings.json"), true
		}
	case HarnessCopilot:
		if reach == ReachHome {
			return one(BaseHome, ".copilot/settings.json"), true
		}
	case HarnessAntigravity, HarnessAmp, HarnessMuse, HarnessGrok, HarnessCursor, HarnessKiro, HarnessT3, HarnessHerdr, HarnessClaudeDesktop:
	}
	return SwitchFile{}, false
}

// CanSwitchOff reports whether Mixtape can disable a skill for kind at reach.
func CanSwitchOff(kind Kind, reach Reach) bool {
	_, ok := SwitchFileFor(kind, reach)
	return ok
}

// SwitchOff identifies one skill that Mixtape wants switched off in a switch file.
type SwitchOff struct {
	Name    string
	Path    string
	HasPath bool
}

// SwitchOffNamed constructs a SwitchOff identified by name only.
func SwitchOffNamed(name string) SwitchOff {
	return SwitchOff{Name: name}
}

// SwitchOffAt constructs a SwitchOff identified by name and SKILL.md path.
func SwitchOffAt(name, path string) SwitchOff {
	return SwitchOff{Name: name, Path: path, HasPath: true}
}

// RenderSwitches rewrites one switch file so exactly off are disabled by Mixtape.
func RenderSwitches(kind Kind, reach Reach, current []byte, off []SwitchOff) (Change, error) {
	if !CanSwitchOff(kind, reach) {
		return Unchanged(), nil
	}
	// Filter to valid slugs, sort canonically, and deduplicate (matching Rust BTreeSet<SwitchOff>).
	valid := make([]SwitchOff, 0, len(off))
	names := make(map[string]struct{}, len(off))
	for _, s := range off {
		if _, err := NewSlug(s.Name); err != nil {
			continue
		}
		valid = append(valid, s)
		names[s.Name] = struct{}{}
	}
	slices.SortFunc(valid, compareSwitchOff)
	valid = slices.Compact(valid)

	switch kind {
	case HarnessClaudeCode:
		return renderClaudeSwitches(current, names)
	case HarnessCodex:
		return renderCodexSwitches(current, valid, reach)
	case HarnessOpenCode:
		return renderOpenCodeSwitches(current, names)
	case HarnessPi:
		return renderPiSwitches(current, names)
	case HarnessGemini:
		return renderListedSwitches(listedGemini, current, names)
	case HarnessCopilot:
		return renderListedSwitches(listedCopilot, current, names)
	case HarnessAntigravity, HarnessAmp, HarnessMuse, HarnessGrok, HarnessCursor, HarnessKiro, HarnessT3, HarnessHerdr, HarnessClaudeDesktop:
		return Unchanged(), nil
	}
	return Unchanged(), nil
}

func compareSwitchOff(a, b SwitchOff) int {
	if a.Name < b.Name {
		return -1
	}
	if a.Name > b.Name {
		return 1
	}
	if !a.HasPath && b.HasPath {
		return -1
	}
	if a.HasPath && !b.HasPath {
		return 1
	}
	if a.Path < b.Path {
		return -1
	}
	if a.Path > b.Path {
		return 1
	}
	return 0
}
