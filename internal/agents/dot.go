package agents

import (
	"context"
	"errors"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
	"github.com/n0mahd/mixtape/internal/core/kernel"
)

// ErrPullUnsupported reports that an agent provider does not support Hub- or
// client-initiated pulls (for example OpenAI Dot, which pushes backups over MCP).
var ErrPullUnsupported = errors.New("agent provider does not support remote or local pulls")

// DotProvider represents OpenAI Dot's MCP-push backup model. Because Dot is
// cloud-coordinated without a local workspace directory or external pull API,
// both CanPull and CanPush are false: Dot calls Mixtape's `backup_agent_workspace`
// MCP tool over OAuth 2.1 (`/mcp`) or local stdio (`mxtp mcp-stdio`).
type DotProvider struct{}

// NewDotProvider returns a DotProvider adapter.
func NewDotProvider() *DotProvider {
	return &DotProvider{}
}

// Kind implements coreagents.Provider.
func (p *DotProvider) Kind() coreagents.ProviderKind {
	return coreagents.ProviderDot
}

// Capabilities implements coreagents.Provider.
func (p *DotProvider) Capabilities() coreagents.ProviderCapabilities {
	return coreagents.ProviderCapabilities{CanPull: false, CanPush: false}
}

// Fetch implements coreagents.Provider and always refuses pulls for Dot.
func (p *DotProvider) Fetch(_ context.Context, _ coreagents.WorkspaceConfig, _ *kernel.SecretString) (coreagents.RemoteSnapshot, error) {
	return coreagents.RemoteSnapshot{}, ErrPullUnsupported
}

// Push implements coreagents.Provider and always refuses hub-initiated pushes for Dot.
func (p *DotProvider) Push(_ context.Context, _ coreagents.WorkspaceConfig, _ *kernel.SecretString, _ []coreagents.RemoteFile) error {
	return ErrPushUnsupported
}
