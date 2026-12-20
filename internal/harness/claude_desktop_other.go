//go:build !darwin

package harness

// ClaudeDesktopDir is Claude Desktop's config directory relative to $HOME on non-macOS systems.
const ClaudeDesktopDir = ".config/Claude"

// ClaudeDesktopMCPConfig is Claude Desktop's MCP config file relative to $HOME on non-macOS systems.
const ClaudeDesktopMCPConfig = ".config/Claude/claude_desktop_config.json"
