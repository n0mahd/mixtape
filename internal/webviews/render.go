package webviews

import (
	"bytes"
	"embed"
	"fmt"
	"html/template"
	"io"
	"io/fs"
	"net/url"
	"sort"
	"strings"
	"sync"
	"text/template/parse"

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

// pageTemplates are the 56 full-page templates extending base.html via base.Clone().
var pageTemplates = []string{
	"add_github.html",
	"agent_detail.html",
	"agents.html",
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
	"recovery.html",
	"routine_detail.html",
	"routines.html",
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
	"tidy.html",
	"update.html",
	"updates.html",
	"updates_all.html",
}

const defaultPageCacheCap = 24

type cachedPage struct {
	name string
	tmpl *template.Template
}

// Engine renders all 72 embedded html/template views with minimal retained heap.
// base.html and the 21 partials are parsed once for RenderPartial; full-page
// templates are compiled on demand with only their transitively referenced
// partials and retained in a small bounded LRU cache.
type Engine struct {
	base         *template.Template
	pages        map[string]struct{}
	partials     map[string]struct{}
	partialFiles map[string]string
	partialRefs  map[string][]string
	allNames     []string

	cacheMu   sync.Mutex
	pageCache []cachedPage
	cacheCap  int
}

var getDefaultEngine = sync.OnceValue(func() *Engine {
	eng, err := NewEngine()
	if err != nil {
		panic(fmt.Sprintf("webviews: failed to compile embedded templates: %v", err))
	}
	return eng
})

// DefaultEngine returns the process-wide Engine singleton.
func DefaultEngine() *Engine {
	eng := getDefaultEngine()
	if eng == nil {
		panic("webviews: default engine is nil")
	}
	return eng
}

// NewEngine parses base.html and all 21 partials once with missingkey=error
// enabled and indexes the 54 page templates for lazy minimal-partial compilation.
func NewEngine() (*Engine, error) {
	base := template.New("base.html").Funcs(templateFuncs()).Option("missingkey=error")

	baseBytes, err := embeddedTemplates.ReadFile("templates/base.html")
	if err != nil {
		return nil, fmt.Errorf("read base.html: %w", err)
	}
	if _, err := base.Parse(string(baseBytes)); err != nil {
		return nil, fmt.Errorf("parse base.html: %w", err)
	}

	knownDefined := make(map[string]struct{}, len(partialTemplates)+8)
	for _, t := range base.Templates() {
		knownDefined[t.Name()] = struct{}{}
	}

	partials := make(map[string]struct{}, len(partialTemplates))
	partialFiles := make(map[string]string, len(partialTemplates)+4)
	partialRefs := make(map[string][]string, len(partialTemplates))
	for _, name := range partialTemplates {
		raw, err := embeddedTemplates.ReadFile("templates/" + name)
		if err != nil {
			return nil, fmt.Errorf("read partial %s: %w", name, err)
		}
		if _, err := base.Parse(string(raw)); err != nil {
			return nil, fmt.Errorf("parse partial %s: %w", name, err)
		}
		partials[name] = struct{}{}
		for _, t := range base.Templates() {
			tName := t.Name()
			if _, seen := knownDefined[tName]; !seen {
				knownDefined[tName] = struct{}{}
				partialFiles[tName] = name
				if t.Tree != nil && t.Tree.Root != nil {
					partialRefs[name] = appendTemplateRefs(partialRefs[name], t.Tree.Root)
				}
			}
		}
	}

	pages := make(map[string]struct{}, len(pageTemplates))
	for _, name := range pageTemplates {
		if _, err := fs.Stat(embeddedTemplates, "templates/"+name); err != nil {
			return nil, fmt.Errorf("stat page %s: %w", name, err)
		}
		pages[name] = struct{}{}
	}

	allNames := make([]string, 0, 1+len(partialTemplates)+len(pageTemplates))
	allNames = append(allNames, "base.html")
	allNames = append(allNames, partialTemplates...)
	allNames = append(allNames, pageTemplates...)
	sort.Strings(allNames)

	return &Engine{
		base:         base,
		pages:        pages,
		partials:     partials,
		partialFiles: partialFiles,
		partialRefs:  partialRefs,
		allNames:     allNames,
		pageCache:    make([]cachedPage, 0, defaultPageCacheCap),
		cacheCap:     defaultPageCacheCap,
	}, nil
}

// ValidateAllTemplates compiles all 54 page templates (plus verifies base.html
// and all 21 partials) with missingkey=error enabled, discarding temporary ASTs
// so they do not remain pinned in the page cache.
func (e *Engine) ValidateAllTemplates() error {
	for _, name := range pageTemplates {
		if _, err := e.compilePage(name); err != nil {
			return err
		}
	}
	return nil
}

// TemplateNames returns the sorted list of all 72 registered template filenames.
func (e *Engine) TemplateNames() []string {
	out := make([]string, len(e.allNames))
	copy(out, e.allNames)
	return out
}

// RenderPage executes a full-page template (extending base.html) into w.
func (e *Engine) RenderPage(w io.Writer, name string, data any) error {
	if _, ok := e.pages[name]; !ok {
		return fmt.Errorf("webviews: unknown page template %q", name)
	}
	tmpl, err := e.getOrCompilePage(name)
	if err != nil {
		return err
	}
	return tmpl.ExecuteTemplate(w, "base.html", data)
}

func (e *Engine) getOrCompilePage(name string) (*template.Template, error) {
	if tmpl := e.getCachedPage(name); tmpl != nil {
		return tmpl, nil
	}
	compiled, err := e.compilePage(name)
	if err != nil {
		return nil, err
	}
	return e.putCachedPage(name, compiled), nil
}

func (e *Engine) getCachedPage(name string) *template.Template {
	e.cacheMu.Lock()
	defer e.cacheMu.Unlock()
	for i := range e.pageCache {
		if e.pageCache[i].name == name {
			entry := e.pageCache[i]
			if i > 0 {
				copy(e.pageCache[1:i+1], e.pageCache[:i])
				e.pageCache[0] = entry
			}
			return entry.tmpl
		}
	}
	return nil
}

func (e *Engine) putCachedPage(name string, tmpl *template.Template) *template.Template {
	e.cacheMu.Lock()
	defer e.cacheMu.Unlock()
	for i := range e.pageCache {
		if e.pageCache[i].name == name {
			entry := e.pageCache[i]
			if i > 0 {
				copy(e.pageCache[1:i+1], e.pageCache[:i])
				e.pageCache[0] = entry
			}
			return entry.tmpl
		}
	}
	if e.cacheCap <= 0 {
		return tmpl
	}
	if len(e.pageCache) < e.cacheCap {
		e.pageCache = append(e.pageCache, cachedPage{})
	}
	copy(e.pageCache[1:], e.pageCache[:len(e.pageCache)-1])
	e.pageCache[0] = cachedPage{name: name, tmpl: tmpl}
	return tmpl
}

func (e *Engine) compilePage(name string) (*template.Template, error) {
	tmpl := template.New("base.html").Funcs(templateFuncs()).Option("missingkey=error")

	baseBytes, err := embeddedTemplates.ReadFile("templates/base.html")
	if err != nil {
		return nil, fmt.Errorf("read base.html: %w", err)
	}
	if _, err = tmpl.Parse(string(baseBytes)); err != nil {
		return nil, fmt.Errorf("parse base.html: %w", err)
	}

	raw, err := embeddedTemplates.ReadFile("templates/" + name)
	if err != nil {
		return nil, fmt.Errorf("read page %s: %w", name, err)
	}
	if _, err = tmpl.Parse(string(raw)); err != nil {
		return nil, fmt.Errorf("parse page %s: %w", name, err)
	}

	var refs []string
	for _, t := range tmpl.Templates() {
		if t.Tree != nil && t.Tree.Root != nil {
			refs = appendTemplateRefs(refs, t.Tree.Root)
		}
	}

	for _, partialName := range e.neededPartials(refs) {
		pRaw, readErr := embeddedTemplates.ReadFile("templates/" + partialName)
		if readErr != nil {
			return nil, fmt.Errorf("read partial %s for %s: %w", partialName, name, readErr)
		}
		if _, parseErr := tmpl.Parse(string(pRaw)); parseErr != nil {
			return nil, fmt.Errorf("parse partial %s for %s: %w", partialName, name, parseErr)
		}
	}

	return tmpl, nil
}

func (e *Engine) neededPartials(refs []string) []string {
	seenFiles := make(map[string]struct{})
	var queue []string
	for _, ref := range refs {
		if file, ok := e.partialFiles[ref]; ok {
			if _, exists := seenFiles[file]; !exists {
				seenFiles[file] = struct{}{}
				queue = append(queue, file)
			}
		}
	}
	for i := 0; i < len(queue); i++ {
		for _, ref := range e.partialRefs[queue[i]] {
			if file, ok := e.partialFiles[ref]; ok {
				if _, exists := seenFiles[file]; !exists {
					seenFiles[file] = struct{}{}
					queue = append(queue, file)
				}
			}
		}
	}
	sort.Strings(queue)
	return queue
}

func appendTemplateRefs(dst []string, node parse.Node) []string {
	if node == nil {
		return dst
	}
	switch n := node.(type) {
	case *parse.ListNode:
		if n == nil {
			return dst
		}
		for _, child := range n.Nodes {
			dst = appendTemplateRefs(dst, child)
		}
	case *parse.TemplateNode:
		if n != nil {
			dst = append(dst, n.Name)
		}
	case *parse.IfNode:
		if n != nil {
			dst = appendTemplateRefs(dst, n.List)
			dst = appendTemplateRefs(dst, n.ElseList)
		}
	case *parse.RangeNode:
		if n != nil {
			dst = appendTemplateRefs(dst, n.List)
			dst = appendTemplateRefs(dst, n.ElseList)
		}
	case *parse.WithNode:
		if n != nil {
			dst = appendTemplateRefs(dst, n.List)
			dst = appendTemplateRefs(dst, n.ElseList)
		}
	case *parse.BranchNode:
		if n != nil {
			dst = appendTemplateRefs(dst, n.List)
			dst = appendTemplateRefs(dst, n.ElseList)
		}
	}
	return dst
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

// Render executes any of the 72 templates (page, partial, or base.html) into w.
func (e *Engine) Render(w io.Writer, name string, data any) error {
	if _, ok := e.pages[name]; ok {
		return e.RenderPage(w, name, data)
	}
	return e.RenderPartial(w, name, data)
}

// RenderString renders any of the 72 templates into a string.
func (e *Engine) RenderString(name string, data any) (string, error) {
	var buf bytes.Buffer
	if err := e.Render(&buf, name, data); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func templateFuncs() template.FuncMap {
	return template.FuncMap{
		"assetURL": func(name string, base ...string) string {
			u := AssetURL(name)
			if len(base) > 0 && base[0] != "" {
				return Route(base[0], u)
			}
			return u
		},
		"route":                Route,
		"hubURL":               HubURL,
		"iconAllAgents":        func() template.HTML { return IconAllAgents },
		"safeArtifactHref":     SafeArtifactHref,
		"safeArtifactFrameSrc": SafeArtifactFrameSrc,
		"skillFilesWithBase": func(base string, f SkillFilesView) SkillFilesView {
			if f.Base == "" && base != "" {
				f.Base = NormalizeBase(base)
			}
			return f
		},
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
