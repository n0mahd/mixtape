package client

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/n0mahd/mixtape/internal/cookies"
	"github.com/n0mahd/mixtape/internal/core/artifacts"
	"github.com/n0mahd/mixtape/internal/overlay"
	"github.com/n0mahd/mixtape/internal/relay"
	"github.com/n0mahd/mixtape/internal/safefs"
)

// AdminNouns lists the Hub admin CLI nouns backed by /api/admin/*.
var AdminNouns = []string{
	"skills",
	"instructions",
	"memory",
	"hooks",
	"mcp",
	"subagents",
	"artifacts",
	"review",
	"proposals",
	"machines",
	"projects",
	"cookies",
	"settings",
	"sync",
	"board",
	"agents",
	"routines",
}

// AdminUsage documents the Hub CLI nouns and local integration commands.
const AdminUsage = `  mxtp skills list|show|add|edit|toggle|machines|scope|outside|import|propose|updates|remove
  mxtp instructions list|show|set|agents|claude-mode|outside|import|propose
  mxtp memory list|show|set|outside|import|propose|remove
  mxtp hooks list|show|enable|disable|remove|import|propose
  mxtp mcp list|remove|import|propose|activity|secrets list|set|remove
  mxtp subagents list|outside|import|propose
  mxtp artifacts publish|import|list|show|versions|promote|rollback|export|pull|comments|reply|share|shares|unshare|visibility|domains|delete|restore
  mxtp review list|bring-in
  mxtp proposals list|approve|decline
  mxtp machines [list]|add <user@host>|track <name>|remove <name-or-id>
  mxtp projects [list]
  mxtp settings show|set|artifacts on|off
  mxtp sync status|pause|lock
  mxtp cookies enable|disable|status|doctor|sync|discover|launch|browser-mcp|list|revoke|off|revoke-all
  mxtp board status|reply|signal|resume|withdraw|context|previews|actions|remote-actions|sync
  mxtp agents list|show|connect|discovered|import-discovered|probe|sync|migrate|migrate-undo|export|push|remove
  mxtp routines list|show|sync|remove
  mxtp t3-overlay enable|disable|status|serve
  mxtp herdr-overlay enable|disable|status
  mxtp themes status|apply|remove
  mxtp relay --domain <domain> --tokens <tokens.toml> [--bind 127.0.0.1:8443]
  mxtp gateway status`

var adminValueFlags = []string{
	"--project", "--file", "--name", "--agent", "--projects",
	"--push-after-save", "--auto-update", "--scope", "--domain", "--path",
	"--slug", "--title", "--message", "--version", "--out", "--label",
	"--expires", "--target", "--q", "--server", "--machine", "--verdict",
	"--data-dir", "--workspace-dir", "--provider", "--display-name",
	"--endpoint", "--secret-key", "--external-id", "--model",
	"--provider-name", "--poll-interval", "--mode", "--source", "--t3-dir",
	"--target-slug", "--categories", "--plan-hash",
}

type parsedAdminArgs struct {
	words  []string
	values map[string]string
	flags  map[string]bool
}

func parseAdminArgs(raw []string) (parsedAdminArgs, error) {
	a := parsedAdminArgs{
		values: make(map[string]string),
		flags:  make(map[string]bool),
	}
	for i := 0; i < len(raw); i++ {
		w := raw[i]
		if k, v, hasEq := strings.Cut(w, "="); hasEq && slices.Contains(adminValueFlags, k) {
			a.values[k] = v
			continue
		}
		if slices.Contains(adminValueFlags, w) {
			if i+1 >= len(raw) {
				return a, fmt.Errorf("%s needs a value", w)
			}
			a.values[w] = raw[i+1]
			i++
			continue
		}
		if strings.HasPrefix(w, "--") {
			a.flags[w] = true
			continue
		}
		a.words = append(a.words, w)
	}
	return a, nil
}

func (a parsedAdminArgs) word(i int) string {
	if i < len(a.words) {
		return a.words[i]
	}
	return ""
}

func (a parsedAdminArgs) isJSON() bool { return a.flags["--json"] }

func safeSeg(raw, what string) (string, error) {
	if raw == "" || raw == "." || len(raw) > 256 || strings.Contains(raw, "..") {
		return "", fmt.Errorf("%q isn't a %s name", raw, what)
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.'
		if !ok {
			return "", fmt.Errorf("%q isn't a %s name", raw, what)
		}
	}
	return raw, nil
}

func safePath(raw, what string) (string, error) {
	if raw == "" || len(raw) > 256 {
		return "", fmt.Errorf("%q isn't a %s path", raw, what)
	}
	for _, seg := range strings.Split(raw, "/") {
		if _, err := safeSeg(seg, what); err != nil {
			return "", fmt.Errorf("%q isn't a %s path", raw, what)
		}
	}
	return raw, nil
}

func writeLine(w io.Writer, s string) {
	if _, err := fmt.Fprintln(w, s); err != nil {
		_ = err
	}
}

func writeFmt(w io.Writer, format string, args ...any) {
	if _, err := fmt.Fprintf(w, format, args...); err != nil {
		_ = err
	}
}

func writePrettyJSON(w io.Writer, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	writeLine(w, string(data))
	return nil
}

type adminRunner struct {
	http   *HubHTTPClient
	hub    string
	token  SecretString
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer
}

func (r *adminRunner) printResp(a parsedAdminArgs, v map[string]any, fallback string) error {
	if a.isJSON() {
		return writePrettyJSON(r.stdout, v)
	}
	if msg, ok := v["message"].(string); ok && msg != "" {
		writeLine(r.stdout, msg)
		if reasons, okR := v["reasons"].([]any); okR {
			for _, reason := range reasons {
				if rs, okS := reason.(string); okS {
					writeFmt(r.stderr, "  needs your passkey: %s\n", rs)
				}
			}
		}
		return nil
	}
	if fallback != "" {
		writeLine(r.stdout, fallback)
		return nil
	}
	return writePrettyJSON(r.stdout, v)
}

func (r *adminRunner) readTextSource(src string) (string, error) {
	if src == "-" {
		data, err := io.ReadAll(io.LimitReader(r.stdin, 2*1024*1024))
		if err != nil {
			return "", err
		}
		return string(data), nil
	}
	data, err := safefs.ReadBoundedRegular(src, 2*1024*1024)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// RunAdminNoun executes one of the Hub admin CLI nouns via /api/admin/*.
func RunAdminNoun(ctx context.Context, httpClient *HubHTTPClient, hub string, token SecretString, noun string, raw []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if isHelpRequest(raw) && printNounHelp(stdout, noun, raw) {
		return nil
	}
	if httpClient == nil {
		httpClient = defaultHubHTTP
	}
	r := &adminRunner{
		http:   httpClient,
		hub:    hub,
		token:  token,
		stdin:  stdin,
		stdout: stdout,
		stderr: stderr,
	}
	if noun == "skills" && len(raw) > 0 && raw[0] == "machines" {
		return r.runSkillsMachinesRaw(ctx, raw[1:])
	}
	if noun == "instructions" && len(raw) > 0 && raw[0] == "agents" {
		return r.runInstructionsAgentsRaw(ctx, raw[1:])
	}
	if noun == "board" {
		return r.runBoardRaw(ctx, raw)
	}
	a, err := parseAdminArgs(raw)
	if err != nil {
		return err
	}
	verb := a.word(0)
	switch noun {
	case "skills":
		return r.runSkills(ctx, a, verb)
	case "instructions":
		return r.runInstructions(ctx, a, verb)
	case "memory":
		return r.runMemory(ctx, a, verb)
	case "hooks":
		return r.runHooks(ctx, a, verb)
	case "mcp":
		return r.runMCP(ctx, a, verb)
	case "subagents":
		return r.runSubagents(ctx, a, verb)
	case "review":
		return r.runReview(ctx, a, verb)
	case "proposals":
		return r.runProposals(ctx, a, verb)
	case "projects":
		return r.runProjects(ctx, a)
	case "settings":
		return r.runSettings(ctx, a, verb)
	case "sync":
		return r.runSync(ctx, a, verb)
	case "cookies":
		return r.runCookies(ctx, a, verb)
	case "artifacts":
		return r.runArtifacts(ctx, a, verb)
	case "agents":
		return r.runAgents(ctx, a, verb)
	case "routines":
		return r.runRoutines(ctx, a, verb)
	default:
		return fmt.Errorf("unknown command: mxtp %s %s\nusage:\n%s", noun, verb, AdminUsage)
	}
}

func (r *adminRunner) runSkills(ctx context.Context, a parsedAdminArgs, verb string) error {
	switch verb {
	case "", "list":
		path := "/api/admin/skills"
		if sc := a.values["--project"]; sc != "" {
			s, err := safeSeg(sc, "project")
			if err != nil {
				return err
			}
			path += "?scope=" + s
		} else if sc := a.values["--scope"]; sc != "" {
			s, err := safeSeg(sc, "scope")
			if err != nil {
				return err
			}
			path += "?scope=" + s
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", path, nil)
		if err != nil {
			return err
		}
		if a.isJSON() {
			return r.printResp(a, v, "")
		}
		items, okItems := v["skills"].([]any)
		if !okItems || len(items) == 0 {
			writeLine(r.stdout, "No skills on the hub yet.")
			return nil
		}
		for _, it := range items {
			m, ok := it.(map[string]any)
			if !ok {
				continue
			}
			var line strings.Builder
			fmt.Fprintf(&line, "%v  (%v)", m["name"], m["scope"])
			if pl, okP := m["placement"].(map[string]any); okP {
				if off := jsonStrList(pl["agents_off"]); len(off) > 0 {
					fmt.Fprintf(&line, "  off for %s", strings.Join(off, ", "))
				}
				if mOff := jsonStrList(pl["machines_off"]); len(mOff) > 0 {
					fmt.Fprintf(&line, "  off on %s", strings.Join(mOff, ", "))
				}
				if mOn := jsonStrList(pl["machines_on"]); len(mOn) > 0 {
					fmt.Fprintf(&line, "  on for %s", strings.Join(mOn, ", "))
				}
				if only := jsonStrList(pl["only_projects"]); len(only) > 0 {
					fmt.Fprintf(&line, "  only in %s", strings.Join(only, ", "))
				}
			}
			if desc, okD := m["description"].(string); okD && desc != "" {
				fmt.Fprintf(&line, "  %s", desc)
			}
			writeLine(r.stdout, line.String())
		}
		return nil
	case "show":
		name, err := safeSeg(a.word(1), "skill")
		if err != nil {
			return err
		}
		home, err := r.resolveSkillHome(ctx, a, name)
		if err != nil {
			return err
		}
		path := fmt.Sprintf("/api/admin/skills/%s/%s", home, name)
		if f := a.values["--file"]; f != "" {
			fs, fErr := safePath(f, "file")
			if fErr != nil {
				return fErr
			}
			path += "?file=" + fs
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", path, nil)
		if err != nil {
			return err
		}
		if a.isJSON() {
			return r.printResp(a, v, "")
		}
		if content, ok := v["content"].(string); ok {
			writeLine(r.stdout, strings.TrimRight(content, "\n"))
		}
		return nil
	case "add":
		return r.runSkillsAdd(ctx, a)
	case "edit":
		name, err := safeSeg(a.word(1), "skill")
		if err != nil {
			return err
		}
		file := a.values["--file"]
		if file == "" {
			return errors.New("give the new SKILL.md with --file <path|->")
		}
		content, err := r.readTextSource(file)
		if err != nil {
			return err
		}
		home, err := r.resolveSkillHome(ctx, a, name)
		if err != nil {
			return err
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "PUT", fmt.Sprintf("/api/admin/skills/%s/%s", home, name), map[string]any{"content": content})
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Updated skill "+name+".")
	case "toggle":
		name, err := safeSeg(a.word(1), "skill")
		if err != nil {
			return err
		}
		on := a.flags["--on"]
		if on == a.flags["--off"] {
			return errors.New("say --on or --off")
		}
		var agent any = a.values["--agent"]
		if agent == "" {
			return errors.New("name the agent with --agent (or --agent all)")
		}
		if agent == "all" {
			agent = nil
		}
		home, err := r.resolveSkillHome(ctx, a, name)
		if err != nil {
			return err
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", fmt.Sprintf("/api/admin/skills/%s/%s/agents", home, name), map[string]any{"agent": agent, "on": on})
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Updated skill placement.")
	case "machines":
		return r.runSkillsMachines(ctx, a)
	case "scope":
		name, err := safeSeg(a.word(1), "skill")
		if err != nil {
			return err
		}
		body := map[string]any{}
		if a.flags["--global"] {
			body["projects"] = nil
		} else if ps := a.values["--projects"]; ps != "" {
			body["projects"] = strings.Split(ps, ",")
		} else {
			return errors.New("say --global or --projects a,b")
		}
		home, err := r.resolveSkillHome(ctx, a, name)
		if err != nil {
			return err
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", fmt.Sprintf("/api/admin/skills/%s/%s/scope", home, name), body)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Updated skill scope.")
	case "outside":
		path := "/api/admin/skills/outside"
		if m := a.values["--machine"]; m != "" {
			path += "?machine=" + url.QueryEscape(m)
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", path, nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "")
	case "import":
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/skills/import", map[string]any{
			"name": a.word(1), "all": a.flags["--all"], "machine": a.values["--machine"],
			"allow_tool": a.flags["--allow-tool"], "dry_run": a.flags["--dry-run"],
		})
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Imported outside skills.")
	case "updates":
		sub := defaultOrValue(a.word(1), "check")
		switch sub {
		case "check":
			v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/skills/updates/check", nil)
			if err != nil {
				return err
			}
			if a.isJSON() {
				return writePrettyJSON(r.stdout, v)
			}
			items, okItems := v["updates"].([]any)
			if !okItems || len(items) == 0 {
				writeLine(r.stdout, "Every tracked skill is up to date.")
				return nil
			}
			for _, it := range items {
				m, okM := it.(map[string]any)
				if !okM {
					continue
				}
				mark := "review on the hub"
				if b, okB := m["can_apply"].(bool); okB && b {
					mark = "can update"
				} else if b, okB := m["can_overwrite"].(bool); okB && b {
					mark = "conflict (--overwrite-conflicts or review on the hub)"
				}
				writeFmt(r.stdout, "%s  (%s)  %s: %s\n",
					jsonStr(m["name"]), jsonStr(m["source"]), jsonStr(m["state"]), mark)
			}
			return nil
		case "apply":
			var names []string
			if n := a.word(2); n != "" && !a.flags["--all"] {
				names = []string{n}
			} else if n == "" && a.flags["--all"] {
				names = []string{}
			} else {
				return errors.New("say which skill to update, or --all")
			}
			body := map[string]any{"names": names}
			if a.flags["--overwrite-conflicts"] {
				body["overwrite_conflicts"] = true
			}
			v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/skills/updates/apply", body)
			if err != nil {
				return err
			}
			return r.printResp(a, v, "Applied skill updates.")
		default:
			return fmt.Errorf("unknown command: mxtp skills updates %s", sub)
		}
	case "remove":
		name, err := safeSeg(a.word(1), "skill")
		if err != nil {
			return err
		}
		home, err := r.resolveSkillHome(ctx, a, name)
		if err != nil {
			return err
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "DELETE", fmt.Sprintf("/api/admin/skills/%s/%s", home, name), nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Removed skill "+name+".")
	default:
		return fmt.Errorf("unknown command: mxtp skills %s", verb)
	}
}

// resolveSkillHome resolves where skill `name` lives: `--project`/`--public` when given,
// else queries GET /api/admin/skills to find its scope (refusing ambiguity if in multiple
// scopes), falling back to "private" when absent.
func (r *adminRunner) resolveSkillHome(ctx context.Context, a parsedAdminArgs, name string) (string, error) {
	if p := a.values["--project"]; p != "" {
		return safeSeg(p, "project")
	}
	if a.flags["--public"] {
		return "public", nil
	}
	v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", "/api/admin/skills", nil)
	if err != nil {
		return "", err
	}
	var homes []string
	if items, ok := v["skills"].([]any); ok {
		for _, it := range items {
			m, okM := it.(map[string]any)
			if !okM {
				continue
			}
			if jsonStr(m["name"]) != name {
				continue
			}
			sc := jsonStr(m["scope"])
			if sc != "" && !slices.Contains(homes, sc) {
				homes = append(homes, sc)
			}
		}
	}
	switch len(homes) {
	case 0:
		return "private", nil
	case 1:
		return safeSeg(homes[0], "scope")
	default:
		return "", fmt.Errorf("%s is in %s; say which with --project <name> or --public", name, strings.Join(homes, " and "))
	}
}

func (r *adminRunner) runSkillsAdd(ctx context.Context, a parsedAdminArgs) error {
	src := a.word(1)
	if src == "" {
		return errors.New("name the folder or GitHub repository")
	}
	if strings.HasPrefix(src, "https://github.com/") || strings.HasPrefix(src, "github.com/") || (strings.Count(src, "/") == 1 && !pathExists(src)) {
		target := defaultOrValue(a.values["--project"], "private")
		var names []string
		if n := a.values["--name"]; n != "" {
			names = []string{n}
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/skills/github", map[string]any{
			"repo": src, "target": target, "names": names,
		})
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Added skill from GitHub.")
	}
	content, extraFiles, dir, err := readSkillFolderForCLI(src, r.stderr)
	if err != nil {
		return err
	}
	name := a.values["--name"]
	if name == "" {
		canon := dir
		if abs, absErr := filepath.Abs(dir); absErr == nil {
			canon = abs
		}
		if eval, evalErr := filepath.EvalSymlinks(canon); evalErr == nil {
			canon = eval
		}
		name = filepath.Base(canon)
	}
	name, err = safeSeg(name, "skill")
	if err != nil {
		return err
	}
	home, err := safeSeg(defaultOrValue(a.values["--project"], "private"), "project")
	if err != nil {
		return err
	}
	filesPayload := make([]map[string]string, 0, len(extraFiles))
	for _, ef := range extraFiles {
		filesPayload = append(filesPayload, map[string]string{
			"path":    ef.path,
			"content": ef.content,
		})
	}
	v, err := r.http.AdminCall(ctx, r.hub, r.token, "PUT", fmt.Sprintf("/api/admin/skills/%s/%s", home, name), map[string]any{
		"content": content,
		"files":   filesPayload,
	})
	if err != nil {
		return err
	}
	return r.printResp(a, v, "Added skill "+name+".")
}

type skillFolderFile struct {
	path    string
	content string
}

func readSkillFolderForCLI(src string, stderr io.Writer) (skillMD string, files []skillFolderFile, dir string, err error) {
	const maxSkillFiles = 50
	const maxSkillFileBytes int64 = 256 * 1024

	dir = src
	if filepath.Base(src) == "SKILL.md" {
		dir = filepath.Dir(src)
	}
	rawMD, rErr := safefs.ReadBoundedRegular(filepath.Join(dir, "SKILL.md"), 2*1024*1024)
	if rErr != nil {
		return "", nil, "", fmt.Errorf("%s has no readable SKILL.md: %w", dir, rErr)
	}
	if !utf8.Valid(rawMD) {
		return "", nil, "", fmt.Errorf("%s/SKILL.md isn't valid UTF-8", dir)
	}

	stack := []string{dir}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		entries, dErr := os.ReadDir(cur)
		if dErr != nil {
			return "", nil, "", fmt.Errorf("can't read %s: %w", cur, dErr)
		}
		for _, entry := range entries {
			eName := entry.Name()
			full := filepath.Join(cur, eName)
			rel, relErr := filepath.Rel(dir, full)
			if relErr != nil {
				continue
			}
			rel = filepath.ToSlash(rel)
			if strings.HasPrefix(eName, ".") || rel == "SKILL.md" {
				continue
			}
			info, lerr := os.Lstat(full)
			if lerr != nil {
				continue
			}
			switch {
			case info.Mode()&os.ModeSymlink != 0:
				writeFmt(stderr, "note: left out %s (a link)\n", rel)
			case info.IsDir():
				stack = append(stack, full)
			case info.Size() > maxSkillFileBytes:
				writeFmt(stderr, "note: left out %s (over 256 KiB)\n", rel)
			default:
				data, fErr := safefs.ReadBoundedRegular(full, maxSkillFileBytes)
				if fErr != nil || !utf8.Valid(data) {
					writeFmt(stderr, "note: left out %s (not text)\n", rel)
					continue
				}
				files = append(files, skillFolderFile{path: rel, content: string(data)})
			}
		}
	}
	if len(files) > maxSkillFiles {
		return "", nil, "", fmt.Errorf("%s holds %d files besides SKILL.md; the hub takes at most %d at once", dir, len(files), maxSkillFiles)
	}
	slices.SortFunc(files, func(a, b skillFolderFile) int {
		return strings.Compare(a.path, b.path)
	})
	return string(rawMD), files, dir, nil
}

func (r *adminRunner) runSkillsMachinesRaw(ctx context.Context, raw []string) error {
	var words []string
	var project string
	var public, jsonFlag bool
	var actionKind, actionMachine string
	setAction := func(kind, machine string) error {
		if actionKind != "" {
			return errors.New("pick one of --off, --on, --auto, or --reset")
		}
		actionKind = kind
		actionMachine = machine
		return nil
	}
	for i := 0; i < len(raw); i++ {
		w := raw[i]
		nextVal := func(flag string) (string, error) {
			i++
			if i >= len(raw) {
				return "", fmt.Errorf("%s needs a value", flag)
			}
			return raw[i], nil
		}
		switch {
		case w == "--json":
			jsonFlag = true
		case w == "--public":
			public = true
		case w == "--reset":
			if err := setAction("reset", ""); err != nil {
				return err
			}
		case strings.HasPrefix(w, "--project="):
			project = strings.TrimPrefix(w, "--project=")
		case w == "--project":
			val, vErr := nextVal("--project")
			if vErr != nil {
				return vErr
			}
			project = val
		case strings.HasPrefix(w, "--off="):
			if err := setAction("off", strings.TrimPrefix(w, "--off=")); err != nil {
				return err
			}
		case w == "--off":
			val, vErr := nextVal("--off")
			if vErr != nil {
				return errors.New("--off needs a machine name")
			}
			if err := setAction("off", val); err != nil {
				return err
			}
		case strings.HasPrefix(w, "--on="):
			if err := setAction("on", strings.TrimPrefix(w, "--on=")); err != nil {
				return err
			}
		case w == "--on":
			val, vErr := nextVal("--on")
			if vErr != nil {
				return errors.New("--on needs a machine name")
			}
			if err := setAction("on", val); err != nil {
				return err
			}
		case strings.HasPrefix(w, "--auto="):
			if err := setAction("auto", strings.TrimPrefix(w, "--auto=")); err != nil {
				return err
			}
		case w == "--auto":
			val, vErr := nextVal("--auto")
			if vErr != nil {
				return errors.New("--auto needs a machine name")
			}
			if err := setAction("auto", val); err != nil {
				return err
			}
		case strings.HasPrefix(w, "--"):
			return fmt.Errorf("%s isn't an option here", w)
		default:
			words = append(words, w)
		}
	}
	if len(words) == 0 {
		return errors.New("name the skill")
	}
	if len(words) > 1 {
		return fmt.Errorf("unexpected argument %q", words[1])
	}
	name, err := safeSeg(words[0], "skill")
	if err != nil {
		return err
	}
	a := parsedAdminArgs{
		values: map[string]string{},
		flags:  map[string]bool{"--json": jsonFlag, "--public": public},
	}
	if project != "" {
		a.values["--project"] = project
	}
	home, err := r.resolveSkillHome(ctx, a, name)
	if err != nil {
		return err
	}
	path := fmt.Sprintf("/api/admin/skills/%s/%s/machines", home, name)
	if actionKind == "" {
		v, getErr := r.http.AdminCall(ctx, r.hub, r.token, "GET", path, nil)
		if getErr != nil {
			return getErr
		}
		if a.isJSON() {
			return writePrettyJSON(r.stdout, v)
		}
		if machines, ok := v["machines"].([]any); ok {
			if len(machines) == 0 {
				writeLine(r.stdout, "No paired machines yet.")
				return nil
			}
			for _, it := range machines {
				m, okM := it.(map[string]any)
				if !okM {
					continue
				}
				state := "off"
				if act, okA := m["active"].(bool); okA && act {
					state = "on"
				}
				hubTag := ""
				if isHub, okH := m["hub"].(bool); okH && isHub {
					hubTag = " [Hub]"
				}
				sub := jsonStr(m["subtitle"])
				if sub == "" {
					writeFmt(r.stdout, "%s%s  %s\n", jsonStr(m["name"]), hubTag, state)
				} else {
					writeFmt(r.stdout, "%s%s  %s  (%s)\n", jsonStr(m["name"]), hubTag, state, sub)
				}
			}
			return nil
		}
		skillName := defaultOrValue(jsonStr(v["skill"]), name)
		scopeName := defaultOrValue(jsonStr(v["scope"]), home)
		mOff := jsonStrList(v["machines_off"])
		mOn := jsonStrList(v["machines_on"])
		if len(mOff) == 0 && len(mOn) == 0 {
			writeFmt(r.stdout, "%s (%s): no per-machine overrides.\n", skillName, scopeName)
			return nil
		}
		writeFmt(r.stdout, "%s (%s)\n", skillName, scopeName)
		if len(mOff) > 0 {
			writeFmt(r.stdout, "  off on: %s\n", strings.Join(mOff, ", "))
		}
		if len(mOn) > 0 {
			writeFmt(r.stdout, "  on for: %s\n", strings.Join(mOn, ", "))
		}
		return nil
	}
	body := map[string]any{}
	if actionKind == "reset" {
		body["reset"] = true
	} else {
		body["machine"] = actionMachine
		body["mode"] = actionKind
	}
	v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", path, body)
	if err != nil {
		return err
	}
	return r.printResp(a, v, "Updated per-machine placement.")
}

func (r *adminRunner) runSkillsMachines(ctx context.Context, a parsedAdminArgs) error {
	return r.runSkillsMachinesRaw(ctx, a.words[1:])
}

func (r *adminRunner) runInstructionsAgentsRaw(ctx context.Context, raw []string) error {
	var words, on, off, clearList []string
	jsonFlag := false
	pushAgents := func(dst *[]string, val string) {
		for _, part := range strings.Split(val, ",") {
			if t := strings.TrimSpace(part); t != "" {
				*dst = append(*dst, t)
			}
		}
	}
	for i := 0; i < len(raw); i++ {
		w := raw[i]
		nextVal := func(flag string) (string, error) {
			i++
			if i >= len(raw) {
				return "", fmt.Errorf("%s needs an agent name", flag)
			}
			return raw[i], nil
		}
		switch {
		case w == "--json":
			jsonFlag = true
		case strings.HasPrefix(w, "--on="):
			pushAgents(&on, strings.TrimPrefix(w, "--on="))
		case strings.HasPrefix(w, "--off="):
			pushAgents(&off, strings.TrimPrefix(w, "--off="))
		case strings.HasPrefix(w, "--clear="):
			pushAgents(&clearList, strings.TrimPrefix(w, "--clear="))
		case w == "--on":
			val, err := nextVal("--on")
			if err != nil {
				return err
			}
			pushAgents(&on, val)
		case w == "--off":
			val, err := nextVal("--off")
			if err != nil {
				return err
			}
			pushAgents(&off, val)
		case w == "--clear":
			val, err := nextVal("--clear")
			if err != nil {
				return err
			}
			pushAgents(&clearList, val)
		case strings.HasPrefix(w, "--"):
			return fmt.Errorf("%s isn't an option here", w)
		default:
			words = append(words, w)
		}
	}
	if len(words) == 0 {
		return errors.New("name global or a project")
	}
	if len(words) > 2 {
		return fmt.Errorf("unexpected argument %q", words[2])
	}
	scope, err := safeSeg(words[0], "project")
	if err != nil {
		return err
	}
	fileRaw := "AGENTS.md"
	if len(words) == 2 {
		fileRaw = words[1]
	}
	file, err := safeSeg(fileRaw, "file")
	if err != nil {
		return err
	}
	if len(on) == 0 && len(off) == 0 && len(clearList) == 0 {
		return errors.New("say at least one of --on <agent>, --off <agent>, or --clear <agent>")
	}
	if on == nil {
		on = []string{}
	}
	if off == nil {
		off = []string{}
	}
	if clearList == nil {
		clearList = []string{}
	}
	a := parsedAdminArgs{flags: map[string]bool{"--json": jsonFlag}}
	v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", fmt.Sprintf("/api/admin/instructions/%s/%s/agents", scope, file), map[string]any{
		"on":    on,
		"off":   off,
		"clear": clearList,
	})
	if err != nil {
		return err
	}
	return r.printResp(a, v, "Updated instruction agent settings.")
}

func (r *adminRunner) runInstructions(ctx context.Context, a parsedAdminArgs, verb string) error {
	switch verb {
	case "", "list":
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", "/api/admin/instructions", nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "")
	case "show":
		target, err := safeSeg(defaultOrValue(a.word(1), "global"), "scope")
		if err != nil {
			return err
		}
		file := "AGENTS.md"
		if a.flags["--claude"] {
			file = "CLAUDE.md"
		}
		path := "/api/admin/instructions/" + target + "?file=" + file
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", path, nil)
		if err != nil {
			return err
		}
		if a.isJSON() {
			return r.printResp(a, v, "")
		}
		if content, ok := v["content"].(string); ok {
			writeLine(r.stdout, strings.TrimRight(content, "\n"))
		}
		return nil
	case "set":
		target, err := safeSeg(defaultOrValue(a.word(1), "global"), "scope")
		if err != nil {
			return err
		}
		file := a.values["--file"]
		if file == "" {
			return errors.New("give the content with --file <path|->")
		}
		content, err := r.readTextSource(file)
		if err != nil {
			return err
		}
		instFile := "AGENTS.md"
		if a.flags["--claude"] {
			instFile = "CLAUDE.md"
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "PUT", "/api/admin/instructions/"+target, map[string]any{"content": content, "file": instFile})
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Saved instructions.")
	case "claude-mode", "claude-reads-agents-md":
		choice := a.word(1)
		if choice == "" {
			return errors.New("name the choice (when-no-claude-md|alongside|never)")
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/instructions/claude-mode", map[string]any{"value": choice})
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Updated Claude AGENTS.md mode.")
	case "outside":
		path := "/api/admin/instructions/outside"
		if m := a.values["--machine"]; m != "" {
			path += "?machine=" + url.QueryEscape(m)
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", path, nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "")
	case "import":
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/instructions/import", map[string]any{
			"name": a.word(1), "all": a.flags["--all"], "machine": a.values["--machine"], "dry_run": a.flags["--dry-run"],
		})
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Imported outside instructions.")
	default:
		return fmt.Errorf("unknown command: mxtp instructions %s", verb)
	}
}

func (r *adminRunner) runMemory(ctx context.Context, a parsedAdminArgs, verb string) error {
	switch verb {
	case "", "list":
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", "/api/admin/memory", nil)
		if err != nil {
			return err
		}
		if a.isJSON() {
			return r.printResp(a, v, "")
		}
		if items, ok := v["memory"].([]any); ok {
			for _, it := range items {
				m, okM := it.(map[string]any)
				if !okM {
					continue
				}
				file, okF := m["file"].(string)
				if !okF {
					continue
				}
				desc, okD := m["description"].(string)
				if okD && desc != "" {
					writeFmt(r.stdout, "%s  %s\n", file, desc)
				} else {
					writeLine(r.stdout, file)
				}
			}
			return nil
		}
		return r.printResp(a, v, "")
	case "show":
		name, err := safePath(a.word(1), "note")
		if err != nil {
			return err
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", "/api/admin/memory/"+name, nil)
		if err != nil {
			return err
		}
		if a.isJSON() {
			return r.printResp(a, v, "")
		}
		if content, ok := v["content"].(string); ok {
			writeLine(r.stdout, strings.TrimRight(content, "\n"))
		}
		return nil
	case "set":
		name, err := safePath(a.word(1), "note")
		if err != nil {
			return err
		}
		file := a.values["--file"]
		if file == "" {
			return errors.New("give the note content with --file <path|->")
		}
		content, err := r.readTextSource(file)
		if err != nil {
			return err
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "PUT", "/api/admin/memory/"+name, map[string]any{"content": content})
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Saved memory note "+name+".")
	case "outside":
		path := "/api/admin/memory/outside"
		if m := a.values["--machine"]; m != "" {
			path += "?machine=" + url.QueryEscape(m)
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", path, nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "")
	case "import":
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/memory/import", map[string]any{
			"name": a.word(1), "all": a.flags["--all"], "machine": a.values["--machine"], "dry_run": a.flags["--dry-run"],
		})
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Imported memory notes.")
	case "remove":
		name, err := safePath(a.word(1), "note")
		if err != nil {
			return err
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "DELETE", "/api/admin/memory/"+name, nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Removed memory note "+name+".")
	default:
		return fmt.Errorf("unknown command: mxtp memory %s", verb)
	}
}

func (r *adminRunner) runHooks(ctx context.Context, a parsedAdminArgs, verb string) error {
	scope := defaultOrValue(a.values["--project"], "global")
	switch verb {
	case "", "list":
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", "/api/admin/hooks", nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "")
	case "show":
		name, err := safeSeg(a.word(1), "hook")
		if err != nil {
			return err
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", fmt.Sprintf("/api/admin/hooks/%s/%s", scope, name), nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "")
	case "enable", "disable":
		name, err := safeSeg(a.word(1), "hook")
		if err != nil {
			return err
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", fmt.Sprintf("/api/admin/hooks/%s/%s/enabled", scope, name), map[string]any{"enabled": verb == "enable"})
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Updated hook "+name+".")
	case "remove":
		name, err := safeSeg(a.word(1), "hook")
		if err != nil {
			return err
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "DELETE", fmt.Sprintf("/api/admin/hooks/%s/%s", scope, name), nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Removed hook "+name+".")
	case "import":
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/hooks/import", map[string]any{
			"key": a.word(1), "all": a.flags["--all"], "allow_tool": a.flags["--allow-tool"],
		})
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Imported outside hooks.")
	default:
		return fmt.Errorf("unknown command: mxtp hooks %s", verb)
	}
}

func (r *adminRunner) runMCP(ctx context.Context, a parsedAdminArgs, verb string) error {
	switch verb {
	case "", "list":
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", "/api/admin/mcp", nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "")
	case "remove":
		name, err := safeSeg(a.word(1), "server")
		if err != nil {
			return err
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "DELETE", "/api/admin/mcp/"+name, nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Removed MCP server "+name+".")
	case "import":
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/mcp/import", map[string]any{
			"name": a.word(1), "all": a.flags["--all"], "machine": a.values["--machine"],
			"without_secrets": a.flags["--without-secrets"], "dry_run": a.flags["--dry-run"],
		})
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Imported outside MCP servers.")
	case "activity":
		var qs []string
		for _, pair := range [][2]string{
			{"--q", "q"},
			{"--server", "server"},
			{"--machine", "machine"},
			{"--verdict", "verdict"},
		} {
			if val := a.values[pair[0]]; val != "" {
				qs = append(qs, pair[1]+"="+url.QueryEscape(val))
			}
		}
		path := "/api/admin/mcp/activity"
		if len(qs) > 0 {
			path += "?" + strings.Join(qs, "&")
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", path, nil)
		if err != nil {
			return err
		}
		if a.isJSON() {
			return writePrettyJSON(r.stdout, v)
		}
		entries, ok := v["entries"].([]any)
		if !ok || len(entries) == 0 {
			writeLine(r.stdout, "No matching gateway activity.")
			return nil
		}
		dash := func(m map[string]any, k string) string {
			if s := jsonStr(m[k]); s != "" {
				return s
			}
			return "-"
		}
		for _, it := range entries {
			e, okE := it.(map[string]any)
			if !okE {
				continue
			}
			verdict := jsonStr(e["verdict"])
			if verdict == "" {
				if allowed, okA := e["allowed"].(bool); okA && allowed {
					verdict = "allowed"
				} else {
					verdict = "denied"
				}
			}
			dur := ""
			if ms, okMS := jsonUint64(e["duration_ms"]); okMS {
				dur = fmt.Sprintf(" (%dms)", ms)
			}
			base := fmt.Sprintf("%s\t%s\t%s.%s\t%s%s",
				dash(e, "call_ref"),
				dash(e, "machine"),
				dash(e, "server"),
				dash(e, "tool"),
				verdict,
				dur,
			)
			if reason := jsonStr(e["reason"]); reason != "" {
				writeFmt(r.stdout, "%s\t%s\n", base, reason)
			} else {
				writeLine(r.stdout, base)
			}
		}
		return nil
	case "secrets":
		return r.runMCPSecrets(ctx, a)
	default:
		return fmt.Errorf("unknown command: mxtp mcp %s", verb)
	}
}

func (r *adminRunner) runMCPSecrets(ctx context.Context, a parsedAdminArgs) error {
	sub := a.word(1)
	switch sub {
	case "", "list":
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", "/api/admin/mcp/secrets", nil)
		if err != nil {
			return err
		}
		if _, hasSecrets := v["secrets"]; !hasSecrets {
			if keys, hasKeys := v["keys"]; hasKeys {
				v["secrets"] = keys
			}
		}
		if a.isJSON() {
			return r.printResp(a, v, "")
		}
		names := jsonStrList(v["secrets"])
		if len(names) == 0 {
			writeLine(r.stdout, "No keys in the hub's keystore.")
			return nil
		}
		for _, n := range names {
			writeLine(r.stdout, n)
		}
		return nil
	case "set":
		for k := range a.flags {
			if k != "--json" {
				return errors.New("a key never goes on the command line; pipe it in or type it at the prompt")
			}
		}
		if len(a.values) > 0 {
			return errors.New("a key never goes on the command line; pipe it in or type it at the prompt")
		}
		name, err := safeSeg(a.word(2), "secret")
		if err != nil {
			return err
		}
		if a.word(3) != "" {
			return errors.New("a key never goes on the command line; pipe it in or type it at the prompt")
		}
		val, err := readSecretFromReader(r.stdin)
		if err != nil {
			return err
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "PUT", "/api/admin/mcp/secrets/"+name, map[string]any{"value": val.Expose()})
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Saved MCP secret "+name+".")
	case "remove":
		name, err := safeSeg(a.word(2), "secret")
		if err != nil {
			return err
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "DELETE", "/api/admin/mcp/secrets/"+name, nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Removed the key "+name+" from the hub's keystore.")
	default:
		return fmt.Errorf("unknown command: mxtp mcp secrets %s", sub)
	}
}

func (r *adminRunner) runSubagents(ctx context.Context, a parsedAdminArgs, verb string) error {
	switch verb {
	case "", "list":
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", "/api/admin/subagents", nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "")
	case "outside":
		path := "/api/admin/subagents/outside"
		if m := a.values["--machine"]; m != "" {
			path += "?machine=" + url.QueryEscape(m)
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", path, nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "")
	case "import":
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/subagents/import", map[string]any{
			"name": a.word(1), "all": a.flags["--all"], "machine": a.values["--machine"], "dry_run": a.flags["--dry-run"],
		})
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Imported outside subagents.")
	default:
		return fmt.Errorf("unknown command: mxtp subagents %s", verb)
	}
}

func (r *adminRunner) runReview(ctx context.Context, a parsedAdminArgs, verb string) error {
	switch verb {
	case "", "list":
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", "/api/admin/review", nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "")
	case "bring-in":
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/review/bring-in", map[string]any{
			"id": a.word(1), "all": a.flags["--all"],
		})
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Brought in review items.")
	default:
		return fmt.Errorf("unknown command: mxtp review %s", verb)
	}
}

func (r *adminRunner) runProposals(ctx context.Context, a parsedAdminArgs, verb string) error {
	switch verb {
	case "", "list":
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", "/api/admin/proposals", nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "")
	case "approve":
		id, err := safeSeg(a.word(1), "proposal")
		if err != nil {
			return err
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", fmt.Sprintf("/api/admin/proposals/%s/approve", id), nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Approved proposal "+id+".")
	case "decline":
		id, err := safeSeg(a.word(1), "proposal")
		if err != nil {
			return err
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", fmt.Sprintf("/api/admin/proposals/%s/decline", id), nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Declined proposal "+id+".")
	default:
		return fmt.Errorf("unknown command: mxtp proposals %s", verb)
	}
}

func (r *adminRunner) runProjects(ctx context.Context, a parsedAdminArgs) error {
	v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", "/api/admin/projects", nil)
	if err != nil {
		return err
	}
	return r.printResp(a, v, "")
}

func (r *adminRunner) printSettings(a parsedAdminArgs, v map[string]any) error {
	if a.isJSON() {
		return r.printResp(a, v, "")
	}
	onOff := func(key string) string {
		if b, ok := v[key].(bool); ok && b {
			return "on"
		}
		return "off"
	}
	writeFmt(r.stdout, "Push after save: %s\n", onOff("push_after_save"))
	writeFmt(r.stdout, "Auto-update all skills: %s\n", onOff("auto_update_all"))
	return nil
}

func (r *adminRunner) runSettings(ctx context.Context, a parsedAdminArgs, verb string) error {
	switch verb {
	case "", "show":
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", "/api/admin/settings", nil)
		if err != nil {
			return err
		}
		return r.printSettings(a, v)
	case "set":
		body := map[string]any{}
		if val := a.values["--push-after-save"]; val != "" {
			body["push_after_save"] = val == "true" || val == "on" || val == "yes" || val == "1"
		}
		if val := a.values["--auto-update"]; val != "" {
			body["auto_update_all"] = val == "true" || val == "on" || val == "yes" || val == "1"
		}
		if len(body) == 0 {
			return errors.New("say what to change, such as --auto-update false")
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "PATCH", "/api/admin/settings", body)
		if err != nil {
			return err
		}
		return r.printSettings(a, v)
	case "artifacts":
		choice := a.word(1)
		if choice != "on" && choice != "off" {
			return errors.New("usage: mxtp settings artifacts on|off")
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/settings/artifacts", map[string]any{"enabled": choice == "on"})
		if err != nil {
			return err
		}
		fallback := "Artifacts is off."
		if choice == "on" {
			fallback = "Artifacts is on."
		}
		return r.printResp(a, v, fallback)
	default:
		return fmt.Errorf("unknown command: mxtp settings %s", verb)
	}
}

func (r *adminRunner) runSync(ctx context.Context, a parsedAdminArgs, verb string) error {
	switch verb {
	case "", "status":
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", "/api/admin/sync", nil)
		if err != nil {
			return err
		}
		if a.isJSON() {
			return r.printResp(a, v, "")
		}
		live, okLive := v["live"].(bool)
		if !okLive {
			live, okLive = v["active"].(bool)
		}
		live = okLive && live
		paused, okPaused := v["paused"].(bool)
		paused = okPaused && paused
		neverExpires, okNever := v["never_expires"].(bool)
		neverExpires = okNever && neverExpires
		switch {
		case !live && paused:
			writeLine(r.stdout, "Background sync: paused")
		case !live:
			writeLine(r.stdout, "Background sync: off")
		case neverExpires:
			writeLine(r.stdout, "Background sync: on")
		default:
			var exp uint64
			if f, ok := v["expires_at"].(float64); ok && f > 0 {
				exp = uint64(f)
			}
			now := NowSecs()
			var left uint64
			if exp > now {
				left = (exp - now) / 3600
			}
			writeFmt(r.stdout, "Background sync: on, about %d hours left\n", left)
		}
		if f, ok := v["latest_update"].(float64); ok {
			writeFmt(r.stdout, "Latest update: %d\n", uint64(f))
		} else if f, ok := v["latest_release"].(float64); ok {
			writeFmt(r.stdout, "Latest update: %d\n", uint64(f))
		} else {
			writeLine(r.stdout, "Latest update: none yet")
		}
		if w, ok := v["waiting"].(string); ok && w != "" {
			writeLine(r.stdout, w)
		}
		if !live {
			if u, ok := v["unlock"].(string); ok && u != "" {
				writeLine(r.stdout, u)
			}
		}
		return nil
	case "pause", "lock":
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/sync/pause", nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Paused background sync.")
	default:
		return fmt.Errorf("unknown command: mxtp sync %s", verb)
	}
}

func (r *adminRunner) runCookies(ctx context.Context, a parsedAdminArgs, verb string) error {
	switch verb {
	case "", "list":
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", "/api/admin/cookies", nil)
		if err != nil {
			return err
		}
		only := strings.ToLower(strings.TrimSpace(a.values["--domain"]))
		if only != "" {
			if rawDomains, ok := v["domains"].([]any); ok {
				filtered := make([]any, 0, len(rawDomains))
				for _, it := range rawDomains {
					d, okD := it.(map[string]any)
					if !okD {
						continue
					}
					if strings.ToLower(jsonStr(d["domain"])) == only {
						filtered = append(filtered, d)
					}
				}
				v["domains"] = filtered
			}
		}
		if a.isJSON() {
			return writePrettyJSON(r.stdout, v)
		}
		stateWord := "off"
		if en, ok := v["enabled"].(bool); ok && en {
			stateWord = "on"
		}
		domainsKept, _ := jsonUint64(v["domains_kept"])
		cookiesKept, _ := jsonUint64(v["cookies_kept"])
		writeFmt(r.stdout, "Cookie sync: %s, %s (%d domains kept, %d cookies).\n",
			stateWord, jsonStr(v["mode"]), domainsKept, cookiesKept)
		if domains, ok := v["domains"].([]any); ok {
			for _, it := range domains {
				d, okD := it.(map[string]any)
				if !okD {
					continue
				}
				dom := jsonStr(d["domain"])
				if only != "" && strings.ToLower(dom) != only {
					continue
				}
				cnt, _ := jsonUint64(d["cookies"])
				status := strings.ReplaceAll(jsonStr(d["status"]), "_", " ")
				var line strings.Builder
				fmt.Fprintf(&line, "  %s: %s, %d cookies", dom, status, cnt)
				if names := jsonStrList(d["names"]); len(names) > 0 {
					fmt.Fprintf(&line, " (%s)", strings.Join(names, ", "))
				}
				if isNew, okN := d["new"].(bool); okN && isNew {
					line.WriteString(", new")
				}
				writeLine(r.stdout, line.String())
			}
		}
		if machines, ok := v["machines"].([]any); ok {
			for _, it := range machines {
				m, okM := it.(map[string]any)
				if !okM {
					continue
				}
				srcTag := ""
				if b, okB := m["consent_source"].(bool); okB && b {
					srcTag = ", source consent"
				}
				sinkTag := ""
				if b, okB := m["consent_sink"].(bool); okB && b {
					sinkTag = ", sink consent"
				}
				writeFmt(r.stdout, "  machine %s: %s%s%s\n",
					jsonStr(m["name"]), jsonStr(m["role"]), srcTag, sinkTag)
			}
		}
		return nil
	case "revoke":
		dom := a.word(1)
		if dom == "" {
			return errors.New("name the domain")
		}
		body := map[string]any{"domain": dom}
		if n := a.values["--name"]; n != "" {
			body["name"] = n
		}
		if p := a.values["--path"]; p != "" {
			body["path"] = p
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/cookies/revoke", body)
		if err != nil {
			return err
		}
		return r.printResp(a, v, fmt.Sprintf("Revoked %s. Sinks remove it on their next sync.", dom))
	case "off":
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/cookies/off", nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Cookie sync is off: the vault was emptied and sinks remove what they injected.")
	case "revoke-all":
		writeFmt(r.stdout, "Revoking every kept cookie needs your passkey. Open %s/cookies#revoke-all and confirm there.\n", strings.TrimRight(r.hub, "/"))
		return nil
	default:
		return fmt.Errorf("unknown command: mxtp cookies %s", verb)
	}
}

func (r *adminRunner) runArtifacts(ctx context.Context, a parsedAdminArgs, verb string) error {
	switch verb {
	case "publish", "import":
		return r.runArtifactsPublish(ctx, a)
	case "", "list":
		return r.runArtifactsList(ctx, a)
	case "show":
		return r.runArtifactsShow(ctx, a, false)
	case "versions":
		return r.runArtifactsShow(ctx, a, true)
	case "promote":
		slug, err := artifactSlugArg(a.word(1))
		if err != nil {
			return err
		}
		vNum, err := parseArtifactVersion(a.word(2))
		if err != nil {
			return err
		}
		return r.runArtifactsPromote(ctx, a, slug, vNum)
	case "rollback":
		return r.runArtifactsRollback(ctx, a)
	case "export":
		return r.runArtifactsExport(ctx, a)
	case "pull":
		return r.runArtifactsPull(ctx, a)
	case "comments":
		return r.runArtifactsComments(ctx, a)
	case "reply":
		return r.runArtifactsReply(ctx, a)
	case "share":
		return r.runArtifactsShare(ctx, a)
	case "shares":
		return r.runArtifactsShares(ctx, a)
	case "unshare":
		slug, err := artifactSlugArg(a.word(1))
		if err != nil {
			return err
		}
		id, err := safeSeg(a.word(2), "share")
		if err != nil {
			return err
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", fmt.Sprintf("/api/admin/artifacts/%s/shares/%s/revoke", slug, id), nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, fmt.Sprintf("Revoked share link %s of %s.", id, slug))
	case "delete", "restore":
		slug, err := artifactSlugArg(a.word(1))
		if err != nil {
			return err
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", fmt.Sprintf("/api/admin/artifacts/%s/%s", slug, verb), nil)
		if err != nil {
			return err
		}
		label := "Restored"
		if verb == "delete" {
			label = "Deleted"
		}
		return r.printResp(a, v, fmt.Sprintf("%s %s.", label, slug))
	case "visibility":
		slug, err := artifactSlugArg(a.word(1))
		if err != nil {
			return err
		}
		vis := a.word(2)
		if vis != "private" && vis != "public" {
			return fmt.Errorf("%q isn't private or public", vis)
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", fmt.Sprintf("/api/admin/artifacts/%s/visibility", slug), map[string]any{"visibility": vis})
		if err != nil {
			return err
		}
		return r.printResp(a, v, fmt.Sprintf("%s is now %s.", slug, vis))
	case "domains":
		return r.runArtifactsDomains(ctx, a)
	default:
		return fmt.Errorf("unknown command: mxtp artifacts %s\nusage:\n%s", verb, AdminUsage)
	}
}

func artifactSlugArg(raw string) (string, error) {
	if raw == "" {
		return "", errors.New("missing artifact (its slug)")
	}
	slug, err := artifacts.NewSiteSlug(raw)
	if err != nil {
		return "", fmt.Errorf("%q: %w", raw, err)
	}
	return slug.String(), nil
}

func parseArtifactVersion(raw string) (uint32, error) {
	trimmed := strings.TrimPrefix(raw, "v")
	n, err := strconv.ParseUint(trimmed, 10, 32)
	if err != nil || n == 0 {
		return 0, fmt.Errorf("%q isn't a version number", raw)
	}
	return uint32(n), nil
}

func artifactVersionFlag(a parsedAdminArgs) (uint32, bool, error) {
	raw := a.values["--version"]
	if raw == "" {
		return 0, false, nil
	}
	n, err := parseArtifactVersion(raw)
	if err != nil {
		return 0, false, err
	}
	return n, true, nil
}

func (r *adminRunner) runArtifactsList(ctx context.Context, a parsedAdminArgs) error {
	v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", "/api/artifacts/index", nil)
	if err != nil {
		return err
	}
	if a.isJSON() {
		return writePrettyJSON(r.stdout, v)
	}
	items, okItems := v["artifacts"].([]any)
	if !okItems || len(items) == 0 {
		writeLine(r.stdout, "No artifacts yet. Publish one: mxtp artifacts publish <folder> --slug <name>")
		return nil
	}
	slotStr := func(m map[string]any, key string) string {
		if n, ok := jsonUint64(m[key]); ok {
			return fmt.Sprintf("v%d", n)
		}
		return "-"
	}
	for _, it := range items {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		writeFmt(r.stdout, "%s  %s  live %s  preview %s  %s\n",
			jsonStr(m["slug"]),
			jsonStr(m["visibility"]),
			slotStr(m, "live"),
			slotStr(m, "preview"),
			jsonStr(m["title"]),
		)
	}
	return nil
}

func (r *adminRunner) runArtifactsShow(ctx context.Context, a parsedAdminArgs, versionsOnly bool) error {
	slug, err := artifactSlugArg(a.word(1))
	if err != nil {
		return err
	}
	v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", fmt.Sprintf("/api/artifacts/%s", slug), nil)
	if err != nil {
		return err
	}
	if a.isJSON() {
		return writePrettyJSON(r.stdout, v)
	}
	art, okArt := v["artifact"].(map[string]any)
	if !versionsOnly && okArt && art != nil {
		slotStr := func(key string) string {
			if n, ok := jsonUint64(art[key]); ok {
				return fmt.Sprintf("v%d", n)
			}
			return "none"
		}
		sharesCount, _ := jsonUint64(v["shares"])
		writeFmt(r.stdout, "%s: %s\n", slug, jsonStr(art["title"]))
		writeFmt(r.stdout, "Who sees it: %s; share links: %d\n", jsonStr(art["visibility"]), sharesCount)
		writeFmt(r.stdout, "Live: %s  Preview: %s\n", slotStr("live"), slotStr("preview"))
		writeFmt(r.stdout, "Page: %s/artifacts/%s\n", strings.TrimRight(r.hub, "/"), slug)
	}
	versions, okVer := v["versions"].([]any)
	if !okVer {
		return nil
	}
	for _, it := range versions {
		m, ok := it.(map[string]any)
		if !ok {
			continue
		}
		by := ""
		switch bv := m["by"].(type) {
		case string:
			by = bv
		case map[string]any:
			if ag, okA := bv["agent"].(map[string]any); okA {
				if mach, okM := ag["machine"].(string); okM && mach != "" {
					by = "agent on " + mach
				} else {
					by = "agent"
				}
			}
		}
		verNum, _ := jsonUint64(m["version"])
		fileCount, _ := jsonUint64(m["files"])
		totalBytes, _ := jsonUint64(m["total_bytes"])
		writeFmt(r.stdout, "v%d  %d files  %s  by %s  %s\n",
			verNum, fileCount, formatArtifactSize(totalBytes), by, jsonStr(m["message"]))
	}
	return nil
}

func (r *adminRunner) runArtifactsPromote(ctx context.Context, a parsedAdminArgs, slug string, vNum uint32) error {
	v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", fmt.Sprintf("/api/artifacts/%s/promote", slug), map[string]any{"version": vNum})
	if err != nil {
		return err
	}
	hub := strings.TrimRight(r.hub, "/")
	return r.printResp(a, v, fmt.Sprintf("%s v%d is live: %s/a/%s/", slug, vNum, hub, slug))
}

func (r *adminRunner) runArtifactsRollback(ctx context.Context, a parsedAdminArgs) error {
	slug, err := artifactSlugArg(a.word(1))
	if err != nil {
		return err
	}
	var to uint32
	if raw := a.word(2); raw != "" {
		vNum, pErr := parseArtifactVersion(raw)
		if pErr != nil {
			return pErr
		}
		to = vNum
	} else {
		v, gErr := r.http.AdminCall(ctx, r.hub, r.token, "GET", fmt.Sprintf("/api/artifacts/%s", slug), nil)
		if gErr != nil {
			return gErr
		}
		art, okArt := v["artifact"].(map[string]any)
		if !okArt {
			return fmt.Errorf("%s has no live version to roll back", slug)
		}
		live, hasLive := jsonUint64(art["live"])
		if !hasLive {
			return fmt.Errorf("%s has no live version to roll back", slug)
		}
		var best uint64
		if versions, okVer := v["versions"].([]any); okVer {
			for _, it := range versions {
				m, ok := it.(map[string]any)
				if !ok {
					continue
				}
				if n, okN := jsonUint64(m["version"]); okN && n < live && n > best {
					best = n
				}
			}
		}
		if best == 0 || best > uint64(^uint32(0)) {
			return fmt.Errorf("%s has no version before v%d", slug, live)
		}
		to = uint32(best)
	}
	return r.runArtifactsPromote(ctx, a, slug, to)
}

func (r *adminRunner) runArtifactsExport(ctx context.Context, a parsedAdminArgs) error {
	slug, err := artifactSlugArg(a.word(1))
	if err != nil {
		return err
	}
	vNum, hasV, err := artifactVersionFlag(a)
	if err != nil {
		return err
	}
	q := ""
	outPath := a.values["--out"]
	if hasV {
		q = fmt.Sprintf("?v=%d", vNum)
		if outPath == "" {
			outPath = fmt.Sprintf("%s-v%d.zip", slug, vNum)
		}
	} else if outPath == "" {
		outPath = slug + ".zip"
	}
	if symErr := safefs.CheckNoSymlinksAlong(outPath); symErr != nil {
		return fmt.Errorf("%s: %w", outPath, symErr)
	}
	if _, lstatErr := os.Lstat(outPath); lstatErr == nil {
		return fmt.Errorf("%s is already there", outPath)
	} else if !errors.Is(lstatErr, os.ErrNotExist) {
		return fmt.Errorf("%s: %w", outPath, lstatErr)
	}
	const maxDownload = int64(artifacts.MaxVersionBytes) + (8 << 20)
	data, err := r.http.BytesCall(ctx, r.hub, r.token, "GET", fmt.Sprintf("/api/artifacts/%s/export.zip%s", slug, q), "", nil, maxDownload)
	if err != nil {
		return err
	}
	if symErr := safefs.CheckNoSymlinksAlong(outPath); symErr != nil {
		return fmt.Errorf("%s: %w", outPath, symErr)
	}
	if _, lstatErr := os.Lstat(outPath); lstatErr == nil {
		return fmt.Errorf("%s is already there", outPath)
	} else if !errors.Is(lstatErr, os.ErrNotExist) {
		return fmt.Errorf("%s: %w", outPath, lstatErr)
	}
	if wErr := safefs.WriteAtomicPath(outPath, data, 0o600); wErr != nil {
		return fmt.Errorf("%s: %w", outPath, wErr)
	}
	writeFmt(r.stdout, "Saved %s (%s)\n", outPath, formatArtifactSize(uint64(len(data))))
	return nil
}

func isValidLowerHexSHA256(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

var artifactPullMaxVersionBytes = int64(artifacts.MaxVersionBytes)

func (r *adminRunner) runArtifactsPull(ctx context.Context, a parsedAdminArgs) error {
	slug, err := artifactSlugArg(a.word(1))
	if err != nil {
		return err
	}
	vNum, hasV, err := artifactVersionFlag(a)
	if err != nil {
		return err
	}
	dir := defaultOrValue(a.values["--out"], slug)
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if symErr := safefs.CheckNoSymlinksAlong(absDir); symErr != nil {
		return fmt.Errorf("%s: %w", dir, symErr)
	}
	if info, lstatErr := os.Lstat(absDir); lstatErr == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s: %w", dir, safefs.ErrSymlink)
		}
		if !info.IsDir() {
			return fmt.Errorf("%s is already there and is not a directory", dir)
		}
		if entries, rErr := os.ReadDir(absDir); rErr != nil {
			return fmt.Errorf("%s: %w", dir, rErr)
		} else if len(entries) > 0 {
			return fmt.Errorf("%s is already there and not empty", dir)
		}
	} else if !errors.Is(lstatErr, os.ErrNotExist) {
		return fmt.Errorf("%s: %w", dir, lstatErr)
	}
	if !hasV {
		s, gErr := r.http.AdminCall(ctx, r.hub, r.token, "GET", fmt.Sprintf("/api/artifacts/%s", slug), nil)
		if gErr != nil {
			return gErr
		}
		art, okArt := s["artifact"].(map[string]any)
		if !okArt {
			return fmt.Errorf("%s has no live or preview version", slug)
		}
		n, ok := jsonUint64(art["live"])
		if !ok {
			n, ok = jsonUint64(art["preview"])
		}
		if !ok || n == 0 || n > uint64(^uint32(0)) {
			return fmt.Errorf("%s has no live or preview version", slug)
		}
		vNum = uint32(n)
	}
	manifestMap, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", fmt.Sprintf("/api/artifacts/%s/v/%d", slug, vNum), nil)
	if err != nil {
		return err
	}
	filesMap, ok := manifestMap["files"].(map[string]any)
	if !ok {
		return errors.New("the hub's manifest isn't valid")
	}
	if len(filesMap) > artifacts.MaxFilesPerVersion {
		return fmt.Errorf("manifest has %d files; a version holds at most %d", len(filesMap), artifacts.MaxFilesPerVersion)
	}
	if declaredTotal, hasTotal := jsonUint64(manifestMap["total_bytes"]); hasTotal && declaredTotal > artifacts.MaxVersionBytes {
		return fmt.Errorf("manifest declares %s; a version holds at most %s", formatArtifactSize(declaredTotal), formatArtifactSize(artifacts.MaxVersionBytes))
	}

	type pullEntry struct {
		rel      string
		cleanRel string
		blobHex  string
	}
	plan := make([]pullEntry, 0, len(filesMap))
	var declaredBytes uint64
	for k, rawEntry := range filesMap {
		entry, okE := rawEntry.(map[string]any)
		if !okE {
			continue
		}
		rel := jsonStr(entry["path"])
		if rel == "" {
			rel = k
		}
		if rel == "" || strings.ContainsRune(rel, 0) || strings.HasPrefix(rel, "/") {
			return fmt.Errorf("unsafe path in manifest: %q", rel)
		}
		cleanRel := filepath.Clean(filepath.FromSlash(rel))
		if filepath.IsAbs(cleanRel) || cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) {
			return fmt.Errorf("unsafe path in manifest: %q", rel)
		}
		blobHex := jsonStr(entry["blob"])
		if !isValidLowerHexSHA256(blobHex) {
			return fmt.Errorf("invalid blob hash for %s", rel)
		}
		if sz, hasSz := jsonUint64(entry["size"]); hasSz {
			if sz > artifacts.MaxVersionBytes-declaredBytes {
				return fmt.Errorf("manifest exceeds maximum version size of %s", formatArtifactSize(artifacts.MaxVersionBytes))
			}
			declaredBytes += sz
		}
		plan = append(plan, pullEntry{
			rel:      rel,
			cleanRel: cleanRel,
			blobHex:  blobHex,
		})
	}
	if symErr := safefs.CheckNoSymlinksAlong(absDir); symErr != nil {
		return fmt.Errorf("%s: %w", dir, symErr)
	}
	if info, lstatErr := os.Lstat(absDir); lstatErr == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s: %w", dir, safefs.ErrSymlink)
		}
	} else if !errors.Is(lstatErr, os.ErrNotExist) {
		return fmt.Errorf("%s: %w", dir, lstatErr)
	}
	if mkErr := os.MkdirAll(absDir, 0o750); mkErr != nil {
		return fmt.Errorf("%s: %w", dir, mkErr)
	}
	const maxPullFileBytes = int64(artifacts.MaxFileBytes)
	maxPullBytes := artifactPullMaxVersionBytes
	var totalBytes int64
	count := 0
	for _, item := range plan {
		remaining := maxPullBytes - totalBytes
		limit := min(maxPullFileBytes, remaining)
		data, bErr := r.http.BytesCall(ctx, r.hub, r.token, "GET", fmt.Sprintf("/api/artifacts/blob/%s", item.blobHex), "", nil, limit)
		if bErr != nil {
			return bErr
		}
		if int64(len(data)) > maxPullBytes-totalBytes {
			return fmt.Errorf("artifact exceeds maximum version size of %s", formatArtifactSize(artifacts.MaxVersionBytes))
		}
		totalBytes += int64(len(data))
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != item.blobHex {
			return fmt.Errorf("%s came back with other bytes than its hash", item.rel)
		}
		dest := filepath.Join(absDir, item.cleanRel)
		parentDir := filepath.Dir(dest)
		if symErr := safefs.CheckNoSymlinksAlong(parentDir); symErr != nil {
			return fmt.Errorf("%s: %w", parentDir, symErr)
		}
		if mkErr := os.MkdirAll(parentDir, 0o750); mkErr != nil {
			return fmt.Errorf("%s: %w", parentDir, mkErr)
		}
		if symErr := safefs.CheckNoSymlinksAlong(dest); symErr != nil {
			return fmt.Errorf("%s: %w", dest, symErr)
		}
		if info, lstatErr := os.Lstat(dest); lstatErr == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("%s: %w", dest, safefs.ErrSymlink)
			}
		} else if !errors.Is(lstatErr, os.ErrNotExist) {
			return fmt.Errorf("%s: %w", dest, lstatErr)
		}
		if wErr := safefs.WriteAtomicPath(dest, data, 0o600); wErr != nil {
			return fmt.Errorf("%s: %w", dest, wErr)
		}
		count++
	}
	writeFmt(r.stdout, "Pulled %s v%d into %s (%d files)\n", slug, vNum, dir, count)
	return nil
}

func (r *adminRunner) runArtifactsComments(ctx context.Context, a parsedAdminArgs) error {
	slug, err := artifactSlugArg(a.word(1))
	if err != nil {
		return err
	}
	vNum, hasV, err := artifactVersionFlag(a)
	if err != nil {
		return err
	}
	var q []string
	if hasV {
		q = append(q, fmt.Sprintf("version=%d", vNum))
	}
	if a.flags["--unresolved"] {
		q = append(q, "unresolved=true")
	}
	path := fmt.Sprintf("/api/artifacts/%s/comments", slug)
	if len(q) > 0 {
		path += "?" + strings.Join(q, "&")
	}
	v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", path, nil)
	if err != nil {
		return err
	}
	if a.isJSON() {
		return writePrettyJSON(r.stdout, v)
	}
	items, okItems := v["comments"].([]any)
	if !okItems || len(items) == 0 {
		writeLine(r.stdout, "No comments.")
		return nil
	}
	for _, it := range items {
		c, ok := it.(map[string]any)
		if !ok {
			continue
		}
		at := ""
		if p := jsonStr(c["path"]); p != "" {
			at = " on " + p
		}
		re := ""
		if rt := jsonStr(c["reply_to"]); rt != "" {
			re = " (reply to " + rt + ")"
		}
		resolved := ""
		if b, okB := c["resolved"].(bool); okB && b {
			resolved = " [resolved]"
		}
		verNum, _ := jsonUint64(c["version"])
		writeFmt(r.stdout, "%s  v%d%s%s%s: %s\n", jsonStr(c["id"]), verNum, at, re, resolved, jsonStr(c["body"]))
	}
	return nil
}

func (r *adminRunner) runArtifactsReply(ctx context.Context, a parsedAdminArgs) error {
	slug, err := artifactSlugArg(a.word(1))
	if err != nil {
		return err
	}
	id, err := safeSeg(a.word(2), "comment")
	if err != nil {
		return err
	}
	body := ""
	if len(a.words) > 3 {
		body = strings.Join(a.words[3:], " ")
	}
	resolve := a.flags["--resolve"]
	if strings.TrimSpace(body) == "" && !resolve {
		return errors.New("say the reply: mxtp artifacts reply <slug> <comment-id> <text>")
	}
	path := fmt.Sprintf("/api/artifacts/%s/comments", slug)
	var last map[string]any
	if strings.TrimSpace(body) != "" {
		last, err = r.http.AdminCall(ctx, r.hub, r.token, "POST", path, map[string]any{
			"reply_to": id,
			"body":     body,
		})
		if err != nil {
			return err
		}
	}
	if resolve {
		last, err = r.http.AdminCall(ctx, r.hub, r.token, "POST", path, map[string]any{
			"resolve":  id,
			"resolved": true,
		})
		if err != nil {
			return err
		}
	}
	if a.isJSON() {
		return writePrettyJSON(r.stdout, last)
	}
	writeFmt(r.stdout, "Answered %s on %s.\n", id, slug)
	return nil
}

func (r *adminRunner) runArtifactsShare(ctx context.Context, a parsedAdminArgs) error {
	slug, err := artifactSlugArg(a.word(1))
	if err != nil {
		return err
	}
	vNum, hasV, err := artifactVersionFlag(a)
	if err != nil {
		return err
	}
	var password any
	if a.flags["--password"] {
		writeFmt(r.stderr, "Password for the link (not shown): ")
		line, rErr := bufio.NewReader(r.stdin).ReadString('\n')
		if rErr != nil && !errors.Is(rErr, io.EOF) {
			return rErr
		}
		password = strings.TrimRight(line, "\r\n")
	}
	var verVal any
	if hasV {
		verVal = vNum
	}
	v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", fmt.Sprintf("/api/admin/artifacts/%s/shares", slug), map[string]any{
		"label":    a.values["--label"],
		"version":  verVal,
		"expires":  defaultOrValue(a.values["--expires"], "never"),
		"password": password,
	})
	if err != nil {
		return err
	}
	shareID := ""
	if shareObj, okS := v["share"].(map[string]any); okS {
		shareID = jsonStr(shareObj["id"])
	}
	return r.printResp(a, v, fmt.Sprintf("Share link %s: %s", shareID, jsonStr(v["url"])))
}

func (r *adminRunner) runArtifactsShares(ctx context.Context, a parsedAdminArgs) error {
	slug, err := artifactSlugArg(a.word(1))
	if err != nil {
		return err
	}
	v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", fmt.Sprintf("/api/admin/artifacts/%s/shares", slug), nil)
	if err != nil {
		return err
	}
	if a.isJSON() {
		return writePrettyJSON(r.stdout, v)
	}
	items, okItems := v["shares"].([]any)
	if !okItems || len(items) == 0 {
		writeLine(r.stdout, "No share links.")
		return nil
	}
	for _, it := range items {
		s, ok := it.(map[string]any)
		if !ok {
			continue
		}
		state := "expired"
		if b, okB := s["live"].(bool); okB && b {
			state = "live"
		} else if b, okB := s["revoked"].(bool); okB && b {
			state = "revoked"
		}
		writeFmt(r.stdout, "%s  %s  %s\n", jsonStr(s["id"]), state, jsonStr(s["label"]))
	}
	return nil
}

func (r *adminRunner) runArtifactsDomains(ctx context.Context, a parsedAdminArgs) error {
	verb := defaultOrValue(a.word(1), "list")
	if verb == "list" {
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", "/api/admin/artifacts/domains", nil)
		if err != nil {
			return err
		}
		if a.isJSON() {
			return writePrettyJSON(r.stdout, v)
		}
		items, okItems := v["domains"].([]any)
		if !okItems || len(items) == 0 {
			writeLine(r.stdout, "No domains.")
			return nil
		}
		for _, it := range items {
			d, ok := it.(map[string]any)
			if !ok {
				continue
			}
			writeFmt(r.stdout, "%s  %v\n", jsonStr(d["name"]), d["status"])
		}
		return nil
	}
	name := a.word(2)
	if name == "" {
		return fmt.Errorf("name the domain: mxtp artifacts domains %s <name>", verb)
	}
	target := a.values["--target"]
	var path string
	switch verb {
	case "add":
		path = "/api/admin/artifacts/domains"
	case "check":
		path = "/api/admin/artifacts/domains/check"
	case "attach":
		path = "/api/admin/artifacts/domains/attach"
	case "remove":
		path = "/api/admin/artifacts/domains/remove"
	default:
		return fmt.Errorf("unknown command: mxtp artifacts domains %s", verb)
	}
	v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", path, map[string]any{
		"name":   name,
		"target": target,
	})
	if err != nil {
		return err
	}
	if a.isJSON() {
		return writePrettyJSON(r.stdout, v)
	}
	switch verb {
	case "add", "check":
		writeFmt(r.stdout, "%s: %v\n", name, v["status"])
		if records, okRec := v["records"].([]any); okRec {
			for _, it := range records {
				rec, ok := it.(map[string]any)
				if !ok {
					continue
				}
				writeFmt(r.stdout, "  %s %s %s\n", jsonStr(rec["type"]), jsonStr(rec["name"]), jsonStr(rec["value"]))
			}
		}
	case "attach":
		writeFmt(r.stdout, "%s now serves %s.\n", name, target)
	default:
		writeFmt(r.stdout, "Removed %s.\n", name)
	}
	return nil
}

func jsonStr(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

func jsonUint64(v any) (uint64, bool) {
	switch n := v.(type) {
	case float64:
		if n < 0 {
			return 0, false
		}
		return uint64(n), true
	case int:
		if n < 0 {
			return 0, false
		}
		return uint64(n), true
	case int64:
		if n < 0 {
			return 0, false
		}
		return uint64(n), true
	case uint64:
		return n, true
	default:
		return 0, false
	}
}

type localArtifactFile struct {
	path  string
	bytes []byte
}

func (r *adminRunner) runArtifactsPublish(ctx context.Context, a parsedAdminArgs) error {
	src := a.word(1)
	if src == "" {
		return errors.New("name the folder or file to publish")
	}
	rawSlug := a.values["--slug"]
	if rawSlug == "" {
		return errors.New("name the artifact with --slug (lowercase letters, digits and -)")
	}
	slug, err := artifacts.NewSiteSlug(rawSlug)
	if err != nil {
		return fmt.Errorf("%q: %w", rawSlug, err)
	}
	target := "live"
	if a.flags["--preview"] {
		target = "preview"
	}
	message := defaultOrValue(a.values["--message"], "Published from the CLI")
	info, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("%s: %w", src, err)
	}
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(src), "."))

	var published map[string]any
	if !info.IsDir() && ext == "zip" {
		const maxDownload = int64(artifacts.MaxVersionBytes) + (8 << 20)
		data, rErr := safefs.ReadBoundedRegular(src, maxDownload)
		if rErr != nil {
			return fmt.Errorf("%s: %w", src, rErr)
		}
		q := fmt.Sprintf("?message=%s&target=%s", url.QueryEscape(message), target)
		if title := a.values["--title"]; title != "" {
			q += "&title=" + url.QueryEscape(title)
		}
		out, bErr := r.http.BytesCall(ctx, r.hub, r.token, "POST", fmt.Sprintf("/api/artifacts/%s/zip%s", slug, q), "application/zip", data, 1<<20)
		if bErr != nil {
			return bErr
		}
		if jErr := json.Unmarshal(out, &published); jErr != nil {
			return jErr
		}
	} else {
		var files []localArtifactFile
		if info.IsDir() {
			files, err = walkArtifactDir(src, r.stderr)
			if err != nil {
				return err
			}
		} else {
			f, sErr := singleArtifactFile(src, ext)
			if sErr != nil {
				return sErr
			}
			files = []localArtifactFile{f}
		}
		published, err = r.uploadArtifactFiles(ctx, string(slug), a.values["--title"], message, target, files)
		if err != nil {
			return err
		}
	}

	if a.isJSON() {
		return r.printResp(a, published, "")
	}
	var ver uint64
	if vf, ok := published["version"].(float64); ok {
		ver = uint64(vf)
	}
	landed, okLanded := published["target"].(string)
	if !okLanded {
		landed = target
	}
	var newBytes, totalBytes uint64
	if nf, ok := published["new_bytes"].(float64); ok {
		newBytes = uint64(nf)
	}
	if tf, ok := published["total_bytes"].(float64); ok {
		totalBytes = uint64(tf)
	}
	hub := strings.TrimRight(r.hub, "/")
	writeFmt(r.stdout, "Published %s v%d (%s): %s new of %s\n", slug, ver, landed, formatArtifactSize(newBytes), formatArtifactSize(totalBytes))
	writeFmt(r.stdout, "Version: %s/a/%s--v%d/\n", hub, slug, ver)
	if landed == "live" {
		writeFmt(r.stdout, "Live: %s/a/%s/\n", hub, slug)
	} else {
		writeFmt(r.stdout, "Preview: %s/artifacts/%s (promote it to make it live)\n", hub, slug)
	}
	for _, w := range jsonStrList(published["warnings"]) {
		writeFmt(r.stderr, "note: %s\n", w)
	}
	return nil
}

func (r *adminRunner) uploadArtifactFiles(ctx context.Context, slug, title, message, target string, files []localArtifactFile) (map[string]any, error) {
	if len(files) == 0 {
		return nil, errors.New("nothing to publish: no files")
	}
	if len(files) > artifacts.MaxFilesPerVersion {
		return nil, fmt.Errorf("%d files; a version holds at most %d", len(files), artifacts.MaxFilesPerVersion)
	}
	var total uint64
	for _, f := range files {
		total += uint64(len(f.bytes))
	}
	if total > artifacts.MaxVersionBytes {
		return nil, fmt.Errorf("%s in all; a version holds at most %s", formatArtifactSize(total), formatArtifactSize(artifacts.MaxVersionBytes))
	}

	var configPtr *string
	byID := make(map[string]localArtifactFile, len(files))
	wire := make([]map[string]any, 0, len(files))
	for _, f := range files {
		if f.path == "artifact.toml" || f.path == "mixtape.toml" {
			if !utf8.Valid(f.bytes) {
				return nil, fmt.Errorf("%s isn't text", f.path)
			}
			s := string(f.bytes)
			configPtr = &s
			continue
		}
		sum := sha256.Sum256(f.bytes)
		id := hex.EncodeToString(sum[:])
		wire = append(wire, map[string]any{
			"path":   f.path,
			"sha256": id,
			"size":   len(f.bytes),
		})
		byID[id] = f
	}
	body := map[string]any{
		"slug":    slug,
		"files":   wire,
		"message": message,
		"target":  target,
	}
	if title != "" {
		body["title"] = title
	}
	if configPtr != nil {
		body["config"] = *configPtr
	}
	started, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", fmt.Sprintf("/api/artifacts/%s/publish/start", slug), body)
	if err != nil {
		return nil, err
	}
	draftRaw, okDraft := started["draft"].(string)
	if !okDraft {
		return nil, errors.New("the hub didn't return a draft id")
	}
	draft, err := safeSeg(draftRaw, "draft")
	if err != nil {
		return nil, err
	}
	for _, id := range jsonStrList(started["missing"]) {
		f, ok := byID[id]
		if !ok {
			return nil, fmt.Errorf("the hub asked for a blob it wasn't sent: %s", id)
		}
		if _, bErr := r.http.BytesCall(ctx, r.hub, r.token, "PUT", fmt.Sprintf("/api/artifacts/%s/draft/%s/blob/%s", slug, draft, id), "application/octet-stream", f.bytes, 1<<20); bErr != nil {
			return nil, bErr
		}
	}
	for _, w := range jsonStrList(started["warnings"]) {
		writeFmt(r.stderr, "note: %s\n", w)
	}
	return r.http.AdminCall(ctx, r.hub, r.token, "POST", fmt.Sprintf("/api/artifacts/%s/draft/%s/finish", slug, draft), nil)
}

func singleArtifactFile(src, ext string) (localArtifactFile, error) {
	data, err := safefs.ReadBoundedRegular(src, int64(artifacts.MaxFileBytes))
	if err != nil {
		return localArtifactFile{}, fmt.Errorf("%s: %w", src, err)
	}
	name := filepath.Base(src)
	switch ext {
	case "html", "htm":
		name = "index.html"
	case "md", "markdown":
		name = "index.md"
	}
	return localArtifactFile{path: name, bytes: data}, nil
}

func walkArtifactDir(root string, stderr io.Writer) ([]localArtifactFile, error) {
	var out []localArtifactFile
	stack := []string{root}
	var total uint64
	for len(stack) > 0 {
		dir := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", dir, err)
		}
		for _, e := range entries {
			name := e.Name()
			if name == ".git" || name == ".DS_Store" || name == "__MACOSX" {
				continue
			}
			full := filepath.Join(dir, name)
			info, lerr := os.Lstat(full)
			if lerr != nil {
				return nil, lerr
			}
			rel, rErr := filepath.Rel(root, full)
			if rErr != nil {
				return nil, rErr
			}
			rel = filepath.ToSlash(rel)
			switch {
			case info.Mode()&os.ModeSymlink != 0:
				writeFmt(stderr, "note: left out %s (a link)\n", rel)
			case info.IsDir():
				stack = append(stack, full)
			case info.Mode().IsRegular():
				total += uint64(info.Size()) //nolint:gosec // non-negative file size
				if total > artifacts.MaxVersionBytes {
					return nil, fmt.Errorf("%s holds more than %s, the most one version holds", root, formatArtifactSize(artifacts.MaxVersionBytes))
				}
				data, rdErr := safefs.ReadBoundedRegular(full, int64(artifacts.MaxFileBytes))
				if rdErr != nil {
					return nil, fmt.Errorf("%s: %w", full, rdErr)
				}
				out = append(out, localArtifactFile{path: rel, bytes: data})
			}
		}
	}
	slices.SortFunc(out, func(a, b localArtifactFile) int {
		return strings.Compare(a.path, b.path)
	})
	return out, nil
}

func formatArtifactSize(n uint64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MiB", float64(n)/float64(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KiB", float64(n)/1024.0)
	default:
		return fmt.Sprintf("%d B", n)
	}
}

func jsonStrList(raw any) []string {
	arr, ok := raw.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, it := range arr {
		if s, okS := it.(string); okS {
			out = append(out, s)
		}
	}
	return out
}

func defaultOrValue(v, def string) string {
	if v != "" {
		return v
	}
	return def
}

func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func readSecretFromReader(r io.Reader) (SecretString, error) {
	br := bufio.NewReader(io.LimitReader(r, 16*1024))
	line, err := br.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return SecretString{}, err
	}
	tok := NewSecretString(line)
	if tok.IsEmpty() {
		return SecretString{}, errors.New("no secret provided on stdin")
	}
	return tok, nil
}

// --- Local subcommands wired to internal/cookies, internal/board, internal/overlay, internal/relay ---

var cookiesValueFlags = []string{
	"--browser", "--port", "--url", "--cdp-port", "--state-file",
	"--listen", "--auth-token-file", "--hub-host",
}

func isLocalCookieSubcmd(args []string) bool {
	if len(args) > 0 {
		switch args[0] {
		case "enable", "disable", "status", "doctor", "sync", "discover", "launch", "browser-mcp":
			return true
		default:
			return false
		}
	}
	return true
}

func runLocalCookiesCLI(ctx context.Context, paths Paths, args []string, stdout io.Writer) error {
	return runLocalCookiesCLIWithIO(ctx, paths, args, strings.NewReader(""), stdout, io.Discard)
}

func runLocalCookiesCLIWithIO(ctx context.Context, paths Paths, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	sub := "status"
	rest := []string{}
	if len(args) > 0 {
		sub = args[0]
		rest = args[1:]
	}
	switch sub {
	case "status":
		cfg, err := LoadConfig(paths.Config)
		if err != nil {
			return err
		}
		sink := cookies.LoadSinkState(paths.CookiesState)
		pol, _, polErr := NewCookieTransport().FetchPolicy(ctx, cfg.Hub, cfg.Token.Expose(), nil)
		if slices.Contains(rest, "--json") {
			var hubJSON any
			if polErr != nil {
				hubJSON = map[string]any{"error": polErr.Error()}
			} else if pol != nil {
				hubJSON = map[string]any{
					"enabled":        pol.Enabled,
					"role":           pol.Role,
					"browser":        pol.Browser,
					"policy_version": pol.Policy.Version,
				}
			}
			browsers := cfg.Cookies.Browsers
			if browsers == nil {
				browsers = []string{}
			}
			return writePrettyJSON(stdout, map[string]any{
				"consent": map[string]any{
					"source": cfg.Cookies.Source,
					"sink":   cfg.Cookies.Sink,
				},
				"cdp_port": cfg.Cookies.EffectiveCDPPort(),
				"browsers": browsers,
				"sink": map[string]any{
					"applied_gen": sink.AppliedGen,
					"injected":    len(sink.Injected),
					"injected_at": sink.InjectedAt,
				},
				"hub": hubJSON,
			})
		}
		srcWord := "off"
		if cfg.Cookies.Source {
			srcWord = "on"
		}
		writeFmt(stdout, "This machine: source consent %s, sink controlled by hub (CDP port %d).\n",
			srcWord, cfg.Cookies.EffectiveCDPPort())
		if len(cfg.Cookies.Browsers) > 0 {
			writeFmt(stdout, "Reads: %s\n", strings.Join(cfg.Cookies.Browsers, ", "))
		}
		switch {
		case polErr != nil:
			writeFmt(stdout, "The hub couldn't be asked: %v\n", polErr)
		case pol != nil && !pol.Enabled:
			writeLine(stdout, "The hub: cookie sync off.")
		case pol != nil:
			writeFmt(stdout, "The hub: this machine's role is %s.\n", pol.Role.Slug())
		}
		if len(sink.Injected) > 0 || sink.AppliedGen > 0 {
			writeFmt(stdout, "Injected: %d cookies, generation %d.\n", len(sink.Injected), sink.AppliedGen)
		}
		return nil
	case "discover":
		var blocked []string
		var hardHosts []string
		cfg, cfgErr := LoadConfig(paths.Config)
		var policy *cookies.PolicyAnswer
		if cfgErr == nil {
			if host, ok := cookies.HubHost(cfg.Hub); ok {
				blocked = append(blocked, host)
				hardHosts = append(hardHosts, host)
			}
			if ans, _, pErr := NewCookieTransport().FetchPolicy(ctx, cfg.Hub, cfg.Token.Expose(), nil); pErr == nil && ans != nil {
				policy = ans
				for _, h := range ans.HardBlockHosts {
					blocked = append(blocked, h)
					hardHosts = append(hardHosts, h)
				}
				for _, rule := range ans.Policy.Rules {
					if rule.Verdict == cookies.VerdictRevoke {
						blocked = append(blocked, rule.Pattern)
					}
				}
			}
		}
		slices.Sort(blocked)
		blocked = slices.Compact(blocked)
		slices.Sort(hardHosts)
		hardHosts = slices.Compact(hardHosts)

		osKind := cookies.OSLinux
		if runtime.GOOS == "darwin" {
			osKind = cookies.OSMacOS
		}
		found := cookies.DiscoverDomains(paths.Home, osKind, blocked)
		type discoverRow struct {
			Domain      string   `json:"domain"`
			Browsers    []string `json:"browsers"`
			InAllowlist *bool    `json:"in_allowlist"`
		}
		rows := make([]discoverRow, 0, len(found))
		for _, d := range found {
			bs := make([]string, 0, len(d.Browsers))
			for _, b := range d.Browsers {
				bs = append(bs, b.Slug())
			}
			var inAllow *bool
			if policy != nil {
				v := policy.Policy.DomainStatus(d.Domain, hardHosts) == cookies.StatusKept
				inAllow = &v
			}
			rows = append(rows, discoverRow{
				Domain:      d.Domain,
				Browsers:    bs,
				InAllowlist: inAllow,
			})
		}
		if slices.Contains(rest, "--json") {
			return writePrettyJSON(stdout, struct {
				HubChecked     bool          `json:"hub_checked"`
				ZeroDecryption bool          `json:"zero_decryption"`
				Domains        []discoverRow `json:"domains"`
			}{
				HubChecked:     policy != nil,
				ZeroDecryption: true,
				Domains:        rows,
			})
		}
		if len(found) == 0 {
			writeLine(stdout, "No non-sensitive browser cookie domains found (read-only, zero decryption).")
			return nil
		}
		noun := "domains"
		if len(found) == 1 {
			noun = "domain"
		}
		writeFmt(stdout, "Discovered %d site %s in local browsers (read-only, zero decryption):\n", len(found), noun)
		for i, d := range found {
			names := make([]string, 0, len(d.Browsers))
			for _, b := range d.Browsers {
				names = append(names, b.DisplayName())
			}
			suffix := ""
			if rows[i].InAllowlist != nil && *rows[i].InAllowlist {
				suffix = "  [in allowlist]"
			}
			writeFmt(stdout, "  %s  (%s)%s\n", d.Domain, strings.Join(names, ", "), suffix)
		}
		if cfgErr == nil {
			writeFmt(stdout, "Add sites to your allowlist on %s/cookies.\n", strings.TrimRight(cfg.Hub, "/"))
		}
		return nil
	case "enable":
		cfg, err := LoadConfig(paths.Config)
		if err != nil {
			return err
		}
		var enableSource, enableSink bool
		var browsers []string
		for len(rest) > 0 {
			arg := rest[0]
			rest = rest[1:]
			switch arg {
			case "--source":
				enableSource = true
			case "--sink":
				enableSink = true
			case "--cdp-port":
				if len(rest) == 0 {
					return errors.New("--cdp-port requires a port")
				}
				val := rest[0]
				rest = rest[1:]
				p, pErr := strconv.ParseUint(val, 10, 16)
				if pErr != nil || p == 0 {
					return errors.New("invalid --cdp-port")
				}
				cfg.Cookies.CDPPort = uint16(p)
			case "--browser":
				if len(rest) == 0 {
					return errors.New("--browser requires a browser spec")
				}
				spec := rest[0]
				rest = rest[1:]
				slug, _, _ := strings.Cut(spec, ":")
				if _, ok := cookies.BrowserFromSlug(strings.ToLower(slug)); !ok {
					return fmt.Errorf("%q isn't a browser mxtp knows", spec)
				}
				browsers = append(browsers, spec)
			default:
				return fmt.Errorf("unknown flag %q", arg)
			}
		}
		if !enableSource && !enableSink {
			return errors.New("pass --source, --sink, or both")
		}
		cfg.Cookies.Source = cfg.Cookies.Source || enableSource
		cfg.Cookies.Sink = cfg.Cookies.Sink || enableSink
		if len(browsers) > 0 {
			cfg.Cookies.Browsers = browsers
		}
		if err := cfg.Save(paths.Config); err != nil {
			return err
		}
		cookies.ReportConsent(ctx, cookies.SyncConfig{
			Home:      paths.Home,
			StatePath: paths.CookiesState,
			HubURL:    cfg.Hub,
			Token:     cfg.Token.Expose(),
			Local: cookies.LocalConfig{
				Source:   cfg.Cookies.Source,
				Sink:     cfg.Cookies.Sink,
				Browsers: cfg.Cookies.Browsers,
				CDPPort:  cfg.Cookies.EffectiveCDPPort(),
			},
		}, NewCookieTransport())
		if enableSource {
			writeLine(stdout, "This machine may now send its browser's cookies to the hub, once the owner makes it a source there; only cookies the owner's policy keeps leave it.")
		}
		if enableSink {
			writeFmt(stdout, "Sinks are controlled from the hub (set this machine's role to Sink or Both there). Saved CDP port %d; run `mxtp cookies launch` to open a synced Chromium browser.\n", cfg.Cookies.EffectiveCDPPort())
		}
		return nil
	case "disable":
		cfg, err := LoadConfig(paths.Config)
		if err != nil {
			return err
		}
		disableSource := slices.Contains(rest, "--source")
		disableSink := slices.Contains(rest, "--sink")
		if !disableSource && !disableSink {
			disableSource = true
			disableSink = true
		}
		var rmErr error
		if disableSink {
			n, err := cookies.RemoveInjected(ctx, paths.CookiesState, cfg.Cookies.EffectiveCDPPort())
			if err != nil {
				rmErr = err
			} else if n > 0 {
				writeFmt(stdout, "Removed the %d cookies mxtp injected into the browser.\n", n)
			}
		}
		if disableSource {
			cfg.Cookies.Source = false
		}
		if disableSink {
			cfg.Cookies.Sink = false
		}
		if err := cfg.Save(paths.Config); err != nil {
			return err
		}
		cookies.ReportConsent(ctx, cookies.SyncConfig{
			Home:      paths.Home,
			StatePath: paths.CookiesState,
			HubURL:    cfg.Hub,
			Token:     cfg.Token.Expose(),
			Local: cookies.LocalConfig{
				Source:   cfg.Cookies.Source,
				Sink:     cfg.Cookies.Sink,
				Browsers: cfg.Cookies.Browsers,
				CDPPort:  cfg.Cookies.EffectiveCDPPort(),
			},
		}, NewCookieTransport())
		srcWord := "off"
		if cfg.Cookies.Source {
			srcWord = "on"
		}
		writeFmt(stdout, "This machine's source consent: %s (sinks are controlled from the hub).\n", srcWord)
		return rmErr
	case "sync":
		cfg, err := LoadConfig(paths.Config)
		if err != nil {
			return err
		}
		localCfg := cookies.LocalConfig{
			Source:   cfg.Cookies.Source,
			Sink:     cfg.Cookies.Sink,
			Browsers: cfg.Cookies.Browsers,
			CDPPort:  cfg.Cookies.EffectiveCDPPort(),
		}
		force := slices.Contains(rest, "--force")
		ticked, err := runCookieSyncDetailed(ctx, paths, cfg, localCfg, NewCookieTransport(), nil, force)
		for _, line := range ticked.Lines {
			writeLine(stdout, line)
		}
		return err
	case "doctor":
		var asJSON bool
		var filterBrowser *cookies.Browser
		for i := 0; i < len(rest); i++ {
			arg := rest[i]
			switch {
			case arg == "--json":
				asJSON = true
			case arg == "--browser":
				if i+1 >= len(rest) {
					return errors.New("--browser requires a browser name")
				}
				i++
				raw := rest[i]
				b, ok := cookies.BrowserFromSlug(strings.ToLower(strings.TrimSpace(raw)))
				if !ok {
					return fmt.Errorf("%q isn't a browser mxtp knows", raw)
				}
				filterBrowser = &b
			case strings.HasPrefix(arg, "--browser="):
				raw := strings.TrimPrefix(arg, "--browser=")
				b, ok := cookies.BrowserFromSlug(strings.ToLower(strings.TrimSpace(raw)))
				if !ok {
					return fmt.Errorf("%q isn't a browser mxtp knows", raw)
				}
				filterBrowser = &b
			default:
				return fmt.Errorf("%s isn't an option here", arg)
			}
		}
		osKind := cookies.CurrentOS()
		in := cookies.DoctorInput{
			Home:          paths.Home,
			StatePath:     paths.CookiesState,
			OS:            osKind,
			Local:         cookies.LocalConfig{CDPPort: cookies.DefaultCDPPort},
			Transport:     NewCookieTransport(),
			FilterBrowser: filterBrowser,
		}
		if cfg, cfgErr := LoadConfig(paths.Config); cfgErr == nil {
			in.Paired = true
			in.HubURL = cfg.Hub
			in.Token = cfg.Token.Expose()
			in.Local = cookies.LocalConfig{
				Source:   cfg.Cookies.Source,
				Sink:     cfg.Cookies.Sink,
				Browsers: cfg.Cookies.Browsers,
				CDPPort:  cfg.Cookies.EffectiveCDPPort(),
			}
		}
		rep := cookies.RunDoctor(ctx, in)
		if asJSON {
			return writePrettyJSON(stdout, rep)
		}
		for _, line := range rep.Lines {
			writeLine(stdout, line)
		}
		return nil
	case "launch":
		parsed, err := parseCookiesLaunchArgs(rest)
		if err != nil {
			return err
		}
		cfg, cfgErr := LoadConfig(paths.Config)
		port := cookies.DefaultCDPPort
		var configuredBrowsers []string
		if cfgErr == nil {
			port = cfg.Cookies.EffectiveCDPPort()
			configuredBrowsers = cfg.Cookies.Browsers
		}
		if parsed.port > 0 {
			port = parsed.port
		}
		opened, err := cookies.LaunchSinkBrowser(ctx, cookies.LaunchOptions{
			Home:       paths.Home,
			ProfileDir: cookies.SinkProfileDir(filepath.Dir(paths.State)),
			Port:       port,
			OS:         cookies.CurrentOS(),
			Preferred:  parsed.preferred,
			Configured: configuredBrowsers,
			URL:        parsed.startURL,
			Headless:   parsed.headless,
			NoSandbox:  parsed.noSandbox,
		})
		if err != nil {
			return err
		}
		if parsed.asJSON {
			return writePrettyJSON(stdout, opened)
		}
		if opened.AlreadyRunning {
			writeFmt(stdout, "Already running: %s on 127.0.0.1:%d.\n", opened.Browser, opened.Port)
		} else {
			writeFmt(stdout, "Opened %s on 127.0.0.1:%d (profile %s).\n", opened.Browser, opened.Port, DisplayPath(paths.Home, opened.ProfileDir))
		}
		if cfgErr == nil {
			localCfg := cookies.LocalConfig{
				Source:   cfg.Cookies.Source,
				Sink:     cfg.Cookies.Sink,
				Browsers: cfg.Cookies.Browsers,
				CDPPort:  opened.Port,
			}
			ticked, tErr := runCookieSyncDetailed(ctx, paths, cfg, localCfg, NewCookieTransport(), nil, false)
			for _, line := range ticked.Lines {
				writeLine(stdout, line)
			}
			if tErr != nil {
				return tErr
			}
		}
		return nil
	case "browser-mcp":
		mcpCfg, err := parseBrowserMCPConfig(paths, rest)
		if err != nil {
			return err
		}
		srv, err := cookies.NewBrowserMCPServer(mcpCfg)
		if err != nil {
			return err
		}
		defer func() {
			if closeErr := srv.Close(); closeErr != nil {
				_ = closeErr
			}
		}()
		if strings.TrimSpace(mcpCfg.ListenAddr) != "" {
			writeFmt(stderr, "mxtp cookies browser-mcp: listening on %s (CDP 127.0.0.1:%d)\n", mcpCfg.ListenAddr, mcpCfg.CDPPort)
			return srv.ServeHTTP(ctx)
		}
		return srv.ServeStdio(ctx, stdin, stdout)
	default:
		return fmt.Errorf("unknown cookies subcommand %q", sub)
	}
}

type cookiesLaunchFlags struct {
	preferred *cookies.Browser
	port      uint16
	startURL  string
	headless  bool
	noSandbox bool
	asJSON    bool
}

func parseCookiesLaunchArgs(rest []string) (cookiesLaunchFlags, error) {
	var out cookiesLaunchFlags
	for i := 0; i < len(rest); i++ {
		arg := rest[i]
		nextVal := func(flag string) (string, error) {
			i++
			if i >= len(rest) {
				return "", fmt.Errorf("%s needs a value", flag)
			}
			return rest[i], nil
		}
		switch {
		case arg == "--json":
			out.asJSON = true
		case arg == "--headless":
			out.headless = true
		case arg == "--no-sandbox":
			out.noSandbox = true
		case arg == "--browser":
			raw, err := nextVal("--browser")
			if err != nil {
				return out, err
			}
			b, ok := cookies.BrowserFromSlug(strings.ToLower(strings.TrimSpace(raw)))
			if !ok {
				return out, fmt.Errorf("%q isn't a browser mxtp knows", raw)
			}
			out.preferred = &b
		case strings.HasPrefix(arg, "--browser="):
			raw := strings.TrimPrefix(arg, "--browser=")
			b, ok := cookies.BrowserFromSlug(strings.ToLower(strings.TrimSpace(raw)))
			if !ok {
				return out, fmt.Errorf("%q isn't a browser mxtp knows", raw)
			}
			out.preferred = &b
		case arg == "--port":
			raw, err := nextVal("--port")
			if err != nil {
				return out, err
			}
			p, pErr := strconv.ParseUint(raw, 10, 16)
			if pErr != nil || p == 0 {
				return out, fmt.Errorf("--port takes a port number, not %q", raw)
			}
			out.port = uint16(p)
		case strings.HasPrefix(arg, "--port="):
			raw := strings.TrimPrefix(arg, "--port=")
			p, pErr := strconv.ParseUint(raw, 10, 16)
			if pErr != nil || p == 0 {
				return out, fmt.Errorf("--port takes a port number, not %q", raw)
			}
			out.port = uint16(p)
		case arg == "--url":
			raw, err := nextVal("--url")
			if err != nil {
				return out, err
			}
			out.startURL = raw
		case strings.HasPrefix(arg, "--url="):
			out.startURL = strings.TrimPrefix(arg, "--url=")
		default:
			return out, fmt.Errorf("%s isn't an option here", arg)
		}
	}
	return out, nil
}

func parseBrowserMCPConfig(paths Paths, rest []string) (cookies.BrowserMCPConfig, error) {
	var explicitPort uint16
	var stateFile string
	var listenAddr string
	var authTokenFile string
	var hubHost string

	for i := 0; i < len(rest); i++ {
		arg := rest[i]
		nextVal := func(flag string) (string, error) {
			i++
			if i >= len(rest) {
				return "", fmt.Errorf("%s needs a value", flag)
			}
			return rest[i], nil
		}
		switch {
		case arg == "--cdp-port":
			raw, err := nextVal("--cdp-port")
			if err != nil {
				return cookies.BrowserMCPConfig{}, err
			}
			p, pErr := strconv.ParseUint(raw, 10, 16)
			if pErr != nil || p == 0 {
				return cookies.BrowserMCPConfig{}, fmt.Errorf("--cdp-port takes a port number, not %q", raw)
			}
			explicitPort = uint16(p)
		case strings.HasPrefix(arg, "--cdp-port="):
			raw := strings.TrimPrefix(arg, "--cdp-port=")
			p, pErr := strconv.ParseUint(raw, 10, 16)
			if pErr != nil || p == 0 {
				return cookies.BrowserMCPConfig{}, fmt.Errorf("--cdp-port takes a port number, not %q", raw)
			}
			explicitPort = uint16(p)
		case arg == "--state-file":
			raw, err := nextVal("--state-file")
			if err != nil {
				return cookies.BrowserMCPConfig{}, err
			}
			stateFile = raw
		case strings.HasPrefix(arg, "--state-file="):
			stateFile = strings.TrimPrefix(arg, "--state-file=")
		case arg == "--listen":
			raw, err := nextVal("--listen")
			if err != nil {
				return cookies.BrowserMCPConfig{}, err
			}
			listenAddr = raw
		case strings.HasPrefix(arg, "--listen="):
			listenAddr = strings.TrimPrefix(arg, "--listen=")
		case arg == "--auth-token-file":
			raw, err := nextVal("--auth-token-file")
			if err != nil {
				return cookies.BrowserMCPConfig{}, err
			}
			authTokenFile = raw
		case strings.HasPrefix(arg, "--auth-token-file="):
			authTokenFile = strings.TrimPrefix(arg, "--auth-token-file=")
		case arg == "--hub-host":
			raw, err := nextVal("--hub-host")
			if err != nil {
				return cookies.BrowserMCPConfig{}, err
			}
			hubHost = raw
		case strings.HasPrefix(arg, "--hub-host="):
			hubHost = strings.TrimPrefix(arg, "--hub-host=")
		default:
			return cookies.BrowserMCPConfig{}, fmt.Errorf("%s isn't an option here", arg)
		}
	}

	cfg, cfgErr := LoadConfig(paths.Config)
	port := cookies.DefaultCDPPort
	if cfgErr == nil {
		port = cfg.Cookies.EffectiveCDPPort()
		if strings.TrimSpace(hubHost) == "" {
			if derived, ok := cookies.HubHost(cfg.Hub); ok {
				hubHost = derived
			}
		}
	}
	if explicitPort > 0 {
		port = explicitPort
	}
	if strings.TrimSpace(stateFile) == "" {
		stateFile = paths.CookiesState
	}

	return cookies.BrowserMCPConfig{
		CDPPort:       port,
		StateFile:     stateFile,
		ListenAddr:    listenAddr,
		AuthTokenFile: authTokenFile,
		HubHost:       hubHost,
		OS:            cookies.CurrentOS(),
	}, nil
}

func runLocalBoardCLI(ctx context.Context, paths Paths, args []string, stdout, stderr io.Writer) error {
	return runBoardCLI(ctx, paths, args, stdout, stderr)
}

const t3OverlayUsage = "usage: mxtp t3-overlay [serve] [--port N] [--frontend-dir DIR] | enable [--configure-t3-desktop] [--port N] [--frontend-dir DIR] | disable | status [--json]"

func parseOverlayServeArgs(paths Paths, args []string) (uint16, string, error) {
	t3, err := LoadT3Config(paths.Config)
	if err != nil {
		return 0, "", err
	}
	port := t3.OverlayPort
	if port == 0 {
		port = DefaultT3OverlayPort
	}
	rawFrontendDir := t3.OverlayFrontendDir

	rest := args
	for len(rest) > 0 {
		arg := rest[0]
		rest = rest[1:]
		switch {
		case arg == "--port":
			if len(rest) == 0 {
				return 0, "", errors.New("--port requires a port number between 1 and 65535")
			}
			p, pErr := overlay.ParseOverlayPort(rest[0])
			if pErr != nil {
				return 0, "", pErr
			}
			port = p
			rest = rest[1:]
		case strings.HasPrefix(arg, "--port="):
			p, pErr := overlay.ParseOverlayPort(strings.TrimPrefix(arg, "--port="))
			if pErr != nil {
				return 0, "", pErr
			}
			port = p
		case arg == "--frontend-dir":
			if len(rest) == 0 {
				return 0, "", errors.New("--frontend-dir requires a directory path")
			}
			rawFrontendDir = rest[0]
			rest = rest[1:]
		case strings.HasPrefix(arg, "--frontend-dir="):
			rawFrontendDir = strings.TrimPrefix(arg, "--frontend-dir=")
		default:
			return 0, "", errors.New(t3OverlayUsage)
		}
	}

	frontendDir, err := overlay.ResolveFrontendDir(paths.Home, rawFrontendDir)
	if err != nil {
		return 0, "", err
	}
	if frontendDir != "" {
		if err := overlay.ValidateFrontendDirWithIndex(frontendDir); err != nil {
			return 0, "", err
		}
	}
	return port, frontendDir, nil
}

func runT3OverlayServe(ctx context.Context, paths Paths, args []string, stdout io.Writer) error {
	port, frontendDir, err := parseOverlayServeArgs(paths, args)
	if err != nil {
		return err
	}
	ovState, err := overlay.NewState(paths.OverlayPaths(), port)
	if err != nil {
		return err
	}
	ovState.FrontendDir = frontendDir
	lc := net.ListenConfig{}
	ln, err := lc.Listen(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return err
	}
	if frontendDir != "" {
		writeFmt(stdout, "Serving T3 overlay at %s (frontend: %s)\n", overlay.LoopbackURL(port), frontendDir)
	} else {
		writeFmt(stdout, "Serving T3 overlay at %s\n", overlay.LoopbackURL(port))
	}
	return ovState.ServeWithSession(ctx, ln)
}

func runT3OverlayEnableWith(
	ctx context.Context,
	paths Paths,
	rest []string,
	stdout io.Writer,
	installSvc func(context.Context, string) error,
) error {
	configureDesktop := false
	var explicitPort *uint16
	var explicitFrontendDir *string
	for len(rest) > 0 {
		arg := rest[0]
		rest = rest[1:]
		switch {
		case arg == "--configure-t3-desktop":
			configureDesktop = true
		case arg == "--port":
			if len(rest) == 0 {
				return errors.New("--port requires a port number between 1 and 65535")
			}
			p, err := overlay.ParseOverlayPort(rest[0])
			if err != nil {
				return err
			}
			explicitPort = &p
			rest = rest[1:]
		case strings.HasPrefix(arg, "--port="):
			p, err := overlay.ParseOverlayPort(strings.TrimPrefix(arg, "--port="))
			if err != nil {
				return err
			}
			explicitPort = &p
		case arg == "--frontend-dir":
			if len(rest) == 0 {
				return errors.New(`--frontend-dir requires a directory path (or --frontend-dir="" to clear)`)
			}
			v := rest[0]
			explicitFrontendDir = &v
			rest = rest[1:]
		case strings.HasPrefix(arg, "--frontend-dir="):
			v := strings.TrimPrefix(arg, "--frontend-dir=")
			explicitFrontendDir = &v
		default:
			return fmt.Errorf("unknown option %q for `mxtp t3-overlay enable`\n%s", arg, t3OverlayUsage)
		}
	}
	if explicitFrontendDir != nil && *explicitFrontendDir != "" {
		resolved, err := overlay.ResolveFrontendDir(paths.Home, *explicitFrontendDir)
		if err != nil {
			return err
		}
		if err := overlay.ValidateFrontendDirWithIndex(resolved); err != nil {
			return err
		}
	}
	if _, statErr := os.Lstat(paths.Config); statErr != nil {
		if errors.Is(statErr, os.ErrNotExist) {
			return errors.New("pair this machine with Mixtape first (mxtp pair) before turning on the T3 Code overlay")
		}
		return fmt.Errorf("can't inspect %s: %w", paths.Config, statErr)
	}
	updated, err := UpdateT3Config(paths.Config, func(c *T3Config) {
		c.Overlay = true
		if explicitPort != nil {
			c.OverlayPort = *explicitPort
		}
		if explicitFrontendDir != nil {
			c.OverlayFrontendDir = *explicitFrontendDir
		}
	})
	if err != nil {
		return err
	}
	port := updated.OverlayPort
	id, err := overlay.LoadOrCreateIdentity(paths.T3OverlayKey)
	if err != nil {
		return err
	}
	defer id.Zero()
	if installSvc == nil {
		installSvc = overlay.InstallAndStartService
	}
	if svcErr := installSvc(ctx, paths.Home); svcErr != nil {
		return svcErr
	}
	if configureDesktop {
		if _, cfgErr := overlay.ConfigureT3Desktop(paths.Home, port, id.PublicKeyB64URL()); cfgErr != nil {
			return cfgErr
		}
	}
	writeFmt(stdout, "Enabled T3 overlay on %s.\n", overlay.LoopbackURL(port))
	return nil
}

func runT3OverlayCLI(ctx context.Context, paths Paths, args []string, stdout io.Writer) error {
	ovPaths := paths.OverlayPaths()
	if len(args) == 0 {
		return runT3OverlayServe(ctx, paths, nil, stdout)
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "-h", "--help", "help":
		writeLine(stdout, t3OverlayUsage)
		return nil
	case "status":
		asJSON := false
		switch {
		case len(rest) == 0:
		case len(rest) == 1 && rest[0] == "--json":
			asJSON = true
		default:
			return errors.New("usage: mxtp t3-overlay status [--json]")
		}
		st := overlay.CollectT3Status(ctx, ovPaths)
		if asJSON {
			return writePrettyJSON(stdout, st)
		}
		if st.FrontendDir != "" {
			writeFmt(stdout, "T3 overlay: enabled=%v service=%s listening=%v url=%s frontend_dir=%s\n", st.Enabled, st.Service, st.Listening, st.URL, st.FrontendDir)
		} else {
			writeFmt(stdout, "T3 overlay: enabled=%v service=%s listening=%v url=%s\n", st.Enabled, st.Service, st.Listening, st.URL)
		}
		return nil
	case "enable":
		return runT3OverlayEnableWith(ctx, paths, rest, stdout, overlay.InstallAndStartService)
	case "disable":
		if len(rest) > 0 {
			return errors.New("usage: mxtp t3-overlay disable")
		}
		if _, err := overlay.DisableT3OverlayWith(ovPaths, func(home string) error {
			return overlay.StopAndRemoveService(ctx, home)
		}); err != nil {
			return err
		}
		writeLine(stdout, "Disabled T3 overlay.")
		return nil
	case "serve":
		return runT3OverlayServe(ctx, paths, rest, stdout)
	default:
		if sub == "--port" || strings.HasPrefix(sub, "--port=") ||
			sub == "--frontend-dir" || strings.HasPrefix(sub, "--frontend-dir=") {
			return runT3OverlayServe(ctx, paths, args, stdout)
		}
		return errors.New(t3OverlayUsage)
	}
}

func runHerdrOverlayCLI(ctx context.Context, paths Paths, args []string, stdout io.Writer) error {
	const usage = "usage: mxtp herdr-overlay [enable [--port N] | disable | status [--json]]"
	ovPaths := paths.OverlayPaths()
	env := overlay.ThemeEnvFromPaths(ovPaths)
	sub := "status"
	var rest []string
	if len(args) > 0 {
		sub = args[0]
		rest = args[1:]
	}
	switch sub {
	case "-h", "--help", "help":
		writeLine(stdout, usage)
		return nil
	case "status":
		asJSON := false
		switch {
		case len(rest) == 0:
		case len(rest) == 1 && rest[0] == "--json":
			asJSON = true
		default:
			return errors.New("usage: mxtp herdr-overlay status [--json]")
		}
		st := overlay.CollectHerdrStatus(ctx, ovPaths)
		if asJSON {
			return writePrettyJSON(stdout, st)
		}
		writeFmt(stdout, "Herdr overlay: installed=%v listening=%v url=%s\n", st.ModInstalled, st.Listening, st.URL)
		return nil
	case "enable":
		var portPtr *uint16
		for len(rest) > 0 {
			arg := rest[0]
			rest = rest[1:]
			switch {
			case arg == "--port":
				if len(rest) == 0 {
					return errors.New("--port requires a port number between 1 and 65535")
				}
				p, err := overlay.ParseOverlayPort(rest[0])
				if err != nil {
					return err
				}
				portPtr = &p
				rest = rest[1:]
			case strings.HasPrefix(arg, "--port="):
				p, err := overlay.ParseOverlayPort(strings.TrimPrefix(arg, "--port="))
				if err != nil {
					return err
				}
				portPtr = &p
			default:
				return fmt.Errorf("unknown option %q for `mxtp herdr-overlay enable`\n%s", arg, usage)
			}
		}
		res, err := overlay.EnableHerdrWith(ovPaths, env, portPtr, func(home string, restartIfActive bool) error {
			return overlay.EnsureSharedServiceRunning(ctx, home, restartIfActive)
		})
		if err != nil {
			return err
		}
		writeFmt(stdout, "Enabled Herdr overlay on %s.\n", overlay.LoopbackURL(res.Port))
		return nil
	case "disable":
		if len(rest) > 0 {
			return errors.New("usage: mxtp herdr-overlay disable")
		}
		if _, err := overlay.DisableHerdrWith(ovPaths, env, func(home string) error {
			return overlay.StopAndRemoveService(ctx, home)
		}); err != nil {
			return err
		}
		writeLine(stdout, "Disabled Herdr overlay.")
		return nil
	default:
		return errors.New(usage)
	}
}

func runThemesCLI(ctx context.Context, paths Paths, args []string, stdout io.Writer) error {
	env := overlay.ThemeEnvFromPaths(paths.OverlayPaths())
	sub := "status"
	var rest []string
	if len(args) > 0 {
		sub = args[0]
		rest = args[1:]
	}
	switch sub {
	case "status":
		st := overlay.CollectThemeStatus(env)
		if slices.Contains(rest, "--json") {
			return writePrettyJSON(stdout, st)
		}
		writeFmt(stdout, "Herdr Desktop: detected=%v installed=%v active=%v\n", st.HerdrDesktop.Detected, st.HerdrDesktop.Installed, st.HerdrDesktop.Active)
		writeFmt(stdout, "T3 Code: detected=%v installed=%v active=%v\n", st.T3.Detected, st.T3.Installed, st.T3.Active)
		return nil
	case "apply":
		if len(args) < 2 {
			return errors.New("usage: mxtp themes apply <herdr-desktop|t3> [--mode auto|light|dark] [--install-only]")
		}
		app, err := overlay.ParseThemeApp(args[1])
		if err != nil {
			return err
		}
		opts := overlay.ApplyOptions{Mode: overlay.ThemeModeAuto}
		for i := 2; i < len(args); i++ {
			switch args[i] {
			case "--install-only":
				opts.InstallOnly = true
			case "--mode":
				if i+1 >= len(args) {
					return errors.New("--mode requires auto|light|dark")
				}
				m, mErr := overlay.ParseThemeMode(args[i+1])
				if mErr != nil {
					return mErr
				}
				opts.Mode = m
				i++
			}
		}
		if _, err := overlay.ApplyApp(ctx, env, app, opts); err != nil {
			return err
		}
		writeFmt(stdout, "Applied Mixtape theme to %s.\n", app)
		return nil
	case "remove":
		if len(args) < 2 {
			return errors.New("usage: mxtp themes remove <herdr-desktop|t3>")
		}
		app, err := overlay.ParseThemeApp(args[1])
		if err != nil {
			return err
		}
		if _, err := overlay.RemoveApp(ctx, env, app); err != nil {
			return err
		}
		writeFmt(stdout, "Removed Mixtape theme from %s.\n", app)
		return nil
	default:
		return errors.New("usage: mxtp themes [status [--json] | apply <herdr-desktop|t3> | remove <herdr-desktop|t3>]")
	}
}

// RunRelayCLI runs the self-hostable `mxtp relay` server wired to internal/relay.
func RunRelayCLI(ctx context.Context, args []string, stdout io.Writer) error {
	domain := ""
	tokensPath := ""
	bindAddr := relay.DefaultRelayBind
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-h", "--help", "help":
			writeLine(stdout, "usage: mxtp relay --domain <domain> --tokens <tokens.toml> [--bind 127.0.0.1:8443]")
			return nil
		case "--domain":
			if i+1 >= len(args) {
				return errors.New("--domain requires a hostname")
			}
			domain = args[i+1]
			i++
		case "--tokens":
			if i+1 >= len(args) {
				return errors.New("--tokens requires a path")
			}
			tokensPath = args[i+1]
			i++
		case "--bind":
			if i+1 >= len(args) {
				return errors.New("--bind requires host:port")
			}
			bindAddr = args[i+1]
			i++
		default:
			return fmt.Errorf("unknown relay flag %q", args[i])
		}
	}
	if domain == "" || tokensPath == "" {
		return errors.New("usage: mxtp relay --domain <domain> --tokens <tokens.toml> [--bind 127.0.0.1:8443]")
	}
	tokStore, err := relay.LoadTokenStore(tokensPath)
	if err != nil {
		return err
	}
	cfg, err := relay.NewConfig(domain, tokStore)
	if err != nil {
		return err
	}
	srv := relay.NewServer(cfg)
	lc := net.ListenConfig{}
	ln, err := lc.Listen(ctx, "tcp", bindAddr)
	if err != nil {
		return err
	}
	writeFmt(stdout, "Listening Mixtape relay for *.%s on %s\n", domain, bindAddr)
	return srv.Serve(ctx, ln)
}

func runGatewayCLI(paths Paths, stdout io.Writer) error {
	present := GatewayPresent(paths.Home)
	cfg, err := LoadConfig(paths.Config)
	if err != nil {
		return err
	}
	writeFmt(stdout, "Gateway base: %s\nToken present: %v\n", GatewayBase(cfg.Hub), present)
	return nil
}
