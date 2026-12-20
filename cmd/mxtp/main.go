// Command mxtp is the single Mixtape CLI binary for client sync, daemon,
// SSE wake listener, stdio-to-HTTP MCP proxy, Local Mixtape UI, relay, and
// the full Mixtape Hub server + admin commands.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/n0mahd/mixtape/internal/client"
	"github.com/n0mahd/mixtape/internal/hub"
)

type routeKind uint8

const (
	routeClient routeKind = iota
	routeHub
	routeRelay
)

func dispatch(args []string) (routeKind, []string) {
	if len(args) > 0 {
		switch args[0] {
		case "hub":
			return routeHub, args[1:]
		case "relay":
			return routeRelay, args[1:]
		}
	}
	return routeClient, args
}

func currentVersion() string {
	if client.Version != "" {
		return client.Version
	}
	return client.DefaultVersion
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	kind, sub := dispatch(args)
	switch kind {
	case routeHub:
		return hub.RunCLI(ctx, sub, stdin, stdout, stderr, hub.CLIOptions{
			Version: currentVersion(),
		})
	case routeRelay:
		if err := client.RunRelayCLI(ctx, sub, stdout); err != nil {
			if _, wErr := fmt.Fprintf(stderr, "mxtp relay: %v\n", err); wErr != nil {
				_ = wErr
			}
			return 1
		}
		return 0
	case routeClient:
		return client.RunCLI(ctx, sub, stdin, stdout, stderr)
	default:
		return client.RunCLI(ctx, sub, stdin, stdout, stderr)
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
