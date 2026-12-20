package main

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/n0mahd/mixtape/internal/client"
)

func TestDispatchRouting(t *testing.T) {
	kind, sub := dispatch([]string{"status", "--json"})
	if kind != routeClient || len(sub) != 2 || sub[0] != "status" {
		t.Fatalf("unexpected client route: kind=%v sub=%v", kind, sub)
	}
	kind, sub = dispatch([]string{"hub", "serve"})
	if kind != routeHub || len(sub) != 1 || sub[0] != "serve" {
		t.Fatalf("unexpected hub route: kind=%v sub=%v", kind, sub)
	}
	kind, sub = dispatch([]string{"relay", "--domain", "hub.example.com"})
	if kind != routeRelay || len(sub) != 2 || sub[0] != "--domain" {
		t.Fatalf("unexpected relay route: kind=%v sub=%v", kind, sub)
	}
}

func TestVersionAndHubStub(t *testing.T) {
	orig := client.Version
	client.Version = "0.1.4"
	t.Cleanup(func() { client.Version = orig })

	for _, flag := range []string{"--version", "-V", "version"} {
		var out, errOut bytes.Buffer
		code := run(context.Background(), []string{flag}, strings.NewReader(""), &out, &errOut)
		if code != 0 || strings.TrimSpace(out.String()) != "mxtp 0.1.4" {
			t.Fatalf("flag %s: code=%d out=%q err=%q", flag, code, out.String(), errOut.String())
		}
	}

	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{"hub", "serve"}, strings.NewReader(""), &out, &errOut)
	if code == 0 || !strings.Contains(errOut.String(), "Stage 3B") {
		t.Fatalf("expected Stage 3B stub error for mxtp hub, got code=%d err=%q", code, errOut.String())
	}

	out.Reset()
	errOut.Reset()
	code = run(context.Background(), []string{"artifacts", "nudge"}, strings.NewReader(`{"tool_input":{"file_path":"/tmp/report.html"}}`), &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "Mixtape Artifacts is on") {
		t.Fatalf("expected artifacts nudge output, got code=%d out=%q", code, out.String())
	}
}
