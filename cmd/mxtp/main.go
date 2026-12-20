// Command mxtp is the single Mixtape CLI binary for client sync, daemon,
// SSE wake listener, stdio-to-HTTP MCP proxy, Local Mixtape UI, relay, and
// Hub admin commands.
package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/n0mahd/mixtape/internal/client"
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

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	kind, sub := dispatch(args)
	switch kind {
	case routeHub:
		if len(sub) > 0 && (sub[0] == "-h" || sub[0] == "--help" || sub[0] == "help") {
			if _, wErr := fmt.Fprintln(stdout, "usage: mxtp hub [serve|init|setup|pair-local|pair-code|token|keystore]\n\nGo Hub server coming in Stage 3B."); wErr != nil {
				_ = wErr
			}
			return 0
		}
		if _, wErr := fmt.Fprintln(stderr, "mxtp hub: Go Hub server coming in Stage 3B (use the existing mixtape-hub binary until internal/web lands)"); wErr != nil {
			_ = wErr
		}
		return 1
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
