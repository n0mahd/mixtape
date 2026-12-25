package agents

import (
	"context"
	"errors"
	"testing"

	coreagents "github.com/n0mahd/mixtape/internal/core/agents"
)

func TestDotProviderNoPullNoPush(t *testing.T) {
	t.Parallel()

	p := NewDotProvider()
	if p.Kind() != coreagents.ProviderDot {
		t.Fatalf("Kind() = %q, want %q", p.Kind(), coreagents.ProviderDot)
	}
	caps := p.Capabilities()
	if caps.CanPull || caps.CanPush {
		t.Fatalf("DotProvider Capabilities = %+v, want CanPull=false CanPush=false", caps)
	}

	cfg := coreagents.WorkspaceConfig{
		Slug:     "dot-main",
		Provider: coreagents.ProviderDot,
		Mode:     coreagents.SyncModeBackup,
	}
	if _, err := p.Fetch(context.Background(), cfg, nil); !errors.Is(err, ErrPullUnsupported) {
		t.Fatalf("DotProvider.Fetch err = %v, want ErrPullUnsupported", err)
	}
	if err := p.Push(context.Background(), cfg, nil, nil); !errors.Is(err, ErrPushUnsupported) {
		t.Fatalf("DotProvider.Push err = %v, want ErrPushUnsupported", err)
	}

	rp := NewRemoteProvider(coreagents.ProviderDot)
	rCaps := rp.Capabilities()
	if rCaps.CanPull || rCaps.CanPush {
		t.Fatalf("RemoteProvider(dot) Capabilities = %+v, want CanPull=false CanPush=false", rCaps)
	}
	if _, err := rp.Discover(context.Background(), cfg, nil); !errors.Is(err, ErrPullUnsupported) {
		t.Fatalf("RemoteProvider(dot).Discover err = %v, want ErrPullUnsupported", err)
	}
	if _, err := rp.Fetch(context.Background(), cfg, nil); !errors.Is(err, ErrPullUnsupported) {
		t.Fatalf("RemoteProvider(dot).Fetch err = %v, want ErrPullUnsupported", err)
	}
	if err := rp.Push(context.Background(), cfg, nil, nil); !errors.Is(err, ErrPushUnsupported) {
		t.Fatalf("RemoteProvider(dot).Push err = %v, want ErrPushUnsupported", err)
	}
	if _, err := ResolveNativeSkillsRelDir(coreagents.ProviderDot, ""); err == nil {
		t.Fatal("ResolveNativeSkillsRelDir(dot) succeeded, want error")
	}
}
