//go:build unix

package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/harness"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// Hook file constants matching crates/mixtape-fs/src/hook_files.rs.
const (
	HooksDir           = "hooks"
	ProjectHooksDir    = ".agents/hooks"
	HookManifestName   = "hook.toml"
	MaxHookBytes       = 64 * 1024
	MaxHookTimeout     = 3600
	MaxHookDescription = 1024
)

// HookHarnesses returns all non-host harnesses whose layout has a hook config.
func HookHarnesses() []kernel.HarnessKind {
	var out []kernel.HarnessKind
	for _, l := range harness.Layouts() {
		if l.HasHookConfig && !l.Kind.IsHost() {
			out = append(out, harnessKindToKernel(l.Kind))
		}
	}
	return out
}

// HookFields holds the editable fields of a hook.toml manifest.
type HookFields struct {
	Description string
	Mode        catalog.HookMode
	Event       catalog.HookEvent
	Events      []catalog.HookEvent
	Matcher     *string
	Run         string
	Timeout     *uint32
	Harnesses   []kernel.HarnessKind
	Replaces    *string
	Machines    []string
	Enabled     bool
}

// HookFieldsOf constructs HookFields from a parsed HookManifest.
func HookFieldsOf(m catalog.HookManifest) HookFields {
	return HookFields{
		Description: m.Description,
		Mode:        m.Mode,
		Event:       m.Event,
		Events:      slices.Clone(m.Events),
		Matcher:     m.Matcher,
		Run:         m.Run,
		Timeout:     m.Timeout,
		Harnesses:   slices.Clone(m.Harnesses),
		Replaces:    m.Replaces,
		Machines:    slices.Clone(m.Machines),
		Enabled:     m.Enabled,
	}
}

func checkOneLine(what, text string, maxChars int) error {
	for _, r := range text {
		if r == '\n' || r == '\r' || unicode.IsControl(r) {
			return &userError{msg: fmt.Sprintf("Keep the %s to one line.", what)}
		}
	}
	if utf8.RuneCountInString(text) > maxChars {
		return &userError{msg: fmt.Sprintf("Keep the %s under %d characters.", what, maxChars)}
	}
	return nil
}

// CheckHookRun validates a hook script filename (plain ASCII alphanumeric/._-,
// non-hidden, <= 64 chars, not hook.toml).
func CheckHookRun(run string) error {
	plain := run != "" && len(run) <= 64 && !strings.HasPrefix(run, ".")
	if plain {
		for i := range len(run) {
			b := run[i]
			ok := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '.' || b == '_' || b == '-'
			if !ok {
				plain = false
				break
			}
		}
	}
	if !plain || run == HookManifestName {
		return &userError{msg: "The script is a file in the hook's folder, named with letters, digits, dots and hyphens, such as run.sh."}
	}
	return nil
}

// ParseHookManifest parses hook.toml text into catalog.HookManifest (defaulting Enabled=true).
func ParseHookManifest(text string) (catalog.HookManifest, error) {
	doc, err := parseTOML(text)
	if err != nil {
		return catalog.HookManifest{}, err
	}
	out := catalog.HookManifest{Enabled: true}
	var hasDesc, hasEvent, hasEvents, hasRun, onlyRetiredHarnesses bool
	for _, k := range doc.keys {
		v := doc.vals[k]
		switch k {
		case "description":
			s, ok := v.asString()
			if !ok {
				return catalog.HookManifest{}, errors.New("`description` must be a string")
			}
			out.Description = s
			hasDesc = true
		case "mode":
			s, ok := v.asString()
			if !ok {
				return catalog.HookManifest{}, errors.New("`mode` must be a string")
			}
			mode, modeErr := catalog.ParseHookMode(s)
			if modeErr != nil {
				return catalog.HookManifest{}, modeErr
			}
			out.Mode = mode
		case "event":
			s, ok := v.asString()
			if !ok {
				return catalog.HookManifest{}, errors.New("`event` must be a string")
			}
			ev, evErr := catalog.ParseHookEvent(s)
			if evErr != nil {
				return catalog.HookManifest{}, evErr
			}
			out.Event = ev
			hasEvent = true
		case "events":
			arr, ok := v.asArray()
			if !ok {
				return catalog.HookManifest{}, errors.New("`events` must be an array")
			}
			evs := make([]catalog.HookEvent, 0, len(arr))
			for _, elem := range arr {
				s, okS := elem.asString()
				if !okS {
					return catalog.HookManifest{}, errors.New("`events` entries must be strings")
				}
				ev, evErr := catalog.ParseHookEvent(s)
				if evErr != nil {
					return catalog.HookManifest{}, evErr
				}
				evs = append(evs, ev)
			}
			out.Events = evs
			hasEvents = true
		case "matcher":
			s, ok := v.asString()
			if !ok {
				return catalog.HookManifest{}, errors.New("`matcher` must be a string")
			}
			out.Matcher = &s
		case "run":
			s, ok := v.asString()
			if !ok {
				return catalog.HookManifest{}, errors.New("`run` must be a string")
			}
			out.Run = s
			hasRun = true
		case "timeout":
			n, ok := v.asInt()
			if !ok || n < 0 || n > int64(^uint32(0)) {
				return catalog.HookManifest{}, errors.New("`timeout` must be a positive integer")
			}
			t := uint32(n)
			out.Timeout = &t
		case "harnesses":
			arr, ok := v.asArray()
			if !ok {
				return catalog.HookManifest{}, errors.New("`harnesses` must be an array")
			}
			hs := make([]kernel.HarnessKind, 0, len(arr))
			for _, elem := range arr {
				s, okS := elem.asString()
				if !okS {
					return catalog.HookManifest{}, errors.New("`harnesses` entries must be strings")
				}
				if kernel.IsRetiredHarness(s) {
					continue
				}
				hk, hkErr := kernel.ParseHarnessKind(s)
				if hkErr != nil {
					return catalog.HookManifest{}, hkErr
				}
				hs = append(hs, hk)
			}
			if len(arr) > 0 && len(hs) == 0 {
				onlyRetiredHarnesses = true
			}
			out.Harnesses = hs
		case "replaces":
			s, ok := v.asString()
			if !ok {
				return catalog.HookManifest{}, errors.New("`replaces` must be a string")
			}
			out.Replaces = &s
		case "machines":
			arr, ok := v.asArray()
			if !ok {
				return catalog.HookManifest{}, errors.New("`machines` must be an array")
			}
			ms := make([]string, 0, len(arr))
			for _, elem := range arr {
				s, okS := elem.asString()
				if !okS {
					return catalog.HookManifest{}, errors.New("`machines` entries must be strings")
				}
				ms = append(ms, s)
			}
			out.Machines = ms
		case "enabled":
			b, ok := v.asBool()
			if !ok {
				return catalog.HookManifest{}, errors.New("`enabled` must be a boolean")
			}
			out.Enabled = b
		default:
			return catalog.HookManifest{}, fmt.Errorf("unknown field `%s`", k)
		}
	}
	if !hasDesc {
		return catalog.HookManifest{}, errors.New("missing field `description`")
	}
	if !hasRun {
		return catalog.HookManifest{}, errors.New("missing field `run`")
	}
	if out.IsCustom() {
		if hasEvent {
			return catalog.HookManifest{}, errors.New("custom hook cannot set `event`; use `events` instead")
		}
		if !hasEvents || len(out.Events) == 0 {
			return catalog.HookManifest{}, errors.New("custom hook requires non-empty `events`")
		}
		seen := make(map[catalog.HookEvent]struct{}, len(out.Events))
		for _, ev := range out.Events {
			if _, dup := seen[ev]; dup {
				return catalog.HookManifest{}, fmt.Errorf("duplicate event %q in `events`", ev.ID())
			}
			seen[ev] = struct{}{}
		}
		if out.Replaces != nil {
			return catalog.HookManifest{}, errors.New("custom hook cannot set `replaces`")
		}
		if out.Matcher != nil && strings.TrimSpace(*out.Matcher) != "" && !out.HasToolEvent() {
			return catalog.HookManifest{}, errors.New("`matcher` on a custom hook requires at least one tool event (`pre-tool-use` or `post-tool-use`) in `events`")
		}
	} else {
		if hasEvents {
			return catalog.HookManifest{}, errors.New(`events requires mode = "custom"`)
		}
		if !hasEvent {
			return catalog.HookManifest{}, errors.New("missing field `event`")
		}
	}
	if onlyRetiredHarnesses {
		out.Enabled = false
	}
	return out, nil
}

// HookManifestText validates fields and renders canonical hook.toml text, verifying
// exact round-trip parsing.
func HookManifestText(fields HookFields) (string, error) {
	if fields.Mode != "" {
		if _, err := catalog.ParseHookMode(string(fields.Mode)); err != nil {
			return "", &userError{msg: err.Error()}
		}
	}
	isCustom := fields.Mode == catalog.HookModeCustom

	desc := strings.TrimSpace(fields.Description)
	if desc == "" {
		return "", &userError{msg: "Add a one-line description of what the hook does."}
	}
	if err := checkOneLine("description", desc, MaxHookDescription); err != nil {
		return "", err
	}

	var canonicalEvents []catalog.HookEvent
	var matcher *string
	if isCustom {
		if len(fields.Events) == 0 {
			return "", &userError{msg: "Choose at least one event for a custom hook."}
		}
		seen := make(map[catalog.HookEvent]struct{}, len(fields.Events))
		for _, ev := range fields.Events {
			if _, err := catalog.ParseHookEvent(string(ev)); err != nil {
				return "", &userError{msg: err.Error()}
			}
			if _, dup := seen[ev]; dup {
				return "", &userError{msg: fmt.Sprintf("Event %q is listed more than once.", ev.ID())}
			}
			seen[ev] = struct{}{}
		}
		hasToolEvent := false
		for _, ev := range catalog.AllHookEvents() {
			if _, ok := seen[ev]; ok {
				canonicalEvents = append(canonicalEvents, ev)
				if ev.TakesMatcher() {
					hasToolEvent = true
				}
			}
		}
		if fields.Replaces != nil {
			return "", &userError{msg: "Custom hooks can't replace a single hand-made command entry."}
		}
		if fields.Matcher != nil {
			if m := strings.TrimSpace(*fields.Matcher); m != "" {
				if !hasToolEvent {
					return "", &userError{msg: "A matcher only applies when a custom hook includes a tool event (before or after a tool runs)."}
				}
				if err := checkOneLine("matcher", m, 200); err != nil {
					return "", err
				}
				matcher = &m
			}
		}
	} else {
		if len(fields.Events) > 0 {
			return "", &userError{msg: `events requires mode = "custom"`}
		}
		if fields.Matcher != nil {
			if m := strings.TrimSpace(*fields.Matcher); m != "" {
				if !fields.Event.TakesMatcher() {
					return "", &userError{msg: fmt.Sprintf("Only the tool events take a matcher; %q runs without one.", fields.Event.Label())}
				}
				if err := checkOneLine("matcher", m, 200); err != nil {
					return "", err
				}
				matcher = &m
			}
		}
	}

	if err := CheckHookRun(fields.Run); err != nil {
		return "", err
	}
	if fields.Timeout != nil && (*fields.Timeout == 0 || *fields.Timeout > MaxHookTimeout) {
		return "", &userError{msg: fmt.Sprintf("The timeout is in seconds, from 1 to %d.", MaxHookTimeout)}
	}
	var harnesses []kernel.HarnessKind
	if len(fields.Harnesses) > 0 {
		allowed := HookHarnesses()
		for _, hk := range fields.Harnesses {
			if !slices.Contains(allowed, hk) {
				return "", &userError{msg: fmt.Sprintf("Mixtape doesn't write %s's hooks.", hk.DisplayName())}
			}
		}
		harnesses = slices.Clone(fields.Harnesses)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "description = %s\n", formatTOMLBasicString(desc))
	if isCustom {
		fmt.Fprintf(&b, "mode = %q\n", catalog.HookModeCustom.ID())
		evIDs := make([]string, len(canonicalEvents))
		for i, ev := range canonicalEvents {
			evIDs[i] = formatTOMLBasicString(ev.ID())
		}
		fmt.Fprintf(&b, "events = [%s]\n", strings.Join(evIDs, ", "))
	} else {
		fmt.Fprintf(&b, "event = %q\n", fields.Event.ID())
	}
	if matcher != nil {
		fmt.Fprintf(&b, "matcher = %s\n", formatTOMLBasicString(*matcher))
	}
	fmt.Fprintf(&b, "run = %s\n", formatTOMLBasicString(fields.Run))
	if fields.Timeout != nil {
		fmt.Fprintf(&b, "timeout = %d\n", *fields.Timeout)
	}
	if len(harnesses) > 0 {
		ids := make([]string, len(harnesses))
		for i, hk := range harnesses {
			ids[i] = formatTOMLBasicString(hk.ID())
		}
		fmt.Fprintf(&b, "harnesses = [%s]\n", strings.Join(ids, ", "))
	}
	if !isCustom && fields.Replaces != nil {
		fmt.Fprintf(&b, "replaces = %s\n", formatTOMLBasicString(*fields.Replaces))
	}
	if len(fields.Machines) > 0 {
		names := make([]string, len(fields.Machines))
		for i, m := range fields.Machines {
			names[i] = formatTOMLBasicString(m)
		}
		fmt.Fprintf(&b, "machines = [%s]\n", strings.Join(names, ", "))
	}
	if !fields.Enabled {
		b.WriteString("enabled = false\n")
	}

	text := b.String()
	back, err := ParseHookManifest(text)
	if err != nil {
		return "", err
	}
	if isCustom {
		if back.Description != desc || back.Mode != catalog.HookModeCustom || !slices.Equal(back.Events, canonicalEvents) || back.Run != fields.Run || back.Enabled != fields.Enabled {
			return "", &userError{msg: "The manifest wouldn't read back as written."}
		}
	} else {
		if back.Description != desc || back.EffectiveMode() != catalog.HookModeStandard || back.Event != fields.Event || back.Run != fields.Run || back.Enabled != fields.Enabled {
			return "", &userError{msg: "The manifest wouldn't read back as written."}
		}
	}
	return text, nil
}

// CheckHookScript validates a hook script: starts with #!, <= MaxHookBytes, no NUL.
func CheckHookScript(text string) error {
	if !strings.HasPrefix(text, "#!") {
		return &userError{msg: "Start the script with a #! line, such as #!/bin/sh: machines run the file itself."}
	}
	if len(text) > MaxHookBytes {
		return &userError{msg: fmt.Sprintf("A hook's script is at most %d KB here.", MaxHookBytes/1024)}
	}
	if strings.ContainsRune(text, 0) {
		return &userError{msg: "The script holds a NUL character; it must be plain text."}
	}
	return nil
}

// HookFolderRel returns a Global hook's folder inside the knowledge repo.
func HookFolderRel(name kernel.Slug) string {
	return HookFolderRelIn(HooksDir, name)
}

// HookFolderRelIn returns a hook's folder inside hooksDir ("hooks" or ".agents/hooks").
func HookFolderRelIn(hooksDir string, name kernel.Slug) string {
	return hooksDir + "/" + string(name)
}

// LoadedHook is a hook loaded for editing.
type LoadedHook struct {
	Manifest      catalog.HookManifest
	ManifestText  string
	Script        string
	ScriptMissing bool
	Executable    bool
	Base          string
}

// HookBaseOf computes the combined concurrency hash of manifest and script text.
func HookBaseOf(manifest, script string) string {
	return ContentHash(fmt.Sprintf("%d\x00%s\x00%s", len(manifest), manifest, script))
}

func readSmallHookFile(path string) (text string, executable bool, found bool, err error) {
	info, lErr := os.Lstat(path)
	if lErr != nil {
		if errors.Is(lErr, os.ErrNotExist) {
			return "", false, false, nil
		}
		return "", false, false, lErr
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return "", false, false, errors.New("isn't a regular file")
	}
	if info.Size() > MaxHookBytes {
		return "", false, false, fmt.Errorf("is over %d KB", MaxHookBytes/1024)
	}
	data, rErr := safefs.ReadBoundedRegular(path, MaxHookBytes)
	if rErr != nil {
		return "", false, false, rErr
	}
	if !utf8.Valid(data) {
		return "", false, false, errors.New("isn't UTF-8 text")
	}
	return string(data), info.Mode().Perm()&0o111 != 0, true, nil
}

// ReadHook loads Global hook name from knowledge for editing, refusing symlinks.
func ReadHook(knowledge string, name kernel.Slug) (LoadedHook, error) {
	return ReadHookIn(knowledge, HooksDir, name)
}

// ReadHookIn loads hook name from root/<hooksDir>/<name>, refusing symlinks on
// any ancestor component, the hook folder, or any file inside it.
func ReadHookIn(root, hooksDir string, name kernel.Slug) (LoadedHook, error) {
	cur := root
	for seg := range strings.SplitSeq(filepath.ToSlash(hooksDir), "/") {
		if seg == "" || seg == "." {
			continue
		}
		cur = filepath.Join(cur, seg)
		if !IsRealDir(cur) {
			return LoadedHook{}, &userError{msg: fmt.Sprintf("%s/%s isn't a folder in Mixtape (or it is a link, which machines skip).", hooksDir, name)}
		}
	}
	folder := filepath.Join(cur, string(name))
	if !IsRealDir(folder) {
		return LoadedHook{}, &userError{msg: fmt.Sprintf("%s/%s isn't a folder in Mixtape (or it is a link, which machines skip).", hooksDir, name)}
	}
	links, err := LinksIn(folder)
	if err != nil {
		return LoadedHook{}, err
	}
	if len(links) > 0 {
		return LoadedHook{}, &userError{msg: fmt.Sprintf("%s/%s/%s is a link, so machines skip this hook. Replace the link with the file itself first.", hooksDir, name, links[0])}
	}
	manifestText, _, found, mErr := readSmallHookFile(filepath.Join(folder, HookManifestName))
	if mErr != nil {
		return LoadedHook{}, &userError{msg: fmt.Sprintf("%s/%s/%s %s.", hooksDir, name, HookManifestName, mErr)}
	}
	if !found {
		return LoadedHook{}, &userError{msg: fmt.Sprintf("%s/%s has no %s.", hooksDir, name, HookManifestName)}
	}
	manifest, err := ParseHookManifest(manifestText)
	if err != nil {
		return LoadedHook{}, fmt.Errorf("%s/%s/%s isn't valid: %w", hooksDir, name, HookManifestName, err)
	}
	if err := CheckHookRun(manifest.Run); err != nil {
		return LoadedHook{}, err
	}
	script, execBit, scriptFound, sErr := readSmallHookFile(filepath.Join(folder, manifest.Run))
	if sErr != nil {
		return LoadedHook{}, &userError{msg: fmt.Sprintf("%s/%s/%s %s.", hooksDir, name, manifest.Run, sErr)}
	}
	return LoadedHook{
		Manifest:      manifest,
		ManifestText:  manifestText,
		Script:        script,
		ScriptMissing: !scriptFound,
		Executable:    execBit,
		Base:          HookBaseOf(manifestText, script),
	}, nil
}
