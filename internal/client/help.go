package client

import (
	"io"
	"slices"
	"strings"
)

// isHelpRequest reports whether args asks for usage help (`--help`, `-h`, or leading `help`)
// before any `--` end-of-flags delimiter, ignoring values consumed by known value flags.
func isHelpRequest(args []string) bool {
	if len(args) == 0 {
		return false
	}
	if args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		return true
	}
	for i := 0; i < len(args); i++ {
		w := args[i]
		if w == "--" {
			return false
		}
		if w == "-h" || w == "--help" {
			return true
		}
		if slices.Contains(adminValueFlags, w) || slices.Contains(boardValueFlags, w) || slices.Contains(cookiesValueFlags, w) {
			i++
		}
	}
	return false
}

// printNounHelp writes offline usage help for a known CLI noun without reading
// cli.toml, client.toml, or touching the network. Returns false for unknown nouns.
func printNounHelp(w io.Writer, noun string, rest []string) bool {
	switch noun {
	case "pair":
		writeLine(w, "usage: mxtp pair <hub-url> <code> [--machine NAME] [--adopt DIR]... [--memory-store DIR]")
	case "run":
		writeLine(w, "usage: mxtp run [--dry-run | --summary]")
	case "sync":
		writeLine(w, `usage:
  mxtp sync [--dry-run | --summary]
  mxtp sync status [--json]
  mxtp sync pause [--json]
  mxtp sync lock [--json]`)
	case "preview":
		writeLine(w, "usage: mxtp preview")
	case "daemon":
		writeLine(w, "usage: mxtp daemon")
	case "wake":
		writeLine(w, "usage: mxtp wake [--trigger=systemd|launchd|exec]")
	case "status":
		writeLine(w, "usage: mxtp status [--json]")
	case "mcp-stdio":
		writeLine(w, "usage: mxtp mcp-stdio [--server <name>]")
	case "mcp-proxy":
		writeLine(w, "usage: mxtp mcp-proxy [server|all]")
	case "sandbox-paths":
		writeLine(w, "usage: mxtp sandbox-paths")
	case "ui":
		writeLine(w, "usage: mxtp ui [--print]")
	case "t3-overlay":
		writeLine(w, t3OverlayUsage)
	case "herdr-overlay":
		writeLine(w, "usage: mxtp herdr-overlay [enable [--port N] | disable | status [--json]]")
	case "themes":
		writeLine(w, "usage: mxtp themes [status [--json] | apply <herdr-desktop|t3> [--mode auto|light|dark] [--install-only] | remove <herdr-desktop|t3>]")
	case "dream":
		writeLine(w, "usage: mxtp dream [status [--json] | configure ... | run [--light|--deep] [--agent A] [--dry-run] | maybe]")
	case "board":
		writeLine(w, BoardUsage)
	case "relay":
		writeLine(w, "usage: mxtp relay --domain <domain> --tokens <tokens.toml> [--bind 127.0.0.1:8443]")
	case "gateway":
		writeLine(w, "usage: mxtp gateway status")
	case "login", "auth":
		writeLine(w, "usage: mxtp login <hub-url> [token]")
	case "pair-code":
		writeLine(w, "usage: mxtp pair-code")
	case "machines":
		writeLine(w, "usage: mxtp machines [list | add <user@host> | track <name> | remove <name-or-id>]")
	case "cookies":
		printCookiesHelp(w, rest)
	case "skills":
		if firstHelpSubcommand(rest) == "propose" {
			writeLine(w, skillProposeUsage)
		} else {
			writeLine(w, "usage: mxtp skills list|show|add|edit|toggle|machines|scope|outside|import|propose|updates|remove [--json]")
		}
	case "instructions":
		if firstHelpSubcommand(rest) == "propose" {
			writeLine(w, instructionProposeUsage)
		} else {
			writeLine(w, "usage: mxtp instructions list|show|set|agents|claude-mode|outside|import|propose [--json]")
		}
	case "memory":
		if firstHelpSubcommand(rest) == "propose" {
			writeLine(w, memoryProposeUsage)
		} else {
			writeLine(w, "usage: mxtp memory list|show|set|outside|import|propose|remove [--json]")
		}
	case "hooks":
		if firstHelpSubcommand(rest) == "propose" {
			writeLine(w, hookProposeUsage)
		} else {
			writeLine(w, "usage: mxtp hooks list|show|enable|disable|remove|import|propose [--json]")
		}
	case "mcp":
		if firstHelpSubcommand(rest) == "propose" {
			writeLine(w, mcpProposeUsage)
		} else {
			writeLine(w, "usage: mxtp mcp list|remove|import|propose|activity|secrets list|set|remove [--json]")
		}
	case "subagents":
		if firstHelpSubcommand(rest) == "propose" {
			writeLine(w, subagentProposeUsage)
		} else {
			writeLine(w, "usage: mxtp subagents list|outside|import|propose [--json]")
		}
	case "artifacts":
		writeLine(w, "usage: mxtp artifacts publish|import|list|show|versions|promote|rollback|export|pull|comments|reply|share|shares|unshare|visibility|domains|delete|restore|nudge [--as-owner] [--json]")
	case "review":
		writeLine(w, "usage: mxtp review list|bring-in [--json]")
	case "proposals":
		writeLine(w, "usage: mxtp proposals list|approve|decline [--json]")
	case "projects":
		writeLine(w, "usage: mxtp projects [list] [--json]")
	case "settings":
		writeLine(w, "usage: mxtp settings show|set|artifacts on|off [--json]")
	case "agents":
		printAgentsHelp(w, rest)
	case "routines":
		printRoutinesHelp(w, rest)
	case "hub":
		writeLine(w, "usage: mxtp hub [serve|init|setup|pair-local|pair-code|token|keystore]")
	case "version":
		writeLine(w, "usage: mxtp version | --version | -V")
	default:
		return false
	}
	return true
}

func firstHelpSubcommand(args []string) string {
	if len(args) == 0 {
		return ""
	}
	if args[0] == "help" {
		if len(args) > 1 {
			return strings.TrimSpace(args[1])
		}
		return ""
	}
	if args[0] == "-h" || args[0] == "--help" {
		return ""
	}
	return strings.TrimSpace(args[0])
}

func printCookiesHelp(w io.Writer, args []string) {
	verb := firstHelpSubcommand(args)
	switch verb {
	case "launch":
		writeLine(w, `usage: mxtp cookies launch [--browser B] [--port N] [--url U] [--headless] [--no-sandbox] [--json]

Options:
  --browser B      Preferred Chromium sink browser (chrome, chromium, brave, edge, ardia)
  --port N         Loopback DevTools port (default: [cookies].cdp-port or 9223)
  --url U          Optional starting http:// or https:// URL
  --headless       Run headless (--headless=new --disable-gpu --disable-dev-shm-usage)
  --no-sandbox     Pass --no-sandbox (explicit opt-in for Linux containers only; never enabled by default)
  --json           Print launch metadata as JSON`)
	case "browser-mcp":
		writeLine(w, `usage: mxtp cookies browser-mcp [--cdp-port N] [--state-file PATH] [--listen ADDR] [--auth-token-file PATH] [--hub-host HOST]

Starts a pure-Go cookie-blind, zero-JS-execution MCP server over stdio (default) or HTTP (--listen).

Options:
  --cdp-port N           Loopback sink DevTools port (default: [cookies].cdp-port or 9223)
  --state-file PATH      Live cookies.json allowlist file (default: ~/.local/state/mixtape-client/cookies.json)
  --listen ADDR          Optional HTTP listen address (e.g. 127.0.0.1:9225; empty = stdio)
  --auth-token-file PATH 0600 regular file with Bearer token (required when --listen is non-loopback)
  --hub-host HOST        Mixtape Hub hostname to always block (default: derived from client.toml)`)
	default:
		writeLine(w, "usage: mxtp cookies enable|disable|status|doctor|sync|discover|launch|browser-mcp|list|revoke|off|revoke-all [--json]")
	}
}

func printRoutinesHelp(w io.Writer, args []string) {
	verb := firstHelpSubcommand(args)
	switch verb {
	case "sync":
		writeLine(w, "usage: mxtp routines sync [--t3-dir <dir>] [--dry-run] [--json]")
	case "list":
		writeLine(w, "usage: mxtp routines list [--scope <scope>] [--source <kind>] [--json]")
	case "show":
		writeLine(w, "usage: mxtp routines show <slug> [--agent <agent-slug>] [--json]")
	case "remove":
		writeLine(w, "usage: mxtp routines remove <slug> [--json]")
	default:
		writeLine(w, `usage: mxtp routines <command> [flags]

Commands:
  list [--scope <scope>] [--source <kind>] [--json]  List backed-up routines
  show <slug> [--agent <agent-slug>] [--json]        Inspect a routine and its prompt/gate
  sync [--t3-dir <dir>] [--dry-run] [--json]         Collect and sync local T3 scheduled tasks
  remove <slug> [--json]                             Remove a backed-up routine from the hub`)
	}
}
