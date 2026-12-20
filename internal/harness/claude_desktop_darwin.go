//go:build darwin

package harness

// ClaudeDesktopDir is Claude Desktop's config directory relative to $HOME on macOS.
const ClaudeDesktopDir = "Library/Application Support/Claude"

// ClaudeDesktopMCPConfig is Claude Desktop's MCP config file relative to $HOME on macOS.
const ClaudeDesktopMCPConfig = "Library/Application Support/Claude/claude_desktop_config.json"
