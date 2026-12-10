export const COLORS = {
  tape: "#0A0A0C",
  ground: "#0F0E11",
  surface: "#18171D",
  surfaceHead: "#1F1E25",
  well: "#09080C",
  hair: "#2A282E",
  hairStrong: "#45424C",
  ink: "#EDEAE4",
  soft: "#CFCAD5",
  muted: "#A29DAA",
  cream: "#FFF4DC",
  problem: "#FF6B60",
  yellowOutline: "#FFD12E",
  red: "#FF4436",
  orange: "#FF8A1F",
  amber: "#FFB800",
  green: "#3DBE7A",
  cyan: "#3EC6E0",
} as const;

export const STRIPES = [
  COLORS.red,
  COLORS.orange,
  COLORS.amber,
  COLORS.green,
  COLORS.cyan,
] as const;

export const STRIPE_GRADIENT =
  "linear-gradient(90deg, #FF4436 0% 20%, #FF8A1F 20% 40%, #FFB800 40% 60%, #3DBE7A 60% 80%, #3EC6E0 80% 100%)";

export const CAPABILITIES = [
  { name: "Skills", file: "SKILL.md", color: COLORS.red },
  { name: "Instructions", file: "AGENTS.md", color: COLORS.orange },
  { name: "Memory", file: "memory/", color: COLORS.amber },
  { name: "Hooks", file: "hooks/", color: COLORS.green },
  { name: "MCP servers", file: "mcp.toml", color: COLORS.cyan },
] as const;

export const FONTS = {
  display: '"Alfa Slab One", Georgia, serif',
  ui: '"Inter", system-ui, sans-serif',
  mono: '"IBM Plex Mono", ui-monospace, monospace',
} as const;

export const HARDWARE_CARD: React.CSSProperties = {
  background: "linear-gradient(180deg, #1E1D24 0%, #15141A 100%)",
  border: `1px solid ${COLORS.hairStrong}`,
  borderRadius: 16,
  boxShadow:
    "inset 0 1px 0 rgba(255, 244, 220, 0.10), 0 16px 48px rgba(0, 0, 0, 0.58)",
};

export const HARDWARE_WELL: React.CSSProperties = {
  background: COLORS.well,
  border: `1px solid ${COLORS.hair}`,
  borderRadius: 10,
  boxShadow:
    "inset 0 2px 6px rgba(0, 0, 0, 0.78), 0 1px 0 rgba(255, 244, 220, 0.05)",
};

export const KEYCAP_STYLE: React.CSSProperties = {
  background: "linear-gradient(180deg, #2D2C36 0%, #1E1D25 100%)",
  border: "1px solid #3C3A48",
  borderRadius: 10,
  boxShadow:
    "inset 0 1px 0 rgba(255, 244, 220, 0.14), 0 3px 0 #0A0A0C, 0 6px 16px rgba(0,0,0,0.45)",
};
