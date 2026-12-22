package client

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// LoadOverrides reads ~/.config/mixtape/overrides.toml, returning empty Overrides if absent.
func LoadOverrides(path string) (catalog.Overrides, error) {
	raw, err := safefs.ReadBoundedRegular(path, 256*1024)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return catalog.Overrides{}, nil
		}
		return catalog.Overrides{}, fmt.Errorf("can't read %s: %w", path, err)
	}
	doc, parseErr := parseSimpleTOMLStrict(string(raw))
	if parseErr != nil {
		return catalog.Overrides{}, fmt.Errorf("%s isn't valid: %w", path, parseErr)
	}
	skillsOff, err := doc.getStringSliceStrict("", "skills_off")
	if err != nil {
		return catalog.Overrides{}, fmt.Errorf("%s isn't valid: skills_off: %w", path, err)
	}
	hooksOff, err := doc.getStringSliceStrict("", "hooks_off")
	if err != nil {
		return catalog.Overrides{}, fmt.Errorf("%s isn't valid: hooks_off: %w", path, err)
	}
	out := catalog.Overrides{
		SkillsOff: skillsOff,
		HooksOff:  hooksOff,
	}
	slices.Sort(out.SkillsOff)
	out.SkillsOff = slices.Compact(out.SkillsOff)
	slices.Sort(out.HooksOff)
	out.HooksOff = slices.Compact(out.HooksOff)
	return out, nil
}

// SaveOverrides atomically writes ~/.config/mixtape/overrides.toml (0600),
// removing the file if overrides are empty.
func SaveOverrides(path string, ov catalog.Overrides) error {
	if ov.IsEmpty() {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("can't remove %s: %w", path, err)
		}
		return nil
	}
	var b strings.Builder
	b.WriteString("# Items turned off on this machine only (managed by mxtp).\n")
	if len(ov.SkillsOff) > 0 {
		sorted := slices.Clone(ov.SkillsOff)
		slices.Sort(sorted)
		sorted = slices.Compact(sorted)
		b.WriteString("skills_off = " + tomlStringSlice(sorted) + "\n")
	}
	if len(ov.HooksOff) > 0 {
		sorted := slices.Clone(ov.HooksOff)
		slices.Sort(sorted)
		sorted = slices.Compact(sorted)
		b.WriteString("hooks_off = " + tomlStringSlice(sorted) + "\n")
	}
	return writePrivateConfig(path, []byte(b.String()))
}

// ToggleOverride turns a skill or hook off (off=true) or back on (off=false) in ov.
func ToggleOverride(ov *catalog.Overrides, kind, name string, off bool) error {
	var list *[]string
	switch kind {
	case "skill":
		list = &ov.SkillsOff
	case "hook":
		list = &ov.HooksOff
	default:
		return fmt.Errorf("unknown override kind %q", kind)
	}
	if off {
		if !slices.Contains(*list, name) {
			*list = append(*list, name)
			slices.Sort(*list)
		}
	} else {
		*list = slices.DeleteFunc(*list, func(s string) bool { return s == name })
	}
	return nil
}

// ApplyOverrides removes locally disabled skills and hooks from desired.
func ApplyOverrides(ov catalog.Overrides, desired *Desired) {
	if desired == nil || ov.IsEmpty() {
		return
	}
	if len(ov.SkillsOff) > 0 {
		if desired.ExcludedSkills == nil {
			desired.ExcludedSkills = make(map[string]struct{})
		}
		desired.Skills = slices.DeleteFunc(desired.Skills, func(s DesiredSkill) bool {
			if slices.Contains(ov.SkillsOff, s.Name) {
				desired.ExcludedSkills[s.Name] = struct{}{}
				return true
			}
			return false
		})
	}
	if len(ov.HooksOff) > 0 {
		desired.Hooks = slices.DeleteFunc(desired.Hooks, func(h HookSpec) bool {
			return slices.Contains(ov.HooksOff, h.Hook.Name.String())
		})
	}
}
