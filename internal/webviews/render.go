package webviews

import (
	"bytes"
	"embed"
	"fmt"
	"html/template"
	"io"
	"net/url"
	"sort"
	"strings"
	"sync"

	"github.com/n0mahd/mixtape/internal/core/secret"
)

//go:embed templates/*.html
var embeddedTemplates embed.FS

// partialTemplates are the 21 reusable partial/fragment templates parsed into
// the shared base template set.
var partialTemplates = []string{
	"_confirm_remove.html",
	"_hook_proposal_row.html",
	"_risk_ack.html",
	"cookies_domains.html",
	"cookies_drawer.html",
	"flag_icon.html",
	"from_machines.html",
	"info_live_sync.html",
	"instruction_place.html",
	"machines_list.html",
	"outside_hooks.html",
	"outside_memory.html",
	"outside_skills.html",
	"problem_icon.html",
	"risk.html",
	"skill_drawer.html",
	"skill_drawer_fragment.html",
	"skill_files.html",
	"skill_place.html",
	"skill_row.html",
	"updates_button.html",
}

// pageTemplates are the 52 full-page templates extending base.html via base.Clone().
var pageTemplates = []string{
	"add_github.html",
	"app_confirm.html",
	"app_signin.html",
	"artifact.html",
	"artifacts.html",
	"artifacts_domains.html",
	"artifacts_off.html",
	"board.html",
	"compare.html",
	"confirm.html",
	"cookies.html",
	"cookies_off.html",
	"desktop_this_machine.html",
	"edit.html",
	"hook_form.html",
	"hooks.html",
	"instruction.html",
	"instruction_confirm.html",
	"instructions.html",
	"machines.html",
	"mcp.html",
	"mcp_activity.html",
	"mcp_approve.html",
	"mcp_bring_key.html",
	"mcp_connect.html",
	"mcp_form.html",
	"mcp_tools.html",
	"memory.html",
	"memory_confirm.html",
	"memory_page.html",
	"not_found.html",
	"oauth_authorize.html",
	"overview.html",
	"proposals.html",
	"send_check.html",
	"send_review.html",
	"settings.html",
	"signin.html",
	"skill.html",
	"skill_file.html",
	"skill_file_change.html",
	"skill_new.html",
	"skill_place_step.html",
	"skills.html",
	"subagent.html",
	"subagent_new.html",
	"subagents.html",
	"subagents_off.html",
	"tidy.html",
	"update.html",
	"updates.html",
	"updates_all.html",
}

// Engine holds all 74 precompiled html/template instances. Pages are compiled once
// via base.Clone() at startup; zero runtime parsing occurs per request.
type Engine struct {
	base     *template.Template
	pages    map[string]*template.Template
	partials map[string]struct{}
	allNames []string
}

var getDefaultEngine = sync.OnceValue(func() *Engine {
	eng, err := NewEngine()
	if err != nil {
		panic(fmt.Sprintf("webviews: failed to compile embedded templates: %v", err))
	}
	return eng
})

// DefaultEngine returns the process-wide precompiled Engine singleton.
func DefaultEngine() *Engine {
	eng := getDefaultEngine()
	if eng == nil {
		panic("webviews: default engine is nil")
	}
	return eng
}

// NewEngine compiles base.html, all 21 partials, and all 52 page templates (via
// base.Clone()) once with missingkey=error enabled.
func NewEngine() (*Engine, error) {
	base := template.New("base.html").Funcs(templateFuncs()).Option("missingkey=error")

	baseBytes, err := embeddedTemplates.ReadFile("templates/base.html")
	if err != nil {
		return nil, fmt.Errorf("read base.html: %w", err)
	}
	if _, err := base.Parse(string(baseBytes)); err != nil {
		return nil, fmt.Errorf("parse base.html: %w", err)
	}

	partials := make(map[string]struct{}, len(partialTemplates))
	for _, name := range partialTemplates {
		raw, err := embeddedTemplates.ReadFile("templates/" + name)
		if err != nil {
			return nil, fmt.Errorf("read partial %s: %w", name, err)
		}
		if _, err := base.Parse(string(raw)); err != nil {
			return nil, fmt.Errorf("parse partial %s: %w", name, err)
		}
		partials[name] = struct{}{}
	}

	pages := make(map[string]*template.Template, len(pageTemplates))
	for _, name := range pageTemplates {
		cloned, err := base.Clone()
		if err != nil {
			return nil, fmt.Errorf("clone base for %s: %w", name, err)
		}
		raw, err := embeddedTemplates.ReadFile("templates/" + name)
		if err != nil {
			return nil, fmt.Errorf("read page %s: %w", name, err)
		}
		if _, err := cloned.Parse(string(raw)); err != nil {
			return nil, fmt.Errorf("parse page %s: %w", name, err)
		}
		pages[name] = cloned
	}

	allNames := make([]string, 0, 1+len(partialTemplates)+len(pageTemplates))
	allNames = append(allNames, "base.html")
	allNames = append(allNames, partialTemplates...)
	allNames = append(allNames, pageTemplates...)
	sort.Strings(allNames)

	return &Engine{
		base:     base,
		pages:    pages,
		partials: partials,
		allNames: allNames,
	}, nil
}

// TemplateNames returns the sorted list of all 74 registered template filenames.
func (e *Engine) TemplateNames() []string {
	out := make([]string, len(e.allNames))
	copy(out, e.allNames)
	return out
}

// RenderPage executes a full-page template (extending base.html) into w.
func (e *Engine) RenderPage(w io.Writer, name string, data any) error {
	tmpl, ok := e.pages[name]
	if !ok {
		return fmt.Errorf("webviews: unknown page template %q", name)
	}
	return tmpl.ExecuteTemplate(w, "base.html", data)
}

// RenderPartial executes a standalone partial/fragment template (or base.html) into w.
func (e *Engine) RenderPartial(w io.Writer, name string, data any) error {
	if name == "base.html" {
		return e.base.ExecuteTemplate(w, "base.html", data)
	}
	if _, ok := e.partials[name]; !ok {
		return fmt.Errorf("webviews: unknown partial template %q", name)
	}
	return e.base.ExecuteTemplate(w, name, data)
}

// Render executes any of the 74 templates (page, partial, or base.html) into w.
func (e *Engine) Render(w io.Writer, name string, data any) error {
	if _, ok := e.pages[name]; ok {
		return e.RenderPage(w, name, data)
	}
	return e.RenderPartial(w, name, data)
}

// RenderString renders any of the 74 templates into a string.
func (e *Engine) RenderString(name string, data any) (string, error) {
	var buf bytes.Buffer
	if err := e.Render(&buf, name, data); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func templateFuncs() template.FuncMap {
	return template.FuncMap{
		"assetURL":    AssetURL,
		"breakable":   Breakable,
		"urlEncode":   url.QueryEscape,
		"lower":       strings.ToLower,
		"join":        strings.Join,
		"equalFold":   strings.EqualFold,
		"maskSecrets": secret.MaskSecrets,
		"add": func(a, b int) int {
			return a + b
		},
		"sub": func(a, b int) int {
			return a - b
		},
		"derefBool": func(b *bool) bool {
			return b != nil && *b
		},
		"riskAck": func(page Page, item Risk, back string, wrap bool) RiskAckData {
			return RiskAckData{
				Page:     page,
				RiskItem: item,
				RiskBack: back,
				RiskWrap: wrap,
			}
		},
		"riskPartial": func(page Page, risk Risk) RiskPartialData {
			return RiskPartialData{
				Page: page,
				Risk: risk,
			}
		},
		"skillRowData": func(page Page, v SkillsList, place ListPlace, auto AutoUpdatesList, r SkillRow) SkillRowData {
			return SkillRowData{
				Page:     page,
				V:        v,
				Place:    place,
				PlaceRow: place.Row(r.Href),
				Auto:     auto,
				R:        r,
			}
		},
		"skillPlaceData": func(page Page, p any) SkillPlaceData {
			switch val := p.(type) {
			case SkillPlace:
				return SkillPlaceData{Page: page, P: val}
			case *SkillPlace:
				if val != nil {
					return SkillPlaceData{Page: page, P: *val}
				}
				return SkillPlaceData{Page: page}
			default:
				return SkillPlaceData{Page: page}
			}
		},
		"instructionPlaceData": func(page Page, p InstructionPlace) InstructionPlaceData {
			return InstructionPlaceData{Page: page, P: p}
		},
		"hookProposalRowData": func(page Page, r ProposalRow, h *HookProposalDetails, back string) HookProposalRowData {
			var details HookProposalDetails
			if h != nil {
				details = *h
			}
			return HookProposalRowData{
				Page:         page,
				R:            r,
				H:            details,
				ProposalBack: back,
			}
		},
		"sendRemove": func(summary, action, csrf, prefix, name, suffix, submit, detailsCls, extraName, extraVal string) SendRemoveArgs {
			return SendRemoveArgs{
				Summary:    summary,
				Action:     action,
				CSRF:       csrf,
				Prefix:     prefix,
				Name:       name,
				Suffix:     suffix,
				Submit:     submit,
				DetailsCls: detailsCls,
				ExtraName:  extraName,
				ExtraVal:   extraVal,
			}
		},
		"confirmCancel": func(key, summary, action, csrf, prefix, name, suffix, submit, summaryCls, summaryTitle, summaryAria, confirmAttr, btnSize, submitCls, submitAria string, withError bool) ConfirmCancelArgs {
			return ConfirmCancelArgs{
				Key:          key,
				Summary:      summary,
				Action:       action,
				CSRF:         csrf,
				Prefix:       prefix,
				Name:         name,
				Suffix:       suffix,
				Submit:       submit,
				SummaryCls:   summaryCls,
				SummaryTitle: summaryTitle,
				SummaryAria:  summaryAria,
				ConfirmAttr:  confirmAttr,
				BtnSize:      btnSize,
				SubmitCls:    submitCls,
				SubmitAria:   submitAria,
				WithError:    withError,
			}
		},
	}
}
