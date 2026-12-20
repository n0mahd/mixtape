package client

import (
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
