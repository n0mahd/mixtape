package hubapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/dream"
	"github.com/n0mahd/mixtape/internal/safefs"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
)

const (
	// ConfirmDreamAction is the sensitive-action confirmation ID for Dreaming changes.
	ConfirmDreamAction = "dream_config"
	// MaxDreamRuns caps the number of recent dream run reports retained on disk.
	MaxDreamRuns = 10

	dreamRunsFile         = "dream-runs.json"
	dreamMaxFutureSkewSec = 300
	dreamMaxReportBody    = 16 * 1024
)

// DreamRuns persists the bounded recent dreaming run reports in
// `<stateDir>/dream-runs.json` (mode 0600, secret-masked).
type DreamRuns struct {
	store *webauth.JSONStore[[]dream.RunReport]
}

// OpenDreamRuns opens `<stateDir>/dream-runs.json`.
func OpenDreamRuns(stateDir string) *DreamRuns {
	file := webauth.NewJSONFile(filepath.Join(stateDir, dreamRunsFile))
	js := webauth.OpenJSONStoreOptional(file, []dream.RunReport(nil), func(src []dream.RunReport) []dream.RunReport {
		return append([]dream.RunReport(nil), src...)
	})
	cur := js.Get()
	if len(cur) > MaxDreamRuns {
		cur = cur[:MaxDreamRuns]
		ignoreErr(js.Write(cur))
	}
	return &DreamRuns{store: js}
}

// Record validates, bounds timestamp, secret-masks summary, and saves report.
func (dr *DreamRuns) Record(report dream.RunReport) error {
	return dr.recordAt(report, nowUnix())
}

func (dr *DreamRuns) recordAt(report dream.RunReport, now uint64) error {
	if err := report.Validate(); err != nil {
		return err
	}
	if report.At == 0 {
		return errors.New("run timestamp is required")
	}
	if report.At > now+dreamMaxFutureSkewSec {
		return errors.New("run timestamp is too far in the future")
	}
	report.Summary = dream.SanitizeSummary(report.Summary, dream.MaxSummaryBytes)
	err := dr.store.Update(func(cur *[]dream.RunReport) (bool, error) {
		next := make([]dream.RunReport, 0, len(*cur)+1)
		next = append(next, report)
		next = append(next, *cur...)
		sort.Slice(next, func(i, j int) bool { return next[i].At > next[j].At })
		if len(next) > MaxDreamRuns {
			next = next[:MaxDreamRuns]
		}
		*cur = next
		return true, nil
	})
	return err
}

// List returns all recent runs, newest first.
func (dr *DreamRuns) List() []dream.RunReport {
	runs := dr.store.Get()
	out := make([]dream.RunReport, len(runs))
	copy(out, runs)
	return out
}

// LastRun returns the most recent recorded run, if any.
func (dr *DreamRuns) LastRun() *dream.RunReport {
	runs := dr.store.Get()
	if len(runs) == 0 {
		return nil
	}
	cp := runs[0]
	return &cp
}

// LastDeepAt returns the timestamp of the most recent successful Deep run, if any.
func (dr *DreamRuns) LastDeepAt() *uint64 {
	for _, r := range dr.store.Get() {
		if r.OK && r.Mode == dream.ModeDeep {
			at := r.At
			return &at
		}
	}
	return nil
}

// ReadDreamConfig reads `mixtape/dream.toml` from Knowledge, defaulting to
// dream.DefaultConfig() when absent, unreadable, or invalid.
func ReadDreamConfig(knowledge string) dream.Config {
	data, err := safefs.ReadBoundedRegular(filepath.Join(knowledge, filepath.FromSlash(dream.File)), 64*1024)
	if err != nil {
		return dream.DefaultConfig()
	}
	cfg, ok := parseDreamTOML(string(data))
	if !ok || cfg.Validate() != nil {
		return dream.DefaultConfig()
	}
	return cfg
}

func parseDreamTOML(text string) (dream.Config, bool) {
	cfg := dream.DefaultConfig()
	section := ""
	for _, rawLine := range strings.Split(text, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.TrimSpace(line[1 : len(line)-1])
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key := strings.TrimSpace(k)
		val := strings.TrimSpace(v)
		// Strip inline comments outside quotes.
		if !strings.HasPrefix(val, `"`) {
			if idx := strings.IndexByte(val, '#'); idx >= 0 {
				val = strings.TrimSpace(val[:idx])
			}
		}
		unquote := func(s string) (string, bool) {
			u, err := strconv.Unquote(s)
			if err != nil {
				return "", false
			}
			return u, true
		}
		switch section {
		case "":
			switch key {
			case "enabled":
				if b, err := strconv.ParseBool(val); err == nil {
					cfg.Enabled = b
				}
			case "cadence":
				if s, sok := unquote(val); sok {
					if c, cok := dream.ParseCadence(s); cok {
						cfg.Cadence = c
					}
				}
			case "session_threshold":
				if n, err := strconv.ParseUint(val, 10, 32); err == nil {
					cfg.SessionThreshold = uint32(n)
				}
			case "deep_interval_days":
				if n, err := strconv.ParseUint(val, 10, 32); err == nil {
					cfg.DeepIntervalDays = uint32(n)
				}
			case "machine":
				if s, sok := unquote(val); sok && s != "" {
					cfg.Machine = &s
				}
			case "agent":
				if s, sok := unquote(val); sok {
					if a, aok := dream.ParseAgent(s); aok {
						cfg.Agent = &a
					}
				}
			}
		case "scopes":
			if s, sok := unquote(val); sok {
				if mode, mok := dream.ParseScopeMode(s); mok {
					switch key {
					case "memory":
						cfg.Scopes.Memory = mode
					case "instructions":
						cfg.Scopes.Instructions = mode
					case "skills":
						cfg.Scopes.Skills = mode
					}
				}
			}
		}
	}
	return cfg, true
}

func formatDreamTOML(cfg dream.Config) string {
	var b strings.Builder
	fmt.Fprintf(&b, "enabled = %t\n", cfg.Enabled)
	fmt.Fprintf(&b, "cadence = %q\n", string(cfg.Cadence))
	fmt.Fprintf(&b, "session_threshold = %d\n", cfg.SessionThreshold)
	fmt.Fprintf(&b, "deep_interval_days = %d\n", cfg.DeepIntervalDays)
	if cfg.Machine != nil && *cfg.Machine != "" {
		fmt.Fprintf(&b, "machine = %q\n", *cfg.Machine)
	}
	if cfg.Agent != nil && *cfg.Agent != "" {
		fmt.Fprintf(&b, "agent = %q\n", string(*cfg.Agent))
	}
	b.WriteString("\n[scopes]\n")
	fmt.Fprintf(&b, "memory = %q\n", string(cfg.Scopes.Memory))
	fmt.Fprintf(&b, "instructions = %q\n", string(cfg.Scopes.Instructions))
	fmt.Fprintf(&b, "skills = %q\n", string(cfg.Scopes.Skills))
	return b.String()
}

// SaveDreamConfig commits `mixtape/dream.toml` atomically to Knowledge.
func SaveDreamConfig(s *State, actor Actor, cfg dream.Config, previousEnabled bool) (store.ChangeOutcome, error) {
	if err := cfg.Validate(); err != nil {
		return store.ChangeOutcome{}, &ChangeError{Kind: ChangeErrRefused, Message: err.Error()}
	}
	root := s.Sources.Knowledge
	msg := "Update Dreaming policy"
	if !cfg.Enabled {
		msg = "Turn Dreaming off"
	} else if !previousEnabled {
		msg = "Turn Dreaming on"
	}
	repos := []store.RepoChange{{
		Kind:    catalog.RepoKnowledge{},
		Root:    root,
		Paths:   []string{dream.File},
		Message: msg,
	}}
	return CommitAs(s, actor, repos, func() error {
		dir := filepath.Join(root, "mixtape")
		if info, err := os.Lstat(dir); err == nil {
			if !info.IsDir() {
				return errors.New("mixtape/ isn't a folder")
			}
		} else if err := os.MkdirAll(dir, 0o750); err != nil {
			return err
		}
		text := formatDreamTOML(cfg)
		return safefs.WriteAtomicPath(filepath.Join(root, filepath.FromSlash(dream.File)), []byte(text), 0o644)
	})
}

// PatchString distinguishes an omitted JSON field from explicit null (Clear) or a string (Set).
type PatchString struct {
	Set   bool
	Value *string
}

// UnmarshalJSON implements json.Unmarshaler for three-state patch fields.
func (p *PatchString) UnmarshalJSON(data []byte) error {
	p.Set = true
	trimmed := bytes.TrimSpace(data)
	if bytes.Equal(trimmed, []byte("null")) {
		p.Value = nil
		return nil
	}
	var s string
	if err := json.Unmarshal(trimmed, &s); err != nil {
		return err
	}
	p.Value = &s
	return nil
}

// DreamScopesPatch carries optional 3-way scope updates (`off`/`suggest`/`on`).
type DreamScopesPatch struct {
	Memory       *string `json:"memory,omitempty"`
	Instructions *string `json:"instructions,omitempty"`
	Skills       *string `json:"skills,omitempty"`
}

// DreamAdminPatch is the JSON body for `PATCH /api/admin/dream`.
type DreamAdminPatch struct {
	Enabled          *bool             `json:"enabled,omitempty"`
	Cadence          *string           `json:"cadence,omitempty"`
	SessionThreshold *uint32           `json:"session_threshold,omitempty"`
	DeepIntervalDays *uint32           `json:"deep_interval_days,omitempty"`
	Machine          PatchString       `json:"machine,omitempty"`
	Agent            PatchString       `json:"agent,omitempty"`
	Scopes           *DreamScopesPatch `json:"scopes,omitempty"`
	Memory           *string           `json:"memory,omitempty"`
	Instructions     *string           `json:"instructions,omitempty"`
	Skills           *string           `json:"skills,omitempty"`
}

// ApplyDreamAdminPatch applies patch onto current, validating paired machines,
// agents, and 3-way Dreaming scopes.
func ApplyDreamAdminPatch(current dream.Config, patch DreamAdminPatch, paired []Client) (dream.Config, error) {
	next := current
	if patch.Enabled != nil {
		next.Enabled = *patch.Enabled
	}
	if patch.Cadence != nil {
		cad, ok := dream.ParseCadence(*patch.Cadence)
		if !ok {
			return dream.Config{}, errors.New("pick a valid Dreaming schedule (both, daily, weekly, sessions, manual)")
		}
		next.Cadence = cad
	}
	if patch.SessionThreshold != nil {
		next.SessionThreshold = *patch.SessionThreshold
	}
	if patch.DeepIntervalDays != nil {
		next.DeepIntervalDays = *patch.DeepIntervalDays
	}
	if patch.Machine.Set {
		if patch.Machine.Value == nil {
			next.Machine = nil
		} else {
			trimmed := strings.TrimSpace(*patch.Machine.Value)
			if trimmed == "" || trimmed == "__none__" || strings.EqualFold(trimmed, "none") {
				next.Machine = nil
			} else {
				matched := ""
				for _, cl := range paired {
					if strings.EqualFold(cl.Machine, trimmed) {
						matched = cl.Machine
						break
					}
				}
				if matched == "" {
					return dream.Config{}, errors.New("pick a paired machine for Dreaming")
				}
				next.Machine = &matched
			}
		}
	}
	if patch.Agent.Set {
		if patch.Agent.Value == nil {
			next.Agent = nil
		} else {
			trimmed := strings.TrimSpace(*patch.Agent.Value)
			if trimmed == "" || trimmed == "__none__" || strings.EqualFold(trimmed, "none") {
				next.Agent = nil
			} else {
				ag, ok := dream.ParseAgent(trimmed)
				if !ok {
					return dream.Config{}, errors.New("pick a supported Dreaming agent")
				}
				next.Agent = &ag
			}
		}
	}
	parseScope := func(raw *string, fallback dream.ScopeMode, label string) (dream.ScopeMode, error) {
		if raw == nil {
			return fallback, nil
		}
		trimmed := strings.TrimSpace(*raw)
		if trimmed == "" {
			return fallback, nil
		}
		m, ok := dream.ParseScopeMode(trimmed)
		if !ok {
			return "", fmt.Errorf("%s mode must be Off, Suggest, or On", label)
		}
		return m, nil
	}
	memRaw := patch.Memory
	if memRaw == nil && patch.Scopes != nil {
		memRaw = patch.Scopes.Memory
	}
	instRaw := patch.Instructions
	if instRaw == nil && patch.Scopes != nil {
		instRaw = patch.Scopes.Instructions
	}
	skillsRaw := patch.Skills
	if skillsRaw == nil && patch.Scopes != nil {
		skillsRaw = patch.Scopes.Skills
	}
	var err error
	if next.Scopes.Memory, err = parseScope(memRaw, current.Scopes.Memory, "Memory"); err != nil {
		return dream.Config{}, err
	}
	if next.Scopes.Instructions, err = parseScope(instRaw, current.Scopes.Instructions, "Instructions"); err != nil {
		return dream.Config{}, err
	}
	if next.Scopes.Skills, err = parseScope(skillsRaw, current.Scopes.Skills, "Skills"); err != nil {
		return dream.Config{}, err
	}
	if err := next.Validate(); err != nil {
		return dream.Config{}, err
	}
	return next, nil
}

// HandleAPIDreamStatus serves `GET /api/dream/status` for paired machines.
func (s *State) HandleAPIDreamStatus(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	if _, ok := s.Writer.Clients.Authenticate(r.Header); !ok {
		writePlain(w, http.StatusUnauthorized, "Unknown client token.\n")
		return
	}
	cfg := ReadDreamConfig(s.Sources.Knowledge)
	writeJSON(w, http.StatusOK, dream.Status{
		Enabled:          cfg.Enabled,
		Cadence:          cfg.Cadence,
		SessionThreshold: cfg.SessionThreshold,
		DeepIntervalDays: cfg.DeepIntervalDays,
		Machine:          cfg.Machine,
		Agent:            cfg.Agent,
		Scopes:           cfg.Scopes,
		LastRun:          s.Writer.DreamRuns.LastRun(),
		LastDeepAt:       s.Writer.DreamRuns.LastDeepAt(),
	})
}

// HandleAPIDreamReport serves `POST /api/dream/report` for paired machines.
func (s *State) HandleAPIDreamReport(w http.ResponseWriter, r *http.Request) {
	if s.Writer == nil {
		writePlain(w, http.StatusNotFound, "Not in the mixtape.\n")
		return
	}
	client, ok := s.Writer.Clients.Authenticate(r.Header)
	if !ok {
		writePlain(w, http.StatusUnauthorized, "Unknown client token.\n")
		return
	}
	var report dream.RunReport
	if err := decodeBoundedJSON(r, dreamMaxReportBody, &report); err != nil {
		if errors.Is(err, ErrBodyTooLarge) {
			writePlain(w, http.StatusRequestEntityTooLarge, "Dream report is too large.\n")
			return
		}
		writePlain(w, http.StatusBadRequest, "Invalid dream report JSON.\n")
		return
	}
	// Bind reported machine name to the authenticated paired machine.
	report.Machine = client.Machine
	if err := s.Writer.DreamRuns.Record(report); err != nil {
		writePlain(w, http.StatusBadRequest, err.Error()+"\n")
		return
	}
	s.UIEvents.Bump()
	w.WriteHeader(http.StatusNoContent)
}
