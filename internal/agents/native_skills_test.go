//go:build unix

package agents

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/safefs"
)

func seedTestSkill(t *testing.T, catalogRoot, slug string, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(catalogRoot, slug)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("mkdir skill %s: %v", slug, err)
	}
	for rel, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
			t.Fatalf("mkdir parent %s: %v", full, err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", full, err)
		}
	}
	return dir
}

func readTestMarker(t *testing.T, skillDir string) MixtapeManagedSkillMarker {
	t.Helper()
	p := filepath.Join(skillDir, MixtapeSkillMarkerFile)
	info, err := os.Lstat(p)
	if err != nil {
		t.Fatalf("lstat marker %s: %v", p, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		t.Fatalf("marker %s is not a regular file", p)
	}
	if info.Mode().Perm() != 0o644 {
		t.Fatalf("marker %s perm = %o, want 0644", p, info.Mode().Perm())
	}
	raw, err := os.ReadFile(p) //nolint:gosec // test file
	if err != nil {
		t.Fatalf("read marker %s: %v", p, err)
	}
	var m MixtapeManagedSkillMarker
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal marker %s: %v", p, err)
	}
	return m
}

func TestSyncAgentNativeSkillsOpenBotRoutingAndVCSFilter(t *testing.T) {
	catRoot := t.TempDir()
	skillA := seedTestSkill(t, catRoot, "skill-alpha", map[string]string{
		"SKILL.md":       "# Skill Alpha\nUse this skill.\n",
		"notes/guide.md": "# Guide\nDetails.\n",
		".git/HEAD":      "ref: refs/heads/main\n",
	})
	catalog := map[kernel.Slug]string{
		"skill-alpha": skillA,
	}

	// 1. OpenBot Claude-backed agent (case-insensitive "Claude") -> <ws>/.claude/skills
	claudeWS := t.TempDir()
	resClaude, err := SyncAgentNativeSkills(context.Background(), NativeSkillSyncOptions{
		Workspace: coreagents.WorkspaceConfig{
			Slug:         "ob-claude",
			Provider:     coreagents.ProviderOpenBot,
			ProviderName: "Claude",
			Mode:         coreagents.SyncModeTwoWay,
			Skills:       []kernel.Slug{"skill-alpha"},
		},
		ProviderRoot: claudeWS,
		SkillCatalog: catalog,
	})
	if err != nil {
		t.Fatalf("SyncAgentNativeSkills(claude): %v", err)
	}
	wantClaudeDir := filepath.Join(claudeWS, ".claude", "skills")
	if resClaude.SkillsDir != wantClaudeDir {
		t.Fatalf("SkillsDir = %q, want %q", resClaude.SkillsDir, wantClaudeDir)
	}
	if !slices.Equal(resClaude.Written, []string{"skill-alpha"}) {
		t.Fatalf("Written = %v, want [skill-alpha]", resClaude.Written)
	}
	gotMD, err := os.ReadFile(filepath.Join(wantClaudeDir, "skill-alpha", "SKILL.md")) //nolint:gosec // test file
	if err != nil || string(gotMD) != "# Skill Alpha\nUse this skill.\n" {
		t.Fatalf("claude SKILL.md = %q, err=%v", string(gotMD), err)
	}
	if _, err := os.Lstat(filepath.Join(wantClaudeDir, "skill-alpha", ".git")); !os.IsNotExist(err) {
		t.Fatalf("expected .git skipped during skill copy, err=%v", err)
	}
	if _, err := os.Lstat(filepath.Join(claudeWS, ".agents", "skills")); !os.IsNotExist(err) {
		t.Fatalf("expected .agents/skills NOT created for Claude-backed OpenBot agent")
	}
	m := readTestMarker(t, filepath.Join(wantClaudeDir, "skill-alpha"))
	if m.ManagedBy != "mixtape" || m.Slug != "skill-alpha" || m.Workspace != "ob-claude" || len(m.SHA256) != 64 {
		t.Fatalf("unexpected marker: %+v", m)
	}

	// 2. OpenBot Codex / Grok / default provider -> <ws>/.agents/skills
	for _, provName := range []string{"codex", "grok", ""} {
		ws := t.TempDir()
		res, sErr := SyncAgentNativeSkills(context.Background(), NativeSkillSyncOptions{
			Workspace: coreagents.WorkspaceConfig{
				Slug:         "ob-other",
				Provider:     coreagents.ProviderOpenBot,
				ProviderName: provName,
				Mode:         coreagents.SyncModeTwoWay,
				Skills:       []kernel.Slug{"skill-alpha"},
			},
			ProviderRoot: ws,
			SkillCatalog: catalog,
		})
		if sErr != nil {
			t.Fatalf("SyncAgentNativeSkills(%q): %v", provName, sErr)
		}
		wantDir := filepath.Join(ws, ".agents", "skills")
		if res.SkillsDir != wantDir {
			t.Fatalf("provider %q SkillsDir = %q, want %q", provName, res.SkillsDir, wantDir)
		}
		if _, statErr := os.Stat(filepath.Join(wantDir, "skill-alpha", "SKILL.md")); statErr != nil {
			t.Fatalf("expected SKILL.md under %s: %v", wantDir, statErr)
		}
	}
}

func TestSyncAgentNativeSkillsNonClobberAndOpenBotLock(t *testing.T) {
	catRoot := t.TempDir()
	catalog := map[kernel.Slug]string{
		"ob-managed":   seedTestSkill(t, catRoot, "ob-managed", map[string]string{"SKILL.md": "# Mixtape Version\n"}),
		"locked-skill": seedTestSkill(t, catRoot, "locked-skill", map[string]string{"SKILL.md": "# Mixtape Locked\n"}),
		"user-skill":   seedTestSkill(t, catRoot, "user-skill", map[string]string{"SKILL.md": "# Mixtape User\n"}),
		"other-ws":     seedTestSkill(t, catRoot, "other-ws", map[string]string{"SKILL.md": "# Mixtape OtherWS\n"}),
		"fresh-skill":  seedTestSkill(t, catRoot, "fresh-skill", map[string]string{"SKILL.md": "# Fresh Skill\n"}),
	}

	wsDir := t.TempDir()
	skillsDir := filepath.Join(wsDir, ".agents", "skills")
	if err := os.MkdirAll(filepath.Join(wsDir, ".openbot"), 0o750); err != nil {
		t.Fatalf("mkdir .openbot: %v", err)
	}
	if err := os.WriteFile(
		filepath.Join(wsDir, ".openbot", "skills-lock.json"),
		[]byte(`{"version":1,"skills":{"locked-skill":{"source":"openbot"},"locked-orphan":{"source":"openbot"}}}`),
		0o600,
	); err != nil {
		t.Fatalf("write skills-lock.json: %v", err)
	}

	// Pre-seed:
	// 1. OpenBot-managed skill (.openbot-managed.json)
	obSkillDir := filepath.Join(skillsDir, "ob-managed")
	if err := os.MkdirAll(obSkillDir, 0o750); err != nil {
		t.Fatalf("mkdir ob-managed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(obSkillDir, "SKILL.md"), []byte("# OpenBot Original\n"), 0o600); err != nil {
		t.Fatalf("write ob-managed SKILL.md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(obSkillDir, OpenBotSkillMarkerFile), []byte(`{"managed":true}`), 0o600); err != nil {
		t.Fatalf("write ob-managed marker: %v", err)
	}

	// 2. Hand-created user skill (no .mixtape-managed.json)
	userSkillDir := filepath.Join(skillsDir, "user-skill")
	if err := os.MkdirAll(userSkillDir, 0o750); err != nil {
		t.Fatalf("mkdir user-skill: %v", err)
	}
	if err := os.WriteFile(filepath.Join(userSkillDir, "SKILL.md"), []byte("# User Handcrafted\n"), 0o600); err != nil {
		t.Fatalf("write user-skill SKILL.md: %v", err)
	}

	// 3. Skill owned by a different Mixtape workspace
	otherWSDir := filepath.Join(skillsDir, "other-ws")
	if err := os.MkdirAll(otherWSDir, 0o750); err != nil {
		t.Fatalf("mkdir other-ws: %v", err)
	}
	if err := os.WriteFile(filepath.Join(otherWSDir, "SKILL.md"), []byte("# Other Workspace\n"), 0o600); err != nil {
		t.Fatalf("write other-ws SKILL.md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(otherWSDir, MixtapeSkillMarkerFile), []byte(`{"managed_by":"mixtape","slug":"other-ws","workspace":"someone-else","sha256":"abc"}`), 0o600); err != nil {
		t.Fatalf("write other-ws marker: %v", err)
	}

	// 4. Locked orphan directory that even has .mixtape-managed.json — skills-lock.json MUST prevent pruning!
	lockedOrphanDir := filepath.Join(skillsDir, "locked-orphan")
	if err := os.MkdirAll(lockedOrphanDir, 0o750); err != nil {
		t.Fatalf("mkdir locked-orphan: %v", err)
	}
	if err := os.WriteFile(filepath.Join(lockedOrphanDir, "SKILL.md"), []byte("# Locked Orphan\n"), 0o600); err != nil {
		t.Fatalf("write locked-orphan SKILL.md: %v", err)
	}
	if err := os.WriteFile(filepath.Join(lockedOrphanDir, MixtapeSkillMarkerFile), []byte(`{"managed_by":"mixtape","slug":"locked-orphan","workspace":"ob-main","sha256":"abc"}`), 0o600); err != nil {
		t.Fatalf("write locked-orphan marker: %v", err)
	}

	res, err := SyncAgentNativeSkills(context.Background(), NativeSkillSyncOptions{
		Workspace: coreagents.WorkspaceConfig{
			Slug:         "ob-main",
			Provider:     coreagents.ProviderOpenBot,
			ProviderName: "codex",
			Mode:         coreagents.SyncModeTwoWay,
			Skills:       []kernel.Slug{"ob-managed", "locked-skill", "user-skill", "other-ws", "fresh-skill"},
		},
		ProviderRoot: wsDir,
		SkillCatalog: catalog,
	})
	if err != nil {
		t.Fatalf("SyncAgentNativeSkills: %v", err)
	}
	if !slices.Equal(res.Written, []string{"fresh-skill"}) {
		t.Fatalf("Written = %v, want [fresh-skill]", res.Written)
	}
	if len(res.Pruned) != 0 {
		t.Fatalf("expected 0 pruned, got %v", res.Pruned)
	}
	for _, wantSkip := range []string{"locked-skill", "ob-managed", "other-ws", "user-skill"} {
		if !slices.Contains(res.Skipped, wantSkip) {
			t.Fatalf("expected %q in Skipped=%v", wantSkip, res.Skipped)
		}
	}
	// Verify none of the protected directories were touched or created.
	if got, rErr := os.ReadFile(filepath.Join(obSkillDir, "SKILL.md")); rErr != nil || string(got) != "# OpenBot Original\n" { //nolint:gosec // test file
		t.Fatalf("ob-managed was overwritten: %q err=%v", string(got), rErr)
	}
	if got, rErr := os.ReadFile(filepath.Join(userSkillDir, "SKILL.md")); rErr != nil || string(got) != "# User Handcrafted\n" { //nolint:gosec // test file
		t.Fatalf("user-skill was overwritten: %q err=%v", string(got), rErr)
	}
	if got, rErr := os.ReadFile(filepath.Join(otherWSDir, "SKILL.md")); rErr != nil || string(got) != "# Other Workspace\n" { //nolint:gosec // test file
		t.Fatalf("other-ws was overwritten: %q err=%v", string(got), rErr)
	}
	if _, statErr := os.Lstat(filepath.Join(skillsDir, "locked-skill")); !os.IsNotExist(statErr) {
		t.Fatalf("locked-skill must NOT be created when listed in skills-lock.json")
	}
	if _, statErr := os.Lstat(lockedOrphanDir); statErr != nil {
		t.Fatalf("locked-orphan must NOT be pruned when listed in skills-lock.json: %v", statErr)
	}

	// Corrupt skills-lock.json MUST fail closed (never guess and clobber).
	if wErr := os.WriteFile(filepath.Join(wsDir, ".openbot", "skills-lock.json"), []byte(`{not-json`), 0o600); wErr != nil {
		t.Fatalf("corrupt skills-lock.json: %v", wErr)
	}
	if _, err := SyncAgentNativeSkills(context.Background(), NativeSkillSyncOptions{
		Workspace: coreagents.WorkspaceConfig{
			Slug:     "ob-main",
			Provider: coreagents.ProviderOpenBot,
			Mode:     coreagents.SyncModeTwoWay,
			Skills:   nil,
		},
		ProviderRoot: wsDir,
		SkillCatalog: catalog,
	}); err == nil {
		t.Fatalf("expected corrupt skills-lock.json to fail closed")
	}
}

func TestSyncAgentNativeSkillsUpdatePruningAndGrokMuse(t *testing.T) {
	catRoot := t.TempDir()
	skillADir := seedTestSkill(t, catRoot, "skill-a", map[string]string{
		"SKILL.md":   "# Skill A v1\n",
		"old-ref.md": "stale\n",
	})
	skillBDir := seedTestSkill(t, catRoot, "skill-b", map[string]string{
		"SKILL.md": "# Skill B\n",
	})
	catalog := map[kernel.Slug]string{
		"skill-a": skillADir,
		"skill-b": skillBDir,
	}

	for _, tc := range []struct {
		name     string
		provider coreagents.ProviderKind
		slug     kernel.Slug
	}{
		{name: "grokbot", provider: coreagents.ProviderGrokBot, slug: "grok-local"},
		{name: "muse", provider: coreagents.ProviderMuse, slug: "muse-local"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			skillsDir := filepath.Join(root, "skills")

			// Seed a hand-created user skill that must survive every sync & prune pass.
			manualDir := filepath.Join(skillsDir, "manual-skill")
			if err := os.MkdirAll(manualDir, 0o750); err != nil {
				t.Fatalf("mkdir manual-skill: %v", err)
			}
			if err := os.WriteFile(filepath.Join(manualDir, "SKILL.md"), []byte("# Manual\n"), 0o600); err != nil {
				t.Fatalf("write manual SKILL.md: %v", err)
			}

			// 1. Initial materialize of skill-a + skill-b.
			res1, err := SyncAgentNativeSkills(context.Background(), NativeSkillSyncOptions{
				Workspace: coreagents.WorkspaceConfig{
					Slug:     tc.slug,
					Provider: tc.provider,
					Mode:     coreagents.SyncModeTwoWay,
					Skills:   []kernel.Slug{"skill-b", "skill-a"},
				},
				ProviderRoot: root,
				SkillCatalog: catalog,
			})
			if err != nil {
				t.Fatalf("initial sync: %v", err)
			}
			if res1.SkillsDir != skillsDir || !slices.Equal(res1.Written, []string{"skill-a", "skill-b"}) {
				t.Fatalf("unexpected res1: %+v", res1)
			}
			m1 := readTestMarker(t, filepath.Join(skillsDir, "skill-a"))

			// 2. No-op re-sync reports Unchanged.
			res2, err := SyncAgentNativeSkills(context.Background(), NativeSkillSyncOptions{
				Workspace: coreagents.WorkspaceConfig{
					Slug:     tc.slug,
					Provider: tc.provider,
					Mode:     coreagents.SyncModeTwoWay,
					Skills:   []kernel.Slug{"skill-a", "skill-b"},
				},
				ProviderRoot: root,
				SkillCatalog: catalog,
			})
			if err != nil {
				t.Fatalf("noop sync: %v", err)
			}
			if len(res2.Written) != 0 || !slices.Equal(res2.Unchanged, []string{"skill-a", "skill-b"}) {
				t.Fatalf("unexpected res2: %+v", res2)
			}

			// 3. Update skill-a (modify SKILL.md, add new-ref.md, remove old-ref.md) and remove skill-b -> update + prune!
			updatedSkillA := seedTestSkill(t, t.TempDir(), "skill-a", map[string]string{
				"SKILL.md":   "# Skill A v2\n",
				"new-ref.md": "fresh\n",
			})
			updatedCatalog := map[kernel.Slug]string{
				"skill-a": updatedSkillA,
				"skill-b": skillBDir,
			}
			res3, err := SyncAgentNativeSkills(context.Background(), NativeSkillSyncOptions{
				Workspace: coreagents.WorkspaceConfig{
					Slug:     tc.slug,
					Provider: tc.provider,
					Mode:     coreagents.SyncModeTwoWay,
					Skills:   []kernel.Slug{"skill-a"},
				},
				ProviderRoot: root,
				SkillCatalog: updatedCatalog,
			})
			if err != nil {
				t.Fatalf("update+prune sync: %v", err)
			}
			if !slices.Equal(res3.Written, []string{"skill-a"}) || !slices.Equal(res3.Pruned, []string{"skill-b"}) {
				t.Fatalf("unexpected res3: %+v", res3)
			}
			if got, rErr := os.ReadFile(filepath.Join(skillsDir, "skill-a", "SKILL.md")); rErr != nil || string(got) != "# Skill A v2\n" { //nolint:gosec // test file
				t.Fatalf("skill-a SKILL.md not updated: %q err=%v", string(got), rErr)
			}
			if _, statErr := os.Lstat(filepath.Join(skillsDir, "skill-a", "old-ref.md")); !os.IsNotExist(statErr) {
				t.Fatalf("expected stale old-ref.md removed from updated skill-a")
			}
			if _, statErr := os.Lstat(filepath.Join(skillsDir, "skill-a", "new-ref.md")); statErr != nil {
				t.Fatalf("expected new-ref.md added to updated skill-a: %v", statErr)
			}
			m3 := readTestMarker(t, filepath.Join(skillsDir, "skill-a"))
			if m3.SHA256 == m1.SHA256 {
				t.Fatalf("expected updated sha256 in .mixtape-managed.json")
			}
			if _, statErr := os.Lstat(filepath.Join(skillsDir, "skill-b")); !os.IsNotExist(statErr) {
				t.Fatalf("expected removed skill-b pruned cleanly")
			}
			if got, rErr := os.ReadFile(filepath.Join(manualDir, "SKILL.md")); rErr != nil || string(got) != "# Manual\n" { //nolint:gosec // test file
				t.Fatalf("manual-skill must not be pruned: %q err=%v", string(got), rErr)
			}
		})
	}
}

func TestSyncAgentNativeSkillsSymlinkRefusal(t *testing.T) {
	catRoot := t.TempDir()
	skillOK := seedTestSkill(t, catRoot, "skill-ok", map[string]string{
		"SKILL.md": "# OK\n",
	})
	catalog := map[kernel.Slug]string{"skill-ok": skillOK}

	// 1. Symlinked ProviderRoot refused.
	realRoot := t.TempDir()
	symRoot := filepath.Join(t.TempDir(), "sym-root")
	if err := os.Symlink(realRoot, symRoot); err != nil {
		t.Fatalf("symlink root: %v", err)
	}
	if _, err := SyncAgentNativeSkills(context.Background(), NativeSkillSyncOptions{
		Workspace:    coreagents.WorkspaceConfig{Slug: "grok-sym", Provider: coreagents.ProviderGrokBot, Mode: coreagents.SyncModeTwoWay, Skills: []kernel.Slug{"skill-ok"}},
		ProviderRoot: symRoot,
		SkillCatalog: catalog,
	}); !errors.Is(err, safefs.ErrSymlink) {
		t.Fatalf("expected ErrSymlink for symlinked ProviderRoot, got %v", err)
	}

	// 2. Symlinked native skills subdirectory (.claude/skills or skills) refused.
	wsDir := t.TempDir()
	outsideSkills := t.TempDir()
	if err := os.MkdirAll(filepath.Join(wsDir, ".claude"), 0o750); err != nil {
		t.Fatalf("mkdir .claude: %v", err)
	}
	if err := os.Symlink(outsideSkills, filepath.Join(wsDir, ".claude", "skills")); err != nil {
		t.Fatalf("symlink .claude/skills: %v", err)
	}
	if _, err := SyncAgentNativeSkills(context.Background(), NativeSkillSyncOptions{
		Workspace:    coreagents.WorkspaceConfig{Slug: "ob-sym", Provider: coreagents.ProviderOpenBot, ProviderName: "claude", Mode: coreagents.SyncModeTwoWay, Skills: []kernel.Slug{"skill-ok"}},
		ProviderRoot: wsDir,
		SkillCatalog: catalog,
	}); !errors.Is(err, safefs.ErrSymlink) {
		t.Fatalf("expected ErrSymlink for symlinked .claude/skills, got %v", err)
	}

	// 3. Symlinked skill folder inside <skillsRoot> skipped safely (never written or pruned).
	grokRoot := t.TempDir()
	grokSkills := filepath.Join(grokRoot, "skills")
	if mkErr := os.MkdirAll(grokSkills, 0o750); mkErr != nil {
		t.Fatalf("mkdir skills: %v", mkErr)
	}
	outsideSkillDir := t.TempDir()
	if wErr := os.WriteFile(filepath.Join(outsideSkillDir, "SKILL.md"), []byte("# Outside\n"), 0o600); wErr != nil {
		t.Fatalf("write outside SKILL.md: %v", wErr)
	}
	if slErr := os.Symlink(outsideSkillDir, filepath.Join(grokSkills, "skill-ok")); slErr != nil {
		t.Fatalf("symlink skill-ok: %v", slErr)
	}
	resSym, symErr := SyncAgentNativeSkills(context.Background(), NativeSkillSyncOptions{
		Workspace:    coreagents.WorkspaceConfig{Slug: "grok-s", Provider: coreagents.ProviderGrokBot, Mode: coreagents.SyncModeTwoWay, Skills: []kernel.Slug{"skill-ok"}},
		ProviderRoot: grokRoot,
		SkillCatalog: catalog,
	})
	if symErr != nil {
		t.Fatalf("SyncAgentNativeSkills(symlinked skill dir): %v", symErr)
	}
	if !slices.Contains(resSym.Skipped, "skill-ok") {
		t.Fatalf("expected symlinked skill-ok skipped, got %+v", resSym)
	}
	if got, rErr := os.ReadFile(filepath.Join(outsideSkillDir, "SKILL.md")); rErr != nil || string(got) != "# Outside\n" { //nolint:gosec // test file
		t.Fatalf("outside symlinked skill dir was modified: %q err=%v", string(got), rErr)
	}

	// 4. Symlinked .mixtape-managed.json inside an existing directory MUST NOT allow pruning or overwrite.
	fakeMarker := filepath.Join(t.TempDir(), "marker.json")
	if wErr := os.WriteFile(fakeMarker, []byte(`{"managed_by":"mixtape","slug":"trap-prune","workspace":"grok-s","sha256":"deadbeef"}`), 0o600); wErr != nil {
		t.Fatalf("write fake marker: %v", wErr)
	}
	trapDir := filepath.Join(grokSkills, "trap-prune")
	if mkErr := os.MkdirAll(trapDir, 0o750); mkErr != nil {
		t.Fatalf("mkdir trap-prune: %v", mkErr)
	}
	if slErr := os.Symlink(fakeMarker, filepath.Join(trapDir, MixtapeSkillMarkerFile)); slErr != nil {
		t.Fatalf("symlink marker: %v", slErr)
	}
	resPrune, pruneErr := SyncAgentNativeSkills(context.Background(), NativeSkillSyncOptions{
		Workspace:    coreagents.WorkspaceConfig{Slug: "grok-s", Provider: coreagents.ProviderGrokBot, Mode: coreagents.SyncModeTwoWay, Skills: nil},
		ProviderRoot: grokRoot,
		SkillCatalog: catalog,
	})
	if pruneErr != nil {
		t.Fatalf("SyncAgentNativeSkills(prune check): %v", pruneErr)
	}
	if len(resPrune.Pruned) != 0 {
		t.Fatalf("expected 0 pruned for symlinked marker dir, got %v", resPrune.Pruned)
	}
	if _, statErr := os.Lstat(trapDir); statErr != nil {
		t.Fatalf("trap-prune dir with symlinked marker must NOT be deleted: %v", statErr)
	}

	// 5. Source skill containing a symlink is skipped safely.
	symSrcDir := seedTestSkill(t, catRoot, "skill-bad-src", map[string]string{"SKILL.md": "# Bad\n"})
	if slErr := os.Symlink(outsideSkillDir, filepath.Join(symSrcDir, "escape")); slErr != nil {
		t.Fatalf("symlink source escape: %v", slErr)
	}
	resBadSrc, badSrcErr := SyncAgentNativeSkills(context.Background(), NativeSkillSyncOptions{
		Workspace:    coreagents.WorkspaceConfig{Slug: "grok-s2", Provider: coreagents.ProviderGrokBot, Mode: coreagents.SyncModeTwoWay, Skills: []kernel.Slug{"skill-bad-src"}},
		ProviderRoot: t.TempDir(),
		SkillCatalog: map[kernel.Slug]string{"skill-bad-src": symSrcDir},
	})
	if badSrcErr != nil {
		t.Fatalf("SyncAgentNativeSkills(bad src): %v", badSrcErr)
	}
	if !slices.Contains(resBadSrc.Skipped, "skill-bad-src") {
		t.Fatalf("expected symlinked source skill skipped, got %+v", resBadSrc)
	}
}

func TestSyncAgentNativeSkillsOpenBotProviderSwitchPrunesInactiveDir(t *testing.T) {
	catRoot := t.TempDir()
	catalog := map[kernel.Slug]string{
		"skill-a": seedTestSkill(t, catRoot, "skill-a", map[string]string{"SKILL.md": "# Skill A\n"}),
		"skill-b": seedTestSkill(t, catRoot, "skill-b", map[string]string{"SKILL.md": "# Skill B\n"}),
	}

	wsDir := t.TempDir()
	claudeSkills := filepath.Join(wsDir, ".claude", "skills")
	agentsSkills := filepath.Join(wsDir, ".agents", "skills")

	// Seed protected skills in both directories that must NEVER be pruned across provider switches.
	seedProtected := func(baseDir string) {
		t.Helper()
		obDir := filepath.Join(baseDir, "ob-native")
		userDir := filepath.Join(baseDir, "handcrafted")
		otherWSDir := filepath.Join(baseDir, "other-ws-skill")
		for _, d := range []string{obDir, userDir, otherWSDir} {
			if err := os.MkdirAll(d, 0o750); err != nil {
				t.Fatalf("mkdir %s: %v", d, err)
			}
		}
		if err := os.WriteFile(filepath.Join(obDir, "SKILL.md"), []byte("# OB\n"), 0o600); err != nil {
			t.Fatalf("write ob SKILL.md: %v", err)
		}
		if err := os.WriteFile(filepath.Join(obDir, OpenBotSkillMarkerFile), []byte(`{}`), 0o600); err != nil {
			t.Fatalf("write ob marker: %v", err)
		}
		if err := os.WriteFile(filepath.Join(userDir, "SKILL.md"), []byte("# User\n"), 0o600); err != nil {
			t.Fatalf("write user SKILL.md: %v", err)
		}
		if err := os.WriteFile(filepath.Join(otherWSDir, "SKILL.md"), []byte("# Other\n"), 0o600); err != nil {
			t.Fatalf("write other SKILL.md: %v", err)
		}
		if err := os.WriteFile(filepath.Join(otherWSDir, MixtapeSkillMarkerFile), []byte(`{"managed_by":"mixtape","slug":"other-ws-skill","workspace":"another-agent","sha256":"abc"}`), 0o600); err != nil {
			t.Fatalf("write other marker: %v", err)
		}
	}
	seedProtected(claudeSkills)
	seedProtected(agentsSkills)

	// 1. Start on ProviderName = "claude" -> writes skill-a into .claude/skills.
	res1, err := SyncAgentNativeSkills(context.Background(), NativeSkillSyncOptions{
		Workspace: coreagents.WorkspaceConfig{
			Slug:         "ob-switch",
			Provider:     coreagents.ProviderOpenBot,
			ProviderName: "claude",
			Mode:         coreagents.SyncModeTwoWay,
			Skills:       []kernel.Slug{"skill-a"},
		},
		ProviderRoot: wsDir,
		SkillCatalog: catalog,
	})
	if err != nil {
		t.Fatalf("initial claude sync: %v", err)
	}
	if !slices.Equal(res1.Written, []string{"skill-a"}) {
		t.Fatalf("res1.Written = %v, want [skill-a]", res1.Written)
	}

	// 2. Switch "claude" -> "codex": writes skill-a into .agents/skills AND prunes stale skill-a from .claude/skills!
	res2, err := SyncAgentNativeSkills(context.Background(), NativeSkillSyncOptions{
		Workspace: coreagents.WorkspaceConfig{
			Slug:         "ob-switch",
			Provider:     coreagents.ProviderOpenBot,
			ProviderName: "codex",
			Mode:         coreagents.SyncModeTwoWay,
			Skills:       []kernel.Slug{"skill-a"},
		},
		ProviderRoot: wsDir,
		SkillCatalog: catalog,
	})
	if err != nil {
		t.Fatalf("claude->codex sync: %v", err)
	}
	if !slices.Equal(res2.Written, []string{"skill-a"}) || !slices.Equal(res2.Pruned, []string{"skill-a"}) {
		t.Fatalf("claude->codex res2 = %+v, want Written=[skill-a] Pruned=[skill-a]", res2)
	}
	if _, statErr := os.Lstat(filepath.Join(claudeSkills, "skill-a")); !os.IsNotExist(statErr) {
		t.Fatalf("expected stale skill-a pruned from .claude/skills")
	}
	if _, statErr := os.Stat(filepath.Join(agentsSkills, "skill-a", "SKILL.md")); statErr != nil {
		t.Fatalf("expected skill-a in .agents/skills: %v", statErr)
	}

	// 3. Switch "codex" -> "claude" with skill-b: writes skill-b into .claude/skills AND prunes skill-a from .agents/skills!
	res3, err := SyncAgentNativeSkills(context.Background(), NativeSkillSyncOptions{
		Workspace: coreagents.WorkspaceConfig{
			Slug:         "ob-switch",
			Provider:     coreagents.ProviderOpenBot,
			ProviderName: "claude",
			Mode:         coreagents.SyncModeTwoWay,
			Skills:       []kernel.Slug{"skill-b"},
		},
		ProviderRoot: wsDir,
		SkillCatalog: catalog,
	})
	if err != nil {
		t.Fatalf("codex->claude sync: %v", err)
	}
	if !slices.Equal(res3.Written, []string{"skill-b"}) || !slices.Equal(res3.Pruned, []string{"skill-a"}) {
		t.Fatalf("codex->claude res3 = %+v, want Written=[skill-b] Pruned=[skill-a]", res3)
	}
	if _, statErr := os.Lstat(filepath.Join(agentsSkills, "skill-a")); !os.IsNotExist(statErr) {
		t.Fatalf("expected stale skill-a pruned from .agents/skills")
	}

	// 4. Switch "claude" -> "" (default -> .agents/skills) with Skills = nil on a fresh ws where .agents/skills does not exist:
	//    must STILL prune stale skill-b from inactive .claude/skills without creating .agents/skills!
	wsEmptyActive := t.TempDir()
	if _, sErr := SyncAgentNativeSkills(context.Background(), NativeSkillSyncOptions{
		Workspace:    coreagents.WorkspaceConfig{Slug: "ob-empty", Provider: coreagents.ProviderOpenBot, ProviderName: "claude", Mode: coreagents.SyncModeTwoWay, Skills: []kernel.Slug{"skill-b"}},
		ProviderRoot: wsEmptyActive,
		SkillCatalog: catalog,
	}); sErr != nil {
		t.Fatalf("seed wsEmptyActive: %v", sErr)
	}
	res4, err := SyncAgentNativeSkills(context.Background(), NativeSkillSyncOptions{
		Workspace:    coreagents.WorkspaceConfig{Slug: "ob-empty", Provider: coreagents.ProviderOpenBot, ProviderName: "", Mode: coreagents.SyncModeTwoWay, Skills: nil},
		ProviderRoot: wsEmptyActive,
		SkillCatalog: catalog,
	})
	if err != nil {
		t.Fatalf("claude->empty(no skills) sync: %v", err)
	}
	if !slices.Equal(res4.Pruned, []string{"skill-b"}) {
		t.Fatalf("expected skill-b pruned from inactive .claude/skills, got %+v", res4)
	}
	if _, statErr := os.Lstat(filepath.Join(wsEmptyActive, ".agents", "skills")); !os.IsNotExist(statErr) {
		t.Fatalf("expected empty active .agents/skills not created")
	}

	// 5. Verify all protected dirs in both .claude/skills and .agents/skills stayed untouched.
	for _, base := range []string{claudeSkills, agentsSkills} {
		for _, protected := range []string{"ob-native", "handcrafted", "other-ws-skill"} {
			if _, statErr := os.Stat(filepath.Join(base, protected, "SKILL.md")); statErr != nil {
				t.Fatalf("protected skill %s/%s was removed or damaged: %v", base, protected, statErr)
			}
		}
	}

	// 6. Symlinked inactive alternate directory fails closed with ErrSymlink.
	wsAltSym := t.TempDir()
	if err := os.MkdirAll(filepath.Join(wsAltSym, ".claude"), 0o750); err != nil {
		t.Fatalf("mkdir .claude: %v", err)
	}
	if err := os.Symlink(t.TempDir(), filepath.Join(wsAltSym, ".claude", "skills")); err != nil {
		t.Fatalf("symlink alt .claude/skills: %v", err)
	}
	if _, err := SyncAgentNativeSkills(context.Background(), NativeSkillSyncOptions{
		Workspace:    coreagents.WorkspaceConfig{Slug: "ob-alt-sym", Provider: coreagents.ProviderOpenBot, ProviderName: "codex", Mode: coreagents.SyncModeTwoWay, Skills: []kernel.Slug{"skill-a"}},
		ProviderRoot: wsAltSym,
		SkillCatalog: catalog,
	}); !errors.Is(err, safefs.ErrSymlink) {
		t.Fatalf("expected ErrSymlink for symlinked inactive .claude/skills, got %v", err)
	}
}

func TestSyncAgentNativeSkillsMalformedSkillsLockFailClosed(t *testing.T) {
	catRoot := t.TempDir()
	catalog := map[kernel.Slug]string{
		"skill-a": seedTestSkill(t, catRoot, "skill-a", map[string]string{"SKILL.md": "# A\n"}),
	}

	malformed := []struct {
		name string
		body string
	}{
		{name: "empty", body: ""},
		{name: "whitespace_only", body: "   \n\t  "},
		{name: "invalid_json", body: "{not-json"},
		{name: "top_null", body: "null"},
		{name: "top_number", body: "123"},
		{name: "top_string", body: `"skill-a"`},
		{name: "skills_null", body: `{"version":1,"skills":null}`},
		{name: "skills_number", body: `{"skills":123}`},
		{name: "skills_string", body: `{"skills":"skill-a"}`},
		{name: "entries_null", body: `{"entries":null}`},
		{name: "packages_bool", body: `{"packages":true}`},
		{name: "array_number_elem", body: `[123]`},
		{name: "array_unknown_obj", body: `[{"package":"foo"}]`},
		{name: "skills_array_number", body: `{"skills":[123]}`},
		{name: "skills_array_unknown_obj", body: `{"skills":[{"package":"foo"}]}`},
		{name: "skills_array_empty_str", body: `{"skills":[""]}`},
		{name: "skills_map_null_val", body: `{"skills":{"skill-a":null}}`},
		{name: "skills_map_num_val", body: `{"skills":{"skill-a":42}}`},
		{name: "unrecognized_container", body: `{"unknown_bucket":["skill-a"]}`},
		{name: "flat_map_number_val", body: `{"skill-a":123}`},
		{name: "flat_map_null_val", body: `{"skill-a":null}`},
		{name: "flat_map_bool_val", body: `{"skill-a":true}`},
		{name: "extra_non_metadata_alongside_skills", body: `{"skills":{},"extra":["skill-a"]}`},
	}

	for _, tc := range malformed {
		t.Run("reject_"+tc.name, func(t *testing.T) {
			wsDir := t.TempDir()
			if err := os.MkdirAll(filepath.Join(wsDir, ".openbot"), 0o750); err != nil {
				t.Fatalf("mkdir .openbot: %v", err)
			}
			if err := os.WriteFile(filepath.Join(wsDir, ".openbot", "skills-lock.json"), []byte(tc.body), 0o600); err != nil {
				t.Fatalf("write lockfile: %v", err)
			}
			if _, err := SyncAgentNativeSkills(context.Background(), NativeSkillSyncOptions{
				Workspace: coreagents.WorkspaceConfig{
					Slug:     "ob-lock",
					Provider: coreagents.ProviderOpenBot,
					Mode:     coreagents.SyncModeTwoWay,
					Skills:   []kernel.Slug{"skill-a"},
				},
				ProviderRoot: wsDir,
				SkillCatalog: catalog,
			}); err == nil {
				t.Fatalf("expected malformed skills-lock.json (%s: %q) to fail closed", tc.name, tc.body)
			}
		})
	}

	// Valid lockfile formats must still parse and lock the expected slugs.
	validCases := []struct {
		name string
		body string
		want []string
	}{
		{name: "empty_obj", body: `{}`, want: nil},
		{name: "skills_map", body: `{"version":1,"skills":{"skill-a":{"source":"openbot"}}}`, want: []string{"skill-a"}},
		{name: "skills_array_mixed", body: `{"version":1,"skills":["s1",{"slug":"s2"},{"name":"s3"},{"id":"s4"}]}`, want: []string{"s1", "s2", "s3", "s4"}},
		{name: "entries_array", body: `{"entries":[{"name":"e1"}]}`, want: []string{"e1"}},
		{name: "packages_map_str", body: `{"packages":{"p1":"1.0.0"}}`, want: []string{"p1"}},
		{name: "top_array", body: `["a1","a2"]`, want: []string{"a1", "a2"}},
		{name: "flat_map", body: `{"version":1,"my-skill":{"source":"openbot"}}`, want: []string{"my-skill"}},
	}
	for _, tc := range validCases {
		t.Run("accept_"+tc.name, func(t *testing.T) {
			got, err := parseOpenBotSkillsLockJSON([]byte(tc.body))
			if err != nil {
				t.Fatalf("parseOpenBotSkillsLockJSON(%s) unexpected error: %v", tc.name, err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("parsed %v, want %v", got, tc.want)
			}
			for _, w := range tc.want {
				if _, ok := got[w]; !ok {
					t.Fatalf("missing expected locked slug %q in %v", w, got)
				}
			}
		})
	}
}

func TestSyncAgentNativeSkillsSharedRootCrossWorkspaceIsolation(t *testing.T) {
	catRoot := t.TempDir()
	catalog := map[kernel.Slug]string{
		"skill-a": seedTestSkill(t, catRoot, "skill-a", map[string]string{"SKILL.md": "# Skill A\n"}),
		"skill-b": seedTestSkill(t, catRoot, "skill-b", map[string]string{"SKILL.md": "# Skill B\n"}),
	}

	for _, tc := range []struct {
		name     string
		provider coreagents.ProviderKind
	}{
		{name: "grokbot_shared_root", provider: coreagents.ProviderGrokBot},
		{name: "muse_shared_root", provider: coreagents.ProviderMuse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sharedRoot := t.TempDir()
			skillsDir := filepath.Join(sharedRoot, "skills")

			// Workspace A installs skill-a.
			if resA, err := SyncAgentNativeSkills(context.Background(), NativeSkillSyncOptions{
				Workspace:    coreagents.WorkspaceConfig{Slug: "ws-alpha", Provider: tc.provider, Mode: coreagents.SyncModeTwoWay, Skills: []kernel.Slug{"skill-a"}},
				ProviderRoot: sharedRoot,
				SkillCatalog: catalog,
			}); err != nil || !slices.Equal(resA.Written, []string{"skill-a"}) {
				t.Fatalf("ws-alpha initial sync = (%+v, %v)", resA, err)
			}

			// Workspace B installs skill-b into the SAME shared skills/ root without pruning ws-alpha's skill-a.
			if resB, err := SyncAgentNativeSkills(context.Background(), NativeSkillSyncOptions{
				Workspace:    coreagents.WorkspaceConfig{Slug: "ws-beta", Provider: tc.provider, Mode: coreagents.SyncModeTwoWay, Skills: []kernel.Slug{"skill-b"}},
				ProviderRoot: sharedRoot,
				SkillCatalog: catalog,
			}); err != nil || !slices.Equal(resB.Written, []string{"skill-b"}) || len(resB.Pruned) != 0 {
				t.Fatalf("ws-beta initial sync = (%+v, %v)", resB, err)
			}

			// Workspace A removes its LAST skill (Skills: nil) -> prunes ONLY skill-a; ws-beta's skill-b stays intact!
			resAEmpty, err := SyncAgentNativeSkills(context.Background(), NativeSkillSyncOptions{
				Workspace:    coreagents.WorkspaceConfig{Slug: "ws-alpha", Provider: tc.provider, Mode: coreagents.SyncModeTwoWay, Skills: nil},
				ProviderRoot: sharedRoot,
				SkillCatalog: catalog,
			})
			if err != nil {
				t.Fatalf("ws-alpha empty sync: %v", err)
			}
			if !slices.Equal(resAEmpty.Pruned, []string{"skill-a"}) {
				t.Fatalf("ws-alpha empty sync Pruned = %v, want [skill-a]", resAEmpty.Pruned)
			}
			if _, statErr := os.Lstat(filepath.Join(skillsDir, "skill-a")); !os.IsNotExist(statErr) {
				t.Fatalf("expected skill-a pruned when removed by owning ws-alpha")
			}
			if got, rErr := os.ReadFile(filepath.Join(skillsDir, "skill-b", "SKILL.md")); rErr != nil || string(got) != "# Skill B\n" { //nolint:gosec // test file
				t.Fatalf("ws-beta skill-b must NOT be pruned by ws-alpha: got=%q err=%v", string(got), rErr)
			}

			// Workspace B removes its last skill -> prunes skill-b cleanly.
			resBEmpty, err := SyncAgentNativeSkills(context.Background(), NativeSkillSyncOptions{
				Workspace:    coreagents.WorkspaceConfig{Slug: "ws-beta", Provider: tc.provider, Mode: coreagents.SyncModeTwoWay, Skills: nil},
				ProviderRoot: sharedRoot,
				SkillCatalog: catalog,
			})
			if err != nil || !slices.Equal(resBEmpty.Pruned, []string{"skill-b"}) {
				t.Fatalf("ws-beta empty sync = (%+v, %v)", resBEmpty, err)
			}
		})
	}
}
