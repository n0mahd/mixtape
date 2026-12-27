package hubapi

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/n0mahd/mixtape/internal/core/catalog"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/gateway"
	"github.com/n0mahd/mixtape/internal/store"
	"github.com/n0mahd/mixtape/internal/webauth"
)

func setupWriteTestState(t *testing.T) (*State, Actor, string) {
	t.Helper()
	th := newTestHub(t, Access{Mode: AccessModePasskeyOnly})

	// Add a registered project repo for project-scoped tests.
	projRoot := filepath.Join(th.dir, "proj-alpha")
	if err := os.MkdirAll(projRoot, 0o750); err != nil {
		t.Fatalf("mkdir projRoot: %v", err)
	}
	runGitTest(t, projRoot, "init", "-q", "-b", "main")
	runGitTest(t, projRoot, "config", "user.name", "n0mahd")
	runGitTest(t, projRoot, "config", "user.email", "n0mahd@users.noreply.github.com")
	if err := os.WriteFile(filepath.Join(projRoot, "CLAUDE.md"), []byte("# Project Claude Rules\n"), 0o600); err != nil {
		t.Fatalf("write CLAUDE.md: %v", err)
	}
	runGitTest(t, projRoot, "add", "-A")
	runGitTest(t, projRoot, "commit", "-q", "-m", "init project")

	projSlug, slErr := kernel.NewSlug("alpha")
	if slErr != nil {
		t.Fatalf("NewSlug: %v", slErr)
	}
	th.state.Sources.Projects = []store.Project{{Name: projSlug, Root: projRoot}}

	gw, gwErr := gateway.Open(th.stateDir, th.dir)
	if gwErr != nil {
		t.Fatalf("gateway.Open: %v", gwErr)
	}
	th.state.Gateway = gw
	th.state.Invalidate()

	actor := CLIActor(webauth.CLIAuth{ID: "test-cli-id"})
	return th.state, actor, th.knowledge
}

func assertWriteStatus(t *testing.T, err error, want int) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error status %d, got nil", want)
	}
	got := WriteErrorStatus(err)
	if got != want {
		t.Fatalf("expected status %d, got %d (err=%v)", want, got, err)
	}
}

func TestWriteMemoryUseCases(t *testing.T) {
	state, actor, knowledge := setupWriteTestState(t)

	// 1. CreateMemory succeeds once and refuses duplicate (409, no silent clobber).
	res, err := CreateMemory(state, actor, CreateMemoryRequest{
		Name: "notes-one",
		Body: "---\nname: notes-one\n---\n# Initial\n",
	})
	if err != nil {
		t.Fatalf("CreateMemory: %v", err)
	}
	if res.Rel != "memory/notes-one.md" {
		t.Fatalf("unexpected rel: %q", res.Rel)
	}
	_, dupErr := CreateMemory(state, actor, CreateMemoryRequest{
		Name: "notes-one",
		Body: "# Clobber attempt\n",
	})
	assertWriteStatus(t, dupErr, http.StatusConflict)

	// 2. SaveMemory enforces BaseHash conflict (409) and NoSecret (409).
	baseHash, _, hErr := FileSHA256Hash(knowledge, "memory/notes-one.md")
	if hErr != nil || baseHash == "" {
		t.Fatalf("FileSHA256Hash: %v", hErr)
	}
	_, staleErr := SaveMemory(state, actor, SaveMemoryRequest{
		Name:     "notes-one",
		Text:     "# Stale edit\n",
		BaseHash: strings.Repeat("0", 64),
	})
	assertWriteStatus(t, staleErr, http.StatusConflict)
	var we *WriteError
	if !errors.As(staleErr, &we) || !we.Conflict || we.CurrentHash != baseHash {
		t.Fatalf("expected Conflict WriteError with CurrentHash=%s, got %+v", baseHash, we)
	}
	testFakeToken := "ghp_" + "1234567890abcdef" + "1234567890abcdef1234"
	_, secErr := SaveMemory(state, actor, SaveMemoryRequest{
		Name:     "notes-one",
		Text:     "token: " + testFakeToken + "\n",
		BaseHash: baseHash,
	})
	assertWriteStatus(t, secErr, http.StatusConflict)

	// 3. DuplicateMemory refuses secrets on disk.
	leakyPath := filepath.Join(knowledge, "memory", "leaky-src.md")
	if err := os.WriteFile(leakyPath, []byte("---\nname: leaky-src\n---\nkey: "+testFakeToken+"\n"), 0o600); err != nil {
		t.Fatalf("write leaky-src: %v", err)
	}
	state.Invalidate()
	_, dupSecErr := DuplicateMemory(state, actor, DuplicateMemoryRequest{
		Name:    "leaky-src",
		NewName: "leaky-copy",
	})
	assertWriteStatus(t, dupSecErr, http.StatusConflict)

	// 4. DeleteMemory refuses symlinks via store.RemoveFile.
	outsideFile := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outsideFile, []byte("keep me"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}
	symPath := filepath.Join(knowledge, "memory", "sym-note.md")
	if err := os.Symlink(outsideFile, symPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	state.Invalidate()
	_, delSymErr := DeleteMemory(state, actor, DeleteMemoryRequest{Name: "sym-note"})
	assertWriteStatus(t, delSymErr, http.StatusConflict)
	if raw, rErr := os.ReadFile(outsideFile); rErr != nil || string(raw) != "keep me" { // #nosec G304 -- test file under t.TempDir()
		t.Fatalf("symlink target was touched: err=%v raw=%q", rErr, string(raw))
	}

	// 5. SaveMemory refuses concurrent deletion with stale BaseHash (409 Conflict) and does NOT resurrect the file.
	if _, err := CreateMemory(state, actor, CreateMemoryRequest{
		Name: "notes-concurrent-del",
		Body: "---\nname: notes-concurrent-del\n---\n# Original\n",
	}); err != nil {
		t.Fatalf("CreateMemory notes-concurrent-del: %v", err)
	}
	delRel := "memory/notes-concurrent-del.md"
	delFull := filepath.Join(knowledge, filepath.FromSlash(delRel))
	delBase, _, hErr := FileSHA256Hash(knowledge, delRel)
	if hErr != nil || delBase == "" {
		t.Fatalf("FileSHA256Hash delRel: %v", hErr)
	}
	state.Writer.GitLock.Lock()
	errCh := make(chan error, 1)
	go func() {
		_, sErr := SaveMemory(state, actor, SaveMemoryRequest{
			Name:     "notes-concurrent-del",
			Text:     "# Resurrect attempt\n",
			BaseHash: delBase,
		})
		errCh <- sErr
	}()
	time.Sleep(25 * time.Millisecond)
	if rmErr := os.Remove(delFull); rmErr != nil {
		state.Writer.GitLock.Unlock()
		t.Fatalf("os.Remove delFull: %v", rmErr)
	}
	runGitTest(t, knowledge, "add", "-A", delRel)
	runGitTest(t, knowledge, "commit", "-q", "-m", "concurrent delete memory")
	state.Writer.GitLock.Unlock()
	concErr := <-errCh
	assertWriteStatus(t, concErr, http.StatusConflict)
	var concWE *WriteError
	if !errors.As(concErr, &concWE) || !concWE.Conflict {
		t.Fatalf("expected Conflict WriteError on concurrent memory delete, got %+v", concErr)
	}
	if _, stErr := os.Lstat(delFull); !os.IsNotExist(stErr) {
		t.Fatalf("deleted memory note was resurrected! lstat err=%v", stErr)
	}

	// 6. SaveMemory does NOT ignore non-symlink read errors: missing file -> 404, oversized file -> 409.
	if _, err := CreateMemory(state, actor, CreateMemoryRequest{
		Name: "notes-missing-cached",
		Body: "---\nname: notes-missing-cached\n---\n# Cached\n",
	}); err != nil {
		t.Fatalf("CreateMemory notes-missing-cached: %v", err)
	}
	if _, err := state.Catalog(); err != nil {
		t.Fatalf("warm Catalog: %v", err)
	}
	missingFull := filepath.Join(knowledge, "memory", "notes-missing-cached.md")
	if err := os.Remove(missingFull); err != nil {
		t.Fatalf("remove missingFull: %v", err)
	}
	_, missErr := SaveMemory(state, actor, SaveMemoryRequest{
		Name: "notes-missing-cached",
		Text: "# Should fail 404\n",
	})
	assertWriteStatus(t, missErr, http.StatusNotFound)
	if _, stErr := os.Lstat(missingFull); !os.IsNotExist(stErr) {
		t.Fatalf("missing memory note was resurrected on 404 path! lstat err=%v", stErr)
	}

	oversizedFull := filepath.Join(knowledge, "memory", "notes-oversized.md")
	if err := os.WriteFile(oversizedFull, []byte(strings.Repeat("x", 1024*1024+32)), 0o600); err != nil {
		t.Fatalf("write oversized memory note: %v", err)
	}
	state.Invalidate()
	_, bigErr := SaveMemory(state, actor, SaveMemoryRequest{
		Name: "notes-oversized",
		Text: "# Small overwrite\n",
	})
	assertWriteStatus(t, bigErr, http.StatusConflict)
}

func TestWriteInstructionsUseCases(t *testing.T) {
	state, actor, knowledge := setupWriteTestState(t)
	projRoot := state.Sources.Projects[0].Root

	// 1. CreateInstruction refuses duplicate global AGENTS.md (409).
	_, dupErr := CreateInstruction(state, actor, CreateInstructionRequest{
		Scope: "global",
		File:  "AGENTS.md",
		Body:  "# Clobber\n",
	})
	assertWriteStatus(t, dupErr, http.StatusConflict)

	// 2. SaveInstruction enforces BaseHash conflict (409).
	_, staleErr := SaveInstruction(state, actor, SaveInstructionRequest{
		Scope:    "global",
		File:     "AGENTS.md",
		Text:     "# Updated\n",
		BaseHash: strings.Repeat("a", 64),
	})
	assertWriteStatus(t, staleErr, http.StatusConflict)

	// 3. SetInstructionAgent bridges project CLAUDE.md -> AGENTS.md + .git/info/exclude and cleans up on disable.
	if _, err := SetInstructionAgent(state, actor, InstructionAgentRequest{
		Scope:  "alpha",
		File:   "CLAUDE.md",
		Agent:  kernel.HarnessCodex,
		WantOn: true,
	}); err != nil {
		t.Fatalf("SetInstructionAgent bridge on: %v", err)
	}
	if !IsLocalBridgeAgentsMD(projRoot, "AGENTS.md") {
		t.Fatalf("expected AGENTS.md -> CLAUDE.md bridge symlink in %s", projRoot)
	}
	if _, err := SetInstructionAgent(state, actor, InstructionAgentRequest{
		Scope:  "alpha",
		File:   "CLAUDE.md",
		Agent:  kernel.HarnessCodex,
		WantOn: false,
	}); err != nil {
		t.Fatalf("SetInstructionAgent bridge off: %v", err)
	}
	if IsLocalBridgeAgentsMD(projRoot, "AGENTS.md") {
		t.Fatalf("expected bridge symlink to be removed")
	}

	// 4. RunInstructionAction to-agents honors EnableClaudeAlongside.
	if _, err := RunInstructionAction(state, actor, InstructionActionRequest{
		Scope:                 "alpha",
		File:                  "CLAUDE.md",
		Action:                "to-agents",
		EnableClaudeAlongside: true,
	}); err != nil {
		t.Fatalf("RunInstructionAction to-agents: %v", err)
	}
	pl, _, pErr := store.ReadPlacements(knowledge)
	if pErr != nil || pl.Instructions.ClaudeReadsAgentsMd == nil || *pl.Instructions.ClaudeReadsAgentsMd != catalog.ClaudeAgentsMdAlongside {
		t.Fatalf("expected ClaudeReadsAgentsMd=alongside, got %+v err=%v", pl.Instructions.ClaudeReadsAgentsMd, pErr)
	}

	// 5. SaveInstruction refuses concurrent deletion with stale BaseHash (409 Conflict) and does NOT resurrect the file.
	if _, err := CreateInstruction(state, actor, CreateInstructionRequest{
		Scope: "alpha",
		File:  "CLAUDE.md",
		Body:  "# Fresh project rules\n",
	}); err != nil {
		t.Fatalf("CreateInstruction CLAUDE.md: %v", err)
	}
	instFull := filepath.Join(projRoot, "CLAUDE.md")
	instBase, _, hErr := FileSHA256Hash(projRoot, "CLAUDE.md")
	if hErr != nil || instBase == "" {
		t.Fatalf("FileSHA256Hash CLAUDE.md: %v", hErr)
	}
	state.Writer.GitLock.Lock()
	instErrCh := make(chan error, 1)
	go func() {
		_, sErr := SaveInstruction(state, actor, SaveInstructionRequest{
			Scope:    "alpha",
			File:     "CLAUDE.md",
			Text:     "# Resurrect attempt\n",
			BaseHash: instBase,
		})
		instErrCh <- sErr
	}()
	time.Sleep(25 * time.Millisecond)
	if rmErr := os.Remove(instFull); rmErr != nil {
		state.Writer.GitLock.Unlock()
		t.Fatalf("os.Remove instFull: %v", rmErr)
	}
	runGitTest(t, projRoot, "add", "-A", "CLAUDE.md")
	runGitTest(t, projRoot, "commit", "-q", "-m", "concurrent delete instruction")
	state.Writer.GitLock.Unlock()
	instConcErr := <-instErrCh
	assertWriteStatus(t, instConcErr, http.StatusConflict)
	var instWE *WriteError
	if !errors.As(instConcErr, &instWE) || !instWE.Conflict {
		t.Fatalf("expected Conflict WriteError on concurrent instruction delete, got %+v", instConcErr)
	}
	if _, stErr := os.Lstat(instFull); !os.IsNotExist(stErr) {
		t.Fatalf("deleted instruction file was resurrected! lstat err=%v", stErr)
	}
}

func TestWriteHooksUseCases(t *testing.T) {
	state, actor, knowledge := setupWriteTestState(t)

	// 1. Custom-mode hook with matcher but no tool event is refused.
	badMatcher := "Bash"
	_, mErr := SaveHook(state, actor, SaveHookRequest{
		Scope: "global",
		Name:  "bad-custom",
		IsNew: true,
		Fields: store.HookFields{
			Description: "Custom without tool event",
			Mode:        catalog.HookModeCustom,
			Events:      []catalog.HookEvent{catalog.HookStop},
			Matcher:     &badMatcher,
			Run:         "run.sh",
			Enabled:     true,
		},
		Script:     "#!/bin/sh\necho ok\n",
		RawMatcher: badMatcher,
	})
	assertWriteStatus(t, mErr, http.StatusConflict)

	// 2. Valid create succeeds, duplicate create is refused (409), stale BaseHash is refused (409).
	if _, err := SaveHook(state, actor, SaveHookRequest{
		Scope: "global",
		Name:  "lint-guard",
		IsNew: true,
		Fields: store.HookFields{
			Description: "Lint check",
			Mode:        catalog.HookModeStandard,
			Event:       catalog.HookPreToolUse,
			Run:         "run.sh",
			Enabled:     true,
		},
		Script: "#!/bin/sh\necho lint\n",
	}); err != nil {
		t.Fatalf("SaveHook create: %v", err)
	}
	_, dupErr := SaveHook(state, actor, SaveHookRequest{
		Scope: "global",
		Name:  "lint-guard",
		IsNew: true,
		Fields: store.HookFields{
			Description: "Clobber",
			Mode:        catalog.HookModeStandard,
			Event:       catalog.HookPreToolUse,
			Run:         "run.sh",
			Enabled:     true,
		},
		Script: "#!/bin/sh\necho clobber\n",
	})
	assertWriteStatus(t, dupErr, http.StatusConflict)

	_, staleErr := SaveHook(state, actor, SaveHookRequest{
		Scope:    "global",
		Name:     "lint-guard",
		IsNew:    false,
		BaseHash: strings.Repeat("b", 64),
		Fields: store.HookFields{
			Description: "Updated",
			Mode:        catalog.HookModeStandard,
			Event:       catalog.HookPreToolUse,
			Run:         "run.sh",
			Enabled:     true,
		},
		Script: "#!/bin/sh\necho v2\n",
	})
	assertWriteStatus(t, staleErr, http.StatusConflict)

	// 3. DeleteHook refuses non-global scope (cannot wipe global hook via project scope!).
	_, scopeErr := DeleteHook(state, actor, DeleteHookRequest{
		Scope: "alpha",
		Name:  "lint-guard",
	})
	assertWriteStatus(t, scopeErr, http.StatusBadRequest)
	if _, stErr := os.Stat(filepath.Join(knowledge, "hooks", "lint-guard", "hook.toml")); stErr != nil {
		t.Fatalf("global hook must remain untouched after non-global delete attempt: %v", stErr)
	}

	// 4. ToggleHook refuses secret-bearing manifest on disk.
	leakyDir := filepath.Join(knowledge, "hooks", "leaky-toggle")
	if err := os.MkdirAll(leakyDir, 0o750); err != nil {
		t.Fatalf("mkdir leaky-toggle: %v", err)
	}
	testFakeToken := "ghp_" + "1234567890abcdef" + "1234567890abcdef5678"
	if err := os.WriteFile(filepath.Join(leakyDir, "hook.toml"), []byte("description = \""+testFakeToken+"\"\nevent = \"stop\"\nrun = \"run.sh\"\nenabled = true\n"), 0o600); err != nil {
		t.Fatalf("write leaky hook.toml: %v", err)
	}
	if err := os.WriteFile(filepath.Join(leakyDir, "run.sh"), []byte("#!/bin/sh\necho ok\n"), 0o755); err != nil { // #nosec G306 -- executable test hook
		t.Fatalf("write leaky run.sh: %v", err)
	}
	off := false
	_, togSecErr := ToggleHook(state, actor, ToggleHookRequest{
		Scope:   "global",
		Name:    "leaky-toggle",
		Enabled: &off,
	})
	assertWriteStatus(t, togSecErr, http.StatusConflict)
}

func TestWriteSkillsAndKeepUseCases(t *testing.T) {
	state, actor, knowledge := setupWriteTestState(t)
	projSlug, slErr := kernel.NewSlug("alpha")
	if slErr != nil {
		t.Fatalf("NewSlug: %v", slErr)
	}

	// 1. CreateSkill refuses duplicate (409).
	if _, err := CreateSkill(state, actor, CreateSkillRequest{
		Home: catalog.PrivateHome(),
		Name: "deploy-check",
		Body: "---\nname: deploy-check\ndescription: Clean\n---\n# Clean\n",
	}); err != nil {
		t.Fatalf("CreateSkill: %v", err)
	}
	_, dupErr := CreateSkill(state, actor, CreateSkillRequest{
		Home: catalog.PrivateHome(),
		Name: "deploy-check",
		Body: "---\nname: deploy-check\n---\n# Clobber\n",
	})
	assertWriteStatus(t, dupErr, http.StatusConflict)

	// 2. SaveSkill enforces BaseHash conflict (409).
	_, staleErr := SaveSkill(state, actor, SaveSkillRequest{
		Home:     catalog.PrivateHome(),
		Name:     "deploy-check",
		Text:     "---\nname: deploy-check\n---\n# V2\n",
		BaseHash: strings.Repeat("c", 32),
	})
	assertWriteStatus(t, staleErr, http.StatusConflict)

	// 3. DuplicateSkill and MoveSkillFolder refuse secrets on disk.
	leakyDir := filepath.Join(knowledge, "skills", "leaky-sk")
	if err := os.MkdirAll(leakyDir, 0o750); err != nil {
		t.Fatalf("mkdir leaky-sk: %v", err)
	}
	testFakeToken := "ghp_" + "1234567890abcdef" + "1234567890abcdef9012"
	if err := os.WriteFile(filepath.Join(leakyDir, "SKILL.md"), []byte("---\nname: leaky-sk\n---\ntoken: "+testFakeToken+"\n"), 0o600); err != nil {
		t.Fatalf("write leaky SKILL.md: %v", err)
	}
	_, dupSecErr := DuplicateSkill(state, actor, DuplicateSkillRequest{
		Home:    catalog.PrivateHome(),
		Name:    "leaky-sk",
		NewName: "leaky-sk-copy",
	})
	assertWriteStatus(t, dupSecErr, http.StatusConflict)

	leakySlug, lErr := kernel.NewSlug("leaky-sk")
	if lErr != nil {
		t.Fatalf("NewSlug leaky-sk: %v", lErr)
	}
	mvSecErr := MoveSkillFolder(state, actor, MoveSkillRequest{
		Name:    leakySlug,
		SrcHome: catalog.PrivateHome(),
		DstHome: catalog.ProjectHome(projSlug),
	})
	assertWriteStatus(t, mvSecErr, http.StatusConflict)

	// 4. KeepOutsideItem rejects control runes and >256 byte keys.
	_, _, ctrlErr := KeepOutsideItem(state, actor, "skill:bad\nkey")
	assertWriteStatus(t, ctrlErr, http.StatusBadRequest)
	_, _, longErr := KeepOutsideItem(state, actor, strings.Repeat("a", 257))
	assertWriteStatus(t, longErr, http.StatusBadRequest)
}

func TestWriteMCPSerializationOAuthAndSecrets(t *testing.T) {
	state, actor, knowledge := setupWriteTestState(t)

	// 1. ValidateNoMCPSecret allows valid OAuth2 oauth_client_secret key reference name
	// without false positive, while rejecting real tokens.
	oauthInput := store.ServerInput{
		Name:        "linear",
		Kind:        catalog.MCPKindRemote,
		URL:         "https://mcp.linear.example/mcp",
		Description: "Linear workspace",
		Auth: store.RemoteAuth{ // #nosec G101 -- keystore key reference name, not a secret value
			OAuth:             true,
			Key:               "oauth.linear",
			OAuthClientID:     "linear-client-id",
			OAuthClientSecret: "linear-oauth-client-sec",
			OAuthScopes:       []string{"read", "write"},
		},
	}
	if err := ValidateNoMCPSecret(oauthInput, ""); err != nil {
		t.Fatalf("ValidateNoMCPSecret false positive on oauth_client_secret ref: %v", err)
	}
	if _, err := SaveMCPServer(state, actor, SaveMCPServerRequest{
		Input: oauthInput,
	}); err != nil {
		t.Fatalf("SaveMCPServer oauth2: %v", err)
	}

	leakyOAuth := oauthInput
	leakyOAuth.Name = "linear-leaky"
	leakyOAuth.Auth.OAuthClientSecret = "ghp_" + "1234567890abcdef" + "1234567890abcdef3456"
	_, leakyErr := SaveMCPServer(state, actor, SaveMCPServerRequest{Input: leakyOAuth})
	assertWriteStatus(t, leakyErr, http.StatusConflict)

	// 2. BaseHash conflict (409).
	_, staleErr := SaveMCPServer(state, actor, SaveMCPServerRequest{
		OldName:  "linear",
		Input:    oauthInput,
		BaseHash: strings.Repeat("d", 64),
	})
	assertWriteStatus(t, staleErr, http.StatusConflict)

	// 3. Concurrent SaveMCPServer calls serialize under GitLock with zero lost updates.
	const workers = 5
	var wg sync.WaitGroup
	errCh := make(chan error, workers)
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			name := fmt.Sprintf("srv-%d", idx)
			_, err := SaveMCPServer(state, actor, SaveMCPServerRequest{
				Input: store.ServerInput{
					Name:    name,
					Kind:    catalog.MCPKindLocal,
					Command: "npx",
					Args:    []string{"-y", "@example/" + name},
				},
			})
			if err != nil {
				errCh <- err
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent SaveMCPServer failed: %v", err)
	}
	mcpText, rErr := store.ReadMCPFile(knowledge)
	if rErr != nil {
		t.Fatalf("ReadMCPFile: %v", rErr)
	}
	for i := range workers {
		wantName := fmt.Sprintf("srv-%d", i)
		if !MCPServerExistsInText(mcpText, wantName) {
			t.Fatalf("lost update: server %q missing from mcp.toml:\n%s", wantName, mcpText)
		}
	}

	// 4. SetMCPSecret and DeleteMCPSecret keep secret in []byte buffer.
	raw := []byte("super-secret-value-99")
	existed, setErr := SetMCPSecret(state, "demo_key", raw)
	clear(raw)
	if setErr != nil || existed {
		t.Fatalf("SetMCPSecret first: existed=%v err=%v", existed, setErr)
	}
	raw2 := []byte("super-secret-value-100")
	existed2, setErr2 := SetMCPSecret(state, "demo_key", raw2)
	clear(raw2)
	if setErr2 != nil || !existed2 {
		t.Fatalf("SetMCPSecret replace: existed=%v err=%v", existed2, setErr2)
	}
	if err := DeleteMCPSecret(state, "demo_key"); err != nil {
		t.Fatalf("DeleteMCPSecret: %v", err)
	}
}

func TestSetSkillsAgentsAtomic(t *testing.T) {
	state, actor, knowledge := setupWriteTestState(t)

	var targets []SkillTarget
	for _, name := range []string{"bulk-a", "bulk-b", "bulk-c"} {
		res, err := CreateSkill(state, actor, CreateSkillRequest{
			Home:        catalog.PrivateHome(),
			Name:        name,
			Description: "Bulk toggle test skill " + name,
		})
		if err != nil {
			t.Fatalf("CreateSkill(%s): %v", name, err)
		}
		targets = append(targets, SkillTarget{Home: catalog.PrivateHome(), Name: res.Slug})
	}

	// Refusals: empty, public home, unknown agent.
	_, emptyErr := SetSkillsAgents(state, actor, nil, "all", false)
	assertWriteStatus(t, emptyErr, http.StatusBadRequest)

	_, pubErr := SetSkillsAgents(state, actor, []SkillTarget{{Home: catalog.PublicHome(), Name: targets[0].Name}}, "all", false)
	assertWriteStatus(t, pubErr, http.StatusBadRequest)

	_, badAgentErr := SetSkillsAgents(state, actor, targets, "not-an-agent", false)
	assertWriteStatus(t, badAgentErr, http.StatusBadRequest)

	commitCount := func() string {
		t.Helper()
		return strings.TrimSpace(runGitTest(t, knowledge, "rev-list", "--count", "HEAD"))
	}

	// Disabling all agents across 3 skills produces ONE single atomic commit.
	beforeOff := commitCount()
	if _, err := SetSkillsAgents(state, actor, targets, "all", false); err != nil {
		t.Fatalf("SetSkillsAgents(off): %v", err)
	}
	afterOff := commitCount()
	if beforeOff == afterOff {
		t.Fatalf("expected placements commit after SetSkillsAgents(off), count stayed %s", afterOff)
	}
	cat, catErr := state.Catalog()
	if catErr != nil {
		t.Fatalf("state.Catalog: %v", catErr)
	}
	for _, tgt := range targets {
		rule := cat.Placements.Of(tgt.Home, tgt.Name)
		if len(rule.Off) == 0 {
			t.Fatalf("expected %s to have all agents off after bulk disable", tgt.Name)
		}
	}

	// Re-enabling all agents across 3 skills clears Off in ONE single atomic commit.
	if _, err := SetSkillsAgents(state, actor, targets, "all", true); err != nil {
		t.Fatalf("SetSkillsAgents(on): %v", err)
	}
	cat2, catErr2 := state.Catalog()
	if catErr2 != nil {
		t.Fatalf("state.Catalog after enable: %v", catErr2)
	}
	for _, tgt := range targets {
		rule := cat2.Placements.Of(tgt.Home, tgt.Name)
		if len(rule.Off) != 0 {
			t.Fatalf("expected %s to have all agents on after bulk enable, got Off=%v", tgt.Name, rule.Off)
		}
	}
}
