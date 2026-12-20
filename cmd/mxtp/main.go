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
	"path/filepath"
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

func dispatchArgv(argv0 string, args []string) (routeKind, []string) {
	if filepath.Base(argv0) == "mixtape-hub" {
		return routeHub, args
	}
	return dispatch(args)
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return runArgv(ctx, "mxtp", args, stdin, stdout, stderr)
}

func runArgv(ctx context.Context, argv0 string, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	kind, sub := dispatchArgv(argv0, args)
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
	argv0 := "mxtp"
	if len(os.Args) > 0 {
		argv0 = os.Args[0]
	}
	code := runArgv(ctx, argv0, os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
