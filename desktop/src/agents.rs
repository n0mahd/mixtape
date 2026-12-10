//! Which agents are set up for this login, by the marker paths Mixtape's own harness table
//! names (`mixtape_harness::layouts`), used as a fallback when `mxtp` isn't installed yet.

use std::path::Path;

pub use mixtape_core::status::DetectedAgent as Agent;

/// Every harness whose marker exists under `home`, agents first, in Mixtape's order.
#[must_use]
pub fn detect(home: &Path) -> Vec<Agent> {
    let mut found: Vec<Agent> = mixtape_harness::layouts()
        .iter()
        .filter(|l| home.join(l.marker).exists())
        .map(|l| Agent {
            id: l.kind.id().to_owned(),
            name: l.kind.display_name().to_owned(),
            marker: l.marker.to_owned(),
            host: l.kind.is_host(),
        })
        .collect();
    found.sort_by_key(|a| a.host);
    found
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn finds_agents_by_their_folders() {
        let home = tempfile::tempdir().unwrap();
        assert_eq!(detect(home.path()), Vec::<Agent>::new());
        std::fs::create_dir_all(home.path().join(".claude")).unwrap();
        std::fs::create_dir_all(home.path().join(".codex")).unwrap();
        std::fs::create_dir_all(home.path().join(".config/opencode")).unwrap();
        let found = detect(home.path());
        let ids: Vec<_> = found.iter().map(|a| a.id.as_str()).collect();
        assert_eq!(ids, ["claude-code", "codex", "open-code"]);
        let names: Vec<_> = found.iter().map(|a| a.name.as_str()).collect();
        assert_eq!(names, ["Claude Code", "Codex", "OpenCode"]);
    }

    #[test]
    fn a_shared_parent_folder_is_not_enough() {
        let home = tempfile::tempdir().unwrap();
        // Pi's marker is `~/.pi/agent`; `~/.pi` alone could be anything.
        std::fs::create_dir_all(home.path().join(".pi")).unwrap();
        assert!(detect(home.path()).iter().all(|a| a.id != "pi"));
        std::fs::create_dir_all(home.path().join(".pi/agent")).unwrap();
        assert!(detect(home.path()).iter().any(|a| a.id == "pi"));
    }
}
