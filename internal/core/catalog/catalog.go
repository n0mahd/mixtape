// Package catalog holds Mixtape's pure Catalog, Distribution, Proposal, Release,
// and Machine Status domain types, wire formats, validation rules, and policy logic.
package catalog

import (
	"cmp"
	"slices"

	"github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/kernel"
	"github.com/n0mahd/mixtape/internal/core/routines"
	"github.com/n0mahd/mixtape/internal/core/scan"
)

// Harness is an alias for kernel.HarnessKind representing all 14 supported harnesses.
type Harness = kernel.HarnessKind

// InstructionFile is an instruction file (AGENTS.md, CLAUDE.md) for global or project scope.
type InstructionFile struct {
	Scope    kernel.Scope
	FileName string
	Path     string
	Body     kernel.Untrusted[kernel.Markdown]
	Flags    []scan.Flag
}

// Problem describes something in the store Mixtape could not read as intended.
type Problem struct {
	Path    string
	Message string
}

// StoreCatalog holds everything the hub read from git at one snapshot in time.
type StoreCatalog struct {
	Skills          []Skill
	Instructions    []InstructionFile
	Memory          []MemoryPage
	Hooks           []HookDef
	Placements      Placements
	MCPServers      []LocalServer
	MCPGateway      []GatewayServer
	MCPGatewayMode  GatewayMode
	Workspaces      []agents.WorkspaceView
	Routines        []routines.RoutineView
	PlacementsError *string
	Problems        []Problem
}

// Sort puts every catalog list into deterministic display order.
func (c *StoreCatalog) Sort() {
	slices.SortFunc(c.Skills, func(a, b Skill) int {
		if r := cmp.Compare(a.Home.Rank(), b.Home.Rank()); r != 0 {
			return r
		}
		return cmp.Compare(string(a.Name), string(b.Name))
	})
	slices.SortFunc(c.Instructions, func(a, b InstructionFile) int {
		if s := a.Scope.Compare(b.Scope); s != 0 {
			return s
		}
		return cmp.Compare(a.FileName, b.FileName)
	})
	slices.SortFunc(c.Memory, func(a, b MemoryPage) int {
		return cmp.Compare(a.Name, b.Name)
	})
	slices.SortFunc(c.Hooks, func(a, b HookDef) int {
		if s := a.Scope.Compare(b.Scope); s != 0 {
			return s
		}
		return cmp.Compare(string(a.Name), string(b.Name))
	})
	slices.SortFunc(c.MCPServers, func(a, b LocalServer) int {
		return cmp.Compare(string(a.Name), string(b.Name))
	})
	for i := range c.Workspaces {
		c.Workspaces[i].Sort()
	}
	slices.SortFunc(c.Workspaces, func(a, b agents.WorkspaceView) int {
		return cmp.Compare(string(a.Config.Slug), string(b.Config.Slug))
	})
	slices.SortFunc(c.Routines, func(a, b routines.RoutineView) int {
		return cmp.Compare(string(a.Config.Slug), string(b.Config.Slug))
	})
	slices.SortFunc(c.Problems, func(a, b Problem) int {
		return cmp.Compare(a.Path, b.Path)
	})
}
