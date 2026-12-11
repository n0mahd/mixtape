//! The Catalog context: skills, instruction files, memory, hooks and MCP servers as they
//! sit in git.

pub mod definition;
pub mod edit;
mod frontmatter;
mod hook;
pub mod hook_command;
pub mod mcp;
pub mod mcp_gateway;
mod memory;
pub mod placement;
pub mod secret;
mod skill;

pub use definition::{DefKind, Definition};
pub use frontmatter::{Frontmatter, FrontmatterError, split_frontmatter};
pub use hook::{HookDef, HookEvent, HookManifest};
pub use mcp::{LocalServer, MCP_FILE};
pub use mcp_gateway::GatewayServer;
pub use memory::{MemoryFrontmatter, MemoryKind, MemoryMetadata, MemoryPage};
pub use placement::{
    ClaudeAgentsMd, InstructionSettings, Keep, KeepKind, MachineMode, PLACEMENTS_FILE, Placement,
    Placements, UpdatesConfig, validate_machine_name,
};
pub use skill::{
    OpenClawMetadata, OpenClawRequires, Skill, SkillFrontmatter, SkillHome, SkillMetadata,
    valid_https_url,
};

use crate::kernel::Scope;
use crate::untrusted::{Markdown, Untrusted};

/// An instruction file (`AGENTS.md`, `CLAUDE.md`) for every agent or for one project.
#[derive(Clone, Debug)]
pub struct InstructionFile {
    pub scope: Scope,
    /// The file name, such as `AGENTS.md`.
    pub file_name: String,
    /// Where it lives, for display (home shown as `~`).
    pub path: String,
    pub body: Untrusted<Markdown>,
    /// What the content scanner found in it.
    pub flags: Vec<crate::scan::Flag>,
}

/// Something in the store Mixtape could not read as intended. Shown, never hidden.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Problem {
    pub path: String,
    pub message: String,
}

/// Everything the hub read from git, at one moment.
#[derive(Clone, Debug, Default)]
pub struct Catalog {
    pub skills: Vec<Skill>,
    pub instructions: Vec<InstructionFile>,
    pub memory: Vec<MemoryPage>,
    pub hooks: Vec<HookDef>,
    /// `mixtape/placements.toml` as read (defaults when it is missing or invalid; an
    /// invalid file is also a problem, and nothing writes placements until it is fixed).
    pub placements: Placements,
    /// The valid local servers in `mcp.toml`; invalid ones are problems.
    pub mcp_servers: Vec<LocalServer>,
    /// Hub and remote servers in `mcp.toml`, reached through the hub's gateway.
    pub mcp_gateway: Vec<GatewayServer>,
    /// How `mxtp` wires gateway servers into each harness (`per-server` or `unified`).
    pub mcp_gateway_mode: mcp::GatewayMode,
    /// Why `placements` is the default although the file is there: it is invalid (or
    /// can't be read). Pages turn the switches off until it is fixed.
    pub placements_error: Option<String>,
    pub problems: Vec<Problem>,
}

impl Catalog {
    /// Puts every list in a stable display order.
    pub fn sort(&mut self) {
        self.skills
            .sort_by(|a, b| (a.home.rank(), &a.name).cmp(&(b.home.rank(), &b.name)));
        self.instructions
            .sort_by(|a, b| (&a.scope, &a.file_name).cmp(&(&b.scope, &b.file_name)));
        self.memory.sort_by(|a, b| a.name.cmp(&b.name));
        self.hooks
            .sort_by(|a, b| (&a.scope, &a.name).cmp(&(&b.scope, &b.name)));
        self.mcp_servers.sort_by(|a, b| a.name.cmp(&b.name));
        self.problems.sort_by(|a, b| a.path.cmp(&b.path));
    }
}
