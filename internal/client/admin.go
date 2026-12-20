package client

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/n0mahd/mixtape/internal/board"
	"github.com/n0mahd/mixtape/internal/cookies"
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
  mxtp sync status|pause
  mxtp cookies enable|disable|status|doctor|sync|discover|launch|list|revoke|off|revoke-all
  mxtp board status|reply|remote-actions|sync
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
	"--off", "--on", "--auto",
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
	if httpClient == nil {
		httpClient = defaultHubHTTP
	}
	a, err := parseAdminArgs(raw)
	if err != nil {
		return err
	}
	r := &adminRunner{
		http:   httpClient,
		hub:    hub,
		token:  token,
		stdin:  stdin,
		stdout: stdout,
		stderr: stderr,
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
	case "board":
		return r.runBoard(ctx, a, verb)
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
			writeFmt(r.stdout, "%v  (%v)  %v\n", m["name"], m["scope"], m["description"])
		}
		return nil
	case "show":
		name, err := safeSeg(a.word(1), "skill")
		if err != nil {
			return err
		}
		home := "private"
		if p := a.values["--project"]; p != "" {
			home, err = safeSeg(p, "project")
			if err != nil {
				return err
			}
		} else if a.flags["--public"] {
			home = "public"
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
		home := defaultOrValue(a.values["--project"], "private")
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
		home := defaultOrValue(a.values["--project"], "private")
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
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", fmt.Sprintf("/api/admin/skills/private/%s/scope", name), body)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Updated skill scope.")
	case "outside":
		path := "/api/admin/skills/outside"
		if m := a.values["--machine"]; m != "" {
			path += "?machine=" + m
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
		if a.word(1) == "apply" {
			v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/skills/updates/apply", map[string]any{
				"name": a.word(2), "all": a.flags["--all"], "overwrite_conflicts": a.flags["--overwrite-conflicts"],
			})
			if err != nil {
				return err
			}
			return r.printResp(a, v, "Applied skill updates.")
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", "/api/admin/skills/updates", nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "")
	case "remove":
		name, err := safeSeg(a.word(1), "skill")
		if err != nil {
			return err
		}
		home := defaultOrValue(a.values["--project"], "private")
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "DELETE", fmt.Sprintf("/api/admin/skills/%s/%s", home, name), nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Removed skill "+name+".")
	default:
		return fmt.Errorf("unknown command: mxtp skills %s", verb)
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
	skillFile := src
	if info, stErr := os.Stat(src); stErr == nil && info.IsDir() {
		skillFile = filepath.Join(src, "SKILL.md")
	}
	content, err := r.readTextSource(skillFile)
	if err != nil {
		return err
	}
	name := defaultOrValue(a.values["--name"], filepath.Base(filepath.Dir(skillFile)))
	name, err = safeSeg(name, "skill")
	if err != nil {
		return err
	}
	home, err := safeSeg(defaultOrValue(a.values["--project"], "private"), "project")
	if err != nil {
		return err
	}
	v, err := r.http.AdminCall(ctx, r.hub, r.token, "PUT", fmt.Sprintf("/api/admin/skills/%s/%s", home, name), map[string]any{"content": content})
	if err != nil {
		return err
	}
	return r.printResp(a, v, "Added skill "+name+".")
}

func (r *adminRunner) runSkillsMachines(ctx context.Context, a parsedAdminArgs) error {
	name, err := safeSeg(a.word(1), "skill")
	if err != nil {
		return err
	}
	home := defaultOrValue(a.values["--project"], "private")
	body := map[string]any{}
	switch {
	case a.values["--off"] != "":
		body["machine"] = a.values["--off"]
		body["mode"] = "off"
	case a.values["--on"] != "":
		body["machine"] = a.values["--on"]
		body["mode"] = "on"
	case a.values["--auto"] != "":
		body["machine"] = a.values["--auto"]
		body["mode"] = "auto"
	case a.flags["--reset"]:
		body["reset"] = true
	default:
		v, getErr := r.http.AdminCall(ctx, r.hub, r.token, "GET", fmt.Sprintf("/api/admin/skills/%s/%s", home, name), nil)
		if getErr != nil {
			return getErr
		}
		return r.printResp(a, v, "")
	}
	v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", fmt.Sprintf("/api/admin/skills/%s/%s/machines", home, name), body)
	if err != nil {
		return err
	}
	return r.printResp(a, v, "Updated per-machine placement.")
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
		path := "/api/admin/instructions/" + target
		if a.flags["--claude"] {
			path += "?claude=1"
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
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "PUT", "/api/admin/instructions/"+target, map[string]any{"content": content, "claude": a.flags["--claude"]})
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
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", "/api/admin/instructions/outside", nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "")
	case "import":
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/instructions/import", map[string]any{
			"target": a.word(1), "all": a.flags["--all"], "machine": a.values["--machine"], "dry_run": a.flags["--dry-run"],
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
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", "/api/admin/memory/outside", nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "")
	case "import":
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/memory/import", map[string]any{
			"target": a.word(1), "all": a.flags["--all"], "machine": a.values["--machine"], "dry_run": a.flags["--dry-run"],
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
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", "/api/admin/mcp/activity", nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "")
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
		return r.printResp(a, v, "")
	case "set":
		name, err := safeSeg(a.word(2), "secret")
		if err != nil {
			return err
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
		return r.printResp(a, v, "Removed MCP secret "+name+".")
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
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", "/api/admin/subagents/outside", nil)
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

func (r *adminRunner) runSettings(ctx context.Context, a parsedAdminArgs, verb string) error {
	switch verb {
	case "", "show":
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", "/api/admin/settings", nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "")
	case "set":
		body := map[string]any{}
		if val := a.values["--push-after-save"]; val != "" {
			body["push_after_save"] = val == "true" || val == "on" || val == "1"
		}
		if val := a.values["--auto-update"]; val != "" {
			body["auto_update"] = val == "true" || val == "on" || val == "1"
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/settings", body)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Updated settings.")
	case "artifacts":
		choice := a.word(1)
		if choice != "on" && choice != "off" {
			return errors.New("usage: mxtp settings artifacts on|off")
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/artifacts/settings", map[string]any{"enabled": choice == "on"})
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Updated Artifacts setting.")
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
		return r.printResp(a, v, "")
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
		return r.printResp(a, v, "")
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
	case "", "list":
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", "/api/admin/artifacts", nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "")
	case "show":
		slug, err := safeSeg(a.word(1), "artifact")
		if err != nil {
			return err
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", "/api/admin/artifacts/"+slug, nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "")
	case "versions":
		slug, err := safeSeg(a.word(1), "artifact")
		if err != nil {
			return err
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", "/api/admin/artifacts/"+slug+"/versions", nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "")
	case "promote":
		slug, err := safeSeg(a.word(1), "artifact")
		if err != nil {
			return err
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/artifacts/"+slug+"/promote", map[string]any{"version": a.word(2)})
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Promoted "+slug+".")
	case "rollback":
		slug, err := safeSeg(a.word(1), "artifact")
		if err != nil {
			return err
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/artifacts/"+slug+"/rollback", map[string]any{"version": a.word(2)})
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Rolled back "+slug+".")
	case "delete":
		slug, err := safeSeg(a.word(1), "artifact")
		if err != nil {
			return err
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "DELETE", "/api/admin/artifacts/"+slug, nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Deleted "+slug+".")
	case "restore":
		slug, err := safeSeg(a.word(1), "artifact")
		if err != nil {
			return err
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/artifacts/"+slug+"/restore", nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Restored "+slug+".")
	case "visibility":
		slug, err := safeSeg(a.word(1), "artifact")
		if err != nil {
			return err
		}
		vis := a.word(2)
		if vis != "private" && vis != "public" {
			return errors.New("visibility must be private or public")
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/artifacts/"+slug+"/visibility", map[string]any{"visibility": vis})
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Updated visibility of "+slug+".")
	case "domains":
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", "/api/admin/artifacts/domains", nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "")
	default:
		return fmt.Errorf("unknown command: mxtp artifacts %s", verb)
	}
}

func (r *adminRunner) runBoard(ctx context.Context, a parsedAdminArgs, verb string) error {
	switch verb {
	case "", "status":
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "GET", "/api/admin/board", nil)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "")
	case "reply":
		threadID := a.word(1)
		msg := a.word(2)
		if threadID == "" || msg == "" {
			return errors.New("usage: mxtp board reply <thread_id> <message> [--machine M] [--json]")
		}
		body := map[string]any{"thread_id": threadID, "message": msg}
		if m := a.values["--machine"]; m != "" {
			body["machine"] = m
		}
		v, err := r.http.AdminCall(ctx, r.hub, r.token, "POST", "/api/admin/board/reply", body)
		if err != nil {
			return err
		}
		return r.printResp(a, v, "Queued remote reply.")
	default:
		return fmt.Errorf("unknown command: mxtp board %s", verb)
	}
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

func isLocalCookieSubcmd(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "enable", "disable", "status", "doctor", "sync", "discover", "launch":
		return true
	default:
		return false
	}
}

func runLocalCookiesCLI(ctx context.Context, paths Paths, args []string, stdout io.Writer) error {
	switch args[0] {
	case "status":
		cfg, err := LoadConfig(paths.Config)
		if err != nil {
			return err
		}
		if slices.Contains(args[1:], "--json") {
			return writePrettyJSON(stdout, cfg.Cookies)
		}
		writeFmt(stdout, "Cookie sync local consent: source=%v, sink=%v, cdp-port=%d\n",
			cfg.Cookies.Source, cfg.Cookies.Sink, cfg.Cookies.EffectiveCDPPort())
		return nil
	case "discover":
		var blocked []string
		if cfg, err := LoadConfig(paths.Config); err == nil {
			if host, ok := cookies.HubHost(cfg.Hub); ok {
				blocked = append(blocked, host)
			}
		}
		osKind := cookies.OSLinux
		if runtime.GOOS == "darwin" {
			osKind = cookies.OSMacOS
		}
		found := cookies.DiscoverDomains(paths.Home, osKind, blocked)
		if slices.Contains(args[1:], "--json") {
			return writePrettyJSON(stdout, found)
		}
		if len(found) == 0 {
			writeLine(stdout, "No browser cookie domains discovered.")
			return nil
		}
		for _, d := range found {
			writeFmt(stdout, "%s  (%v)\n", d.Domain, d.Browsers)
		}
		return nil
	case "enable":
		cfg, err := LoadConfig(paths.Config)
		if err != nil {
			return err
		}
		for i := 1; i < len(args); i++ {
			switch args[i] {
			case "--source":
				cfg.Cookies.Source = true
			case "--sink":
				cfg.Cookies.Sink = true
			case "--cdp-port":
				if i+1 >= len(args) {
					return errors.New("--cdp-port requires a port")
				}
				p, pErr := strconv.ParseUint(args[i+1], 10, 16)
				if pErr != nil || p == 0 {
					return errors.New("invalid --cdp-port")
				}
				cfg.Cookies.CDPPort = uint16(p)
				i++
			case "--browser":
				if i+1 >= len(args) {
					return errors.New("--browser requires a browser spec")
				}
				cfg.Cookies.Browsers = append(cfg.Cookies.Browsers, args[i+1])
				i++
			}
		}
		if err := cfg.Save(paths.Config); err != nil {
			return err
		}
		writeLine(stdout, "Updated local cookie sync consent in client.toml.")
		return nil
	case "disable":
		cfg, err := LoadConfig(paths.Config)
		if err != nil {
			return err
		}
		if slices.Contains(args[1:], "--source") {
			cfg.Cookies.Source = false
		} else if slices.Contains(args[1:], "--sink") {
			cfg.Cookies.Sink = false
		} else {
			cfg.Cookies.Source = false
			cfg.Cookies.Sink = false
		}
		if err := cfg.Save(paths.Config); err != nil {
			return err
		}
		writeLine(stdout, "Withdrew local cookie sync consent.")
		return nil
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
		if err := runCookieSyncOnce(ctx, paths, cfg, localCfg, NewCookieTransport(), nil); err != nil {
			return err
		}
		writeLine(stdout, "Cookie sync pass completed.")
		return nil
	case "doctor":
		osKind := cookies.OSLinux
		if runtime.GOOS == "darwin" {
			osKind = cookies.OSMacOS
		}
		browsers := cookies.InstalledBrowsers(paths.Home, osKind)
		writeFmt(stdout, "Installed browsers detected: %d\n", len(browsers))
		return nil
	case "launch":
		writeLine(stdout, "Use your Chromium browser started with --remote-debugging-port on 127.0.0.1 for cookie sink injection.")
		return nil
	default:
		return fmt.Errorf("unknown cookies subcommand %q", args[0])
	}
}

func runLocalBoardCLI(ctx context.Context, paths Paths, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		args = []string{"status"}
	}
	switch args[0] {
	case "remote-actions":
		sub := "status"
		if len(args) > 1 {
			sub = args[1]
		}
		switch sub {
		case "enable", "disable":
			enabled := sub == "enable"
			if _, err := board.UpdateBoardRemoteActions(paths.Config, enabled); err != nil {
				return err
			}
			state := "disabled"
			if enabled {
				state = "enabled"
			}
			writeFmt(stdout, "Work Board remote actions %s on this machine.\n", state)
			return nil
		case "status":
			s, err := board.ReadClientSettings(paths.Config)
			if err != nil {
				return err
			}
			state := "disabled"
			if s.BoardRemoteActions {
				state = "enabled"
			}
			writeFmt(stdout, "Work Board remote actions: %s\n", state)
			return nil
		default:
			return errors.New("usage: mxtp board remote-actions enable|disable|status")
		}
	case "sync":
		cfg, err := LoadConfig(paths.Config)
		if err != nil {
			return err
		}
		hubClient := NewBoardHubClient(cfg.Hub, cfg.Token)
		st := &board.SyncState{}
		_, sErr := board.SyncOnce(ctx, board.SyncConfig{RemoteActionsEnabled: cfg.BoardRemoteActions}, hubClient, st, board.DefaultCollectorConfig(paths.Home, cfg.Machine), board.DefaultActionRunnerConfig(paths.Home), true)
		if sErr != nil {
			return sErr
		}
		writeLine(stdout, "Synced Work Board snapshot to hub.")
		return nil
	case "status":
		if slices.Contains(args[1:], "--local") {
			name := defaultMachineName()
			if cfg, err := LoadConfig(paths.Config); err == nil && cfg.Machine != "" {
				name = cfg.Machine
			}
			rep, err := board.CollectMachineBoard(ctx, board.DefaultCollectorConfig(paths.Home, name))
			if err != nil {
				return err
			}
			return writePrettyJSON(stdout, rep)
		}
		cli, err := LoadCLIConfig(paths.CLI)
		if err != nil {
			return err
		}
		return RunAdminNoun(ctx, defaultHubHTTP, cli.Hub, cli.Token, "board", args, strings.NewReader(""), stdout, stderr)
	default:
		cli, err := LoadCLIConfig(paths.CLI)
		if err != nil {
			return err
		}
		return RunAdminNoun(ctx, defaultHubHTTP, cli.Hub, cli.Token, "board", args, strings.NewReader(""), stdout, stderr)
	}
}

func runT3OverlayCLI(ctx context.Context, paths Paths, args []string, stdout io.Writer) error {
	ovPaths := paths.OverlayPaths()
	sub := "status"
	if len(args) > 0 {
		sub = args[0]
	}
	switch sub {
	case "status":
		st := overlay.CollectT3Status(ctx, ovPaths)
		if slices.Contains(args[1:], "--json") {
			return writePrettyJSON(stdout, st)
		}
		writeFmt(stdout, "T3 overlay: enabled=%v service=%s listening=%v url=%s\n", st.Enabled, st.Service, st.Listening, st.URL)
		return nil
	case "enable":
		port := DefaultT3OverlayPort
		for i := 1; i < len(args); i++ {
			if args[i] == "--port" && i+1 < len(args) {
				p, err := overlay.ParseOverlayPort(args[i+1])
				if err != nil {
					return err
				}
				port = p
				i++
			}
		}
		if _, err := UpdateT3Config(paths.Config, func(c *T3Config) {
			c.Overlay = true
			c.OverlayPort = port
		}); err != nil {
			return err
		}
		id, err := overlay.LoadOrCreateIdentity(paths.T3OverlayKey)
		if err != nil {
			return err
		}
		if slices.Contains(args[1:], "--configure-t3-desktop") {
			if _, cfgErr := overlay.ConfigureT3Desktop(paths.Home, port, id.PublicKeyB64URL()); cfgErr != nil {
				return cfgErr
			}
		}
		writeFmt(stdout, "Enabled T3 overlay on %s.\n", overlay.LoopbackURL(port))
		return nil
	case "disable":
		if _, err := overlay.DisableT3OverlayWith(ovPaths, nil); err != nil {
			return err
		}
		writeLine(stdout, "Disabled T3 overlay.")
		return nil
	case "serve":
		port := DefaultT3OverlayPort
		if t3, err := LoadT3Config(paths.Config); err == nil && t3.OverlayPort > 0 {
			port = t3.OverlayPort
		}
		for i := 1; i < len(args); i++ {
			if args[i] == "--port" && i+1 < len(args) {
				p, err := overlay.ParseOverlayPort(args[i+1])
				if err != nil {
					return err
				}
				port = p
				i++
			}
		}
		ovState, err := overlay.NewState(ovPaths, port)
		if err != nil {
			return err
		}
		lc := net.ListenConfig{}
		ln, err := lc.Listen(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", port))
		if err != nil {
			return err
		}
		writeFmt(stdout, "Serving T3 overlay at %s\n", overlay.LoopbackURL(port))
		return ovState.ServeWithSession(ctx, ln)
	default:
		return errors.New("usage: mxtp t3-overlay [enable [--configure-t3-desktop] [--port N] | disable | status [--json] | serve [--port N]]")
	}
}

func runHerdrOverlayCLI(ctx context.Context, paths Paths, args []string, stdout io.Writer) error {
	ovPaths := paths.OverlayPaths()
	env := overlay.ThemeEnvFromPaths(ovPaths)
	sub := "status"
	if len(args) > 0 {
		sub = args[0]
	}
	switch sub {
	case "status":
		st := overlay.CollectHerdrStatus(ctx, ovPaths)
		if slices.Contains(args[1:], "--json") {
			return writePrettyJSON(stdout, st)
		}
		writeFmt(stdout, "Herdr overlay: installed=%v listening=%v url=%s\n", st.ModInstalled, st.Listening, st.URL)
		return nil
	case "enable":
		var portPtr *uint16
		for i := 1; i < len(args); i++ {
			if args[i] == "--port" && i+1 < len(args) {
				p, err := overlay.ParseOverlayPort(args[i+1])
				if err != nil {
					return err
				}
				portPtr = &p
				i++
			}
		}
		res, err := overlay.EnableHerdrWith(ovPaths, env, portPtr, nil)
		if err != nil {
			return err
		}
		writeFmt(stdout, "Enabled Herdr overlay on %s.\n", overlay.LoopbackURL(res.Port))
		return nil
	case "disable":
		if _, err := overlay.DisableHerdrWith(ovPaths, env, nil); err != nil {
			return err
		}
		writeLine(stdout, "Disabled Herdr overlay.")
		return nil
	default:
		return errors.New("usage: mxtp herdr-overlay [enable [--port N] | disable | status [--json]]")
	}
}

func runThemesCLI(ctx context.Context, paths Paths, args []string, stdout io.Writer) error {
	env := overlay.ThemeEnvFromPaths(paths.OverlayPaths())
	sub := "status"
	if len(args) > 0 {
		sub = args[0]
	}
	switch sub {
	case "status":
		st := overlay.CollectThemeStatus(env)
		if slices.Contains(args[1:], "--json") {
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
