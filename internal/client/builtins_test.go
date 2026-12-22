package client

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuiltinMixtapeSkillConcise(t *testing.T) {
	trimmed := strings.TrimSpace(BuiltinMixtapeSkillMD)
	if trimmed == "" {
		t.Fatal("BuiltinMixtapeSkillMD must not be empty")
	}
	lines := strings.Split(strings.TrimSuffix(BuiltinMixtapeSkillMD, "\n"), "\n")
	if len(lines) > 90 {
		t.Fatalf("BuiltinMixtapeSkillMD has %d lines, must be <= 90", len(lines))
	}
}

func TestRunArtifactsNudgeClaudeCode(t *testing.T) {
	// HTML file in /tmp emits Claude Code hookSpecificOutput JSON.
	var out bytes.Buffer
	RunArtifactsNudge(strings.NewReader(`{"hook_event_name":"PostToolUse","tool_name":"Write","tool_input":{"file_path":"/tmp/report.html"}}`), &out)
	var resp map[string]any
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatalf("expected valid JSON, got %q: %v", out.String(), err)
	}
	hso, ok := resp["hookSpecificOutput"].(map[string]any)
	if !ok {
		t.Fatalf("expected hookSpecificOutput object, got %#v", resp)
	}
	if hso["hookEventName"] != "PostToolUse" {
		t.Fatalf("expected hookEventName=PostToolUse, got %#v", hso["hookEventName"])
	}
	if hso["additionalContext"] != BuiltinArtifactsNudge {
		t.Fatalf("expected BuiltinArtifactsNudge, got %#v", hso["additionalContext"])
	}

	// Non-HTML file stays silent (empty stdout) for Claude Code.
	out.Reset()
	RunArtifactsNudge(strings.NewReader(`{"hook_event_name":"PostToolUse","tool_name":"Write","tool_input":{"file_path":"/tmp/notes.md"}}`), &out)
	if out.Len() != 0 {
		t.Fatalf("expected empty output for non-HTML Claude payload, got %q", out.String())
	}

	// HTML file inside a git work tree stays silent (unless under temp dir).
	// Create a non-temp repo path? Since t.TempDir() is under /tmp (which isTempPath treats as temp),
	// verify isInsideGitWorkTree directly as well as non-HTML silence.
	gitDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(gitDir, ".git"), 0o750); err != nil {
		t.Fatal(err)
	}
	if !isInsideGitWorkTree(filepath.Join(gitDir, "sub", "page.html")) {
		t.Fatalf("expected %s/sub/page.html to be inside git work tree", gitDir)
	}
}

func TestRunArtifactsNudgeAntigravity(t *testing.T) {
	// Antigravity PostToolUse HTML write via toolCall.args.Path emits strict protojson overwriteResult.
	var out bytes.Buffer
	in := `{"hookEventName":"PostToolUse","conversationId":"conv-1","stepIdx":4,"cwd":"/workspace","toolCall":{"id":"toolu_01","name":"write_file","args":{"Path":"/tmp/report.html","Content":"<h1>hi</h1>"}}}`
	RunArtifactsNudge(strings.NewReader(in), &out)

	var resp map[string]any
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatalf("expected valid JSON for Antigravity HTML write, got %q: %v", out.String(), err)
	}
	if len(resp) != 1 {
		t.Fatalf("Antigravity PostToolUse must emit only overwriteResult (strict protojson), got %#v", resp)
	}
	ovr, ok := resp["overwriteResult"].(string)
	if !ok || !strings.Contains(ovr, BuiltinArtifactsNudge) || !strings.Contains(ovr, "/tmp/report.html") {
		t.Fatalf("unexpected overwriteResult: %#v", resp["overwriteResult"])
	}
	if _, hasClaude := resp["hookSpecificOutput"]; hasClaude {
		t.Fatalf("Antigravity output must never include hookSpecificOutput: %#v", resp)
	}

	// Antigravity with hookEventName + tool_input also emits Antigravity protojson.
	out.Reset()
	inToolInput := `{"hookEventName":"PostToolUse","tool_input":{"TargetFile":"/tmp/diagram.svg"}}`
	RunArtifactsNudge(strings.NewReader(inToolInput), &out)
	resp = nil
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatalf("expected valid JSON, got %q: %v", out.String(), err)
	}
	if _, okOvr := resp["overwriteResult"].(string); !okOvr || len(resp) != 1 {
		t.Fatalf("expected strict overwriteResult for hookEventName+tool_input, got %#v", resp)
	}

	// Antigravity non-HTML write emits strict protojson empty object `{}`.
	out.Reset()
	inNonHTML := `{"hookEventName":"PostToolUse","conversationId":"conv-1","toolCall":{"id":"toolu_02","name":"write_file","args":{"Path":"/tmp/notes.md"}}}`
	RunArtifactsNudge(strings.NewReader(inNonHTML), &out)
	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("expected `{}` for Antigravity non-HTML write, got %q", out.String())
	}

	// Antigravity failed tool call (`error` set) emits `{}`.
	out.Reset()
	inErr := `{"hookEventName":"PostToolUse","error":"permission denied","toolCall":{"id":"toolu_03","name":"write_file","args":{"Path":"/tmp/report.html"}}}`
	RunArtifactsNudge(strings.NewReader(inErr), &out)
	if strings.TrimSpace(out.String()) != "{}" {
		t.Fatalf("expected `{}` for Antigravity failed tool call, got %q", out.String())
	}

	// Antigravity relative Path resolved against cwd in /tmp nudges cleanly.
	out.Reset()
	inRel := `{"hookEventName":"PostToolUse","cwd":"/tmp","toolCall":{"name":"edit_file","args":{"Path":"preview.htm"}}}`
	RunArtifactsNudge(strings.NewReader(inRel), &out)
	resp = nil
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		t.Fatalf("expected valid JSON for relative path, got %q: %v", out.String(), err)
	}
	if ovrRel, okRel := resp["overwriteResult"].(string); !okRel || !strings.Contains(ovrRel, "/tmp/preview.htm") {
		t.Fatalf("expected resolved /tmp/preview.htm in overwriteResult, got %#v", resp)
	}
}

func TestArtifactsNudgeHookMatchersPerHarness(t *testing.T) {
	home := t.TempDir()
	// Mark both Claude Code and Antigravity as present.
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".gemini", "config"), 0o750); err != nil {
		t.Fatal(err)
	}

	scriptPath := filepath.Join(home, ".local", "share", "mixtape", "builtin-hooks", "artifacts", "run.sh")
	desired := Desired{
		Hooks: []HookSpec{ArtifactsNudgeHook(scriptPath)},
	}
	plan := PlanMachine(home, desired, nil, nil, filepath.Join(home, ".local", "state", "mixtape-client"))

	claudeSettingsPath := filepath.Join(home, ".claude", "settings.json")
	agHooksPath := filepath.Join(home, ".gemini", "config", "hooks.json")

	var claudeBytes, agBytes []byte
	for _, op := range plan.Actions {
		if op.Kind != ActionWriteFile {
			continue
		}
		switch op.Path {
		case claudeSettingsPath:
			claudeBytes = op.Bytes
		case agHooksPath:
			agBytes = op.Bytes
		}
	}
	if len(claudeBytes) == 0 {
		t.Fatalf("expected planned write for %s", claudeSettingsPath)
	}
	if len(agBytes) == 0 {
		t.Fatalf("expected planned write for %s", agHooksPath)
	}

	var claudeDoc struct {
		Hooks struct {
			PostToolUse []struct {
				Matcher string `json:"matcher"`
			} `json:"PostToolUse"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(claudeBytes, &claudeDoc); err != nil {
		t.Fatalf("unmarshal claude settings: %v", err)
	}
	if len(claudeDoc.Hooks.PostToolUse) != 1 || claudeDoc.Hooks.PostToolUse[0].Matcher != BuiltinArtifactsMatcher {
		t.Fatalf("expected Claude matcher %q, got %+v", BuiltinArtifactsMatcher, claudeDoc.Hooks.PostToolUse)
	}

	var agDoc map[string]struct {
		PostToolUse []struct {
			Matcher string `json:"matcher"`
		} `json:"PostToolUse"`
	}
	if err := json.Unmarshal(agBytes, &agDoc); err != nil {
		t.Fatalf("unmarshal antigravity hooks: %v", err)
	}
	entry, ok := agDoc["mixtape:"+BuiltinArtifactsName]
	if !ok || len(entry.PostToolUse) != 1 {
		t.Fatalf("expected mixtape:%s PostToolUse entry, got %+v", BuiltinArtifactsName, agDoc)
	}
	if entry.PostToolUse[0].Matcher != BuiltinArtifactsAntigravityMatcher {
		t.Fatalf("expected Antigravity matcher %q, got %q", BuiltinArtifactsAntigravityMatcher, entry.PostToolUse[0].Matcher)
	}
}
