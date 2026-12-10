//! mxtp's built-in `mixtape` skill: written read-only beside the sources, linked into
//! every present agent, left out when the owner has their own `mixtape` skill or turned it
//! off in `placements.toml`, and an idle pass writes nothing (decision 0042).

use std::fs;
use std::os::unix::fs::PermissionsExt as _;

use crate::common::{Key, World, exists, link, snapshot};
use mixtape_client::{builtin, builtin_dream};

#[test]
fn a_paired_machine_gets_the_mixtape_skill_and_an_idle_pass_writes_nothing() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let h = w.home().to_path_buf();
    let pass = w.apply(1, &key);
    assert!(!pass.failed, "{:?}", pass.problems);

    let folder = builtin::folder(&w.paths.builtin_skills);
    let file = folder.join("SKILL.md");
    assert_eq!(fs::read_to_string(&file).unwrap(), builtin::SKILL_MD);
    assert_eq!(
        fs::metadata(&file).unwrap().permissions().mode() & 0o777,
        0o444
    );
    for dir in [".claude/skills", ".agents/skills"] {
        assert_eq!(link(&h.join(dir).join("mixtape")), folder, "{dir}");
        assert_eq!(
            link(&h.join(dir).join("dream")),
            builtin_dream::skill_folder(&w.paths.builtin_skills),
            "{dir}"
        );
    }
    assert!(
        !builtin_dream::enabled(Some(&w.copy("knowledge"))),
        "scheduled dreaming remains off on a fresh repo without mixtape/dream.toml"
    );
    // Mixtape's own skill, so neither "from the store" nor "outside" on the hub's rows.
    for row in &pass.report.harnesses {
        assert_eq!(row.skills_outside, 0, "{:?}", row.kind);
    }

    let before = snapshot(&h);
    let again = w.apply(1, &key);
    assert!(again.lines.is_empty(), "{:?}", again.lines);
    assert_eq!(snapshot(&h), before, "an idle run writes nothing");
}

#[test]
fn the_owners_own_mixtape_skill_wins() {
    let key = Key::new(1, "Laptop");
    let mut w = World::with(
        &key,
        &[(
            "skills/mixtape/SKILL.md",
            "---\nname: mixtape\n---\nMine.\n",
        )],
    );
    let h = w.home().to_path_buf();
    w.apply(1, &key);
    assert_eq!(
        link(&h.join(".claude/skills/mixtape")),
        w.copy("knowledge/skills/mixtape")
    );
    assert!(
        !exists(&builtin::folder(&w.paths.builtin_skills)),
        "nothing written for a skill the owner has"
    );
}

#[test]
fn switched_off_for_every_agent_in_placements_it_is_not_linked() {
    let key = Key::new(1, "Laptop");
    let off = "[global.mixtape]\noff = [\"claude-code\", \"codex\"]\n";
    let mut w = World::with(&key, &[("mixtape/placements.toml", off)]);
    let h = w.home().to_path_buf();
    let pass = w.apply(1, &key);
    assert!(!pass.failed, "{:?}", pass.problems);
    for dir in [".claude/skills", ".agents/skills", ".codex/skills"] {
        assert!(!exists(&h.join(dir).join("mixtape")), "{dir}");
    }
    assert_eq!(
        link(&h.join(".claude/skills/alpha")),
        w.copy("knowledge/skills/alpha"),
        "the placements file was read, not refused"
    );
}
