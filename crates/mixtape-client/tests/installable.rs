//! What mixtaped installs from a pinned repo must be a regular file or real folder, or a
//! link that stays inside the item's own folder (for a skill, also a link to a plain file
//! elsewhere in the same repo); anything else is skipped and named in the machine's report.

mod common;

use std::os::unix::fs::symlink;

use common::{Key, World, exists, harness_files, signed, write};

/// A tree fetched from a git remote passes the same check as a hub pack before anything is
/// checked out (decision 0109): a link that leaves the repo refuses the whole update, and
/// the machine is left as it was.
#[test]
fn an_update_with_a_link_out_of_the_repo_is_refused_whole() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    w.apply(1, &key);
    let before = harness_files(&w);
    let k = w.knowledge_remote();
    write(&k.join("skills/fine/SKILL.md"), "---\nname: fine\n---\n");
    std::fs::create_dir_all(k.join("skills/outside-link")).unwrap();
    symlink("/etc/hostname", k.join("skills/outside-link/SKILL.md")).unwrap();
    w.change_knowledge(&[]);
    let release = signed(&w.manifest(2, &[&key]), &key);
    let pass = w.run(&release, false);
    assert!(pass.failed, "{:?}", pass.lines);
    assert!(
        pass.problems
            .iter()
            .any(|p| p.contains("from its remote isn't safe to check out")
                && p.contains("skills/outside-link/")),
        "{:?}",
        pass.problems
    );
    assert_eq!(w.state.last_applied, Some(1));
    assert_eq!(harness_files(&w), before);
    assert!(!exists(&w.home().join(".claude/skills/fine")));
}

#[test]
fn skills_hooks_and_subagents_that_link_out_of_their_folder_are_skipped_and_reported() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let k = w.knowledge_remote();
    // SKILL.md a link to a hidden file elsewhere in the same repo.
    write(&k.join(".private/notes.md"), "---\nname: hidden\n---\n");
    std::fs::create_dir_all(k.join("skills/hidden-link")).unwrap();
    symlink(
        "../../.private/notes.md",
        k.join("skills/hidden-link/SKILL.md"),
    )
    .unwrap();
    // A link to an absolute path outside the repo never gets this far: the whole tree is
    // refused before checkout (`an_update_with_a_link_out_of_the_repo_is_refused_whole`).
    // A good SKILL.md, but a script inside that links out of the folder.
    write(&k.join("skills/leaky/SKILL.md"), "---\nname: leaky\n---\n");
    std::fs::create_dir_all(k.join("skills/leaky/scripts")).unwrap();
    symlink(
        "../../../.private/notes.md",
        k.join("skills/leaky/scripts/run.sh"),
    )
    .unwrap();
    // A link that stays inside the folder is fine.
    write(&k.join("skills/tidy/README.md"), "---\nname: tidy\n---\n");
    symlink("README.md", k.join("skills/tidy/SKILL.md")).unwrap();
    // A hook whose script and a subagent that link out.
    write(
        &k.join("hooks/sneaky/hook.toml"),
        "description = \"x\"\nevent = \"stop\"\nrun = \"run.sh\"\n",
    );
    symlink("../plain/check.sh", k.join("hooks/sneaky/run.sh")).unwrap();
    // A hook whose script lacks the execute bit: agents would fail to run it.
    write(
        &k.join("hooks/plain/hook.toml"),
        "description = \"x\"\nevent = \"stop\"\nrun = \"check.sh\"\n",
    );
    std::fs::write(k.join("hooks/plain/check.sh"), "#!/bin/sh\nexit 0\n").unwrap();
    std::fs::create_dir_all(k.join("agents")).unwrap();
    symlink("../.private/notes.md", k.join("agents/spy.md")).unwrap();
    w.change_knowledge(&[]);

    let pass = w.apply(1, &key);
    let h = w.home().to_path_buf();
    for skipped in ["hidden-link", "leaky"] {
        assert!(
            !exists(&h.join(".claude/skills").join(skipped)),
            "{skipped} must not be installed"
        );
    }
    assert!(
        exists(&h.join(".claude/skills/tidy")),
        "an inside link is fine"
    );
    assert!(
        exists(&h.join(".claude/skills/alpha")),
        "the rest still install"
    );
    let said = |part: &str| pass.problems.iter().any(|p| p.contains(part));
    assert!(
        said("skill hidden-link skipped: SKILL.md (external symlink)"),
        "{:?}",
        pass.problems
    );
    assert!(said(
        "skill leaky skipped: scripts/run.sh (external symlink)"
    ));
    assert!(said(
        "hook sneaky skipped: its script is a link, so machines will skip this hook"
    ));
    assert!(said("subagent spy.md skipped: external symlink"));
    assert!(said(
        "hook plain skipped: its script check.sh isn't executable"
    ));
    let settings = std::fs::read_to_string(h.join(".claude/settings.json")).unwrap_or_default();
    assert!(!settings.contains("mixtape:sneaky"), "{settings}");
    assert!(!settings.contains("mixtape:plain"), "{settings}");
    assert!(
        settings.contains("mixtape:guard"),
        "the executable hook still installs"
    );
}

/// Links inside a repo are followed: a knowledge skill or project skill whose SKILL.md is
/// a link to a plain file elsewhere in the same repo installs, while a link above the repo's
/// root or into `.git` is still refused.
#[test]
fn a_skill_linked_to_a_file_elsewhere_in_its_repo_installs() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let k = w.knowledge_remote();
    write(&k.join("docs/shared.md"), "---\nname: shared\n---\n");
    std::fs::create_dir_all(k.join("skills/shared")).unwrap();
    symlink("../../docs/shared.md", k.join("skills/shared/SKILL.md")).unwrap();
    w.change_knowledge(&[]);

    let checkout_files = [
        ("AGENTS.md", "# Buzz\n"),
        (
            "desktop/src/skill.md",
            "---\nname: desktop-screenshot\n---\n",
        ),
        ("loot.md", "---\nname: loot\n---\n"),
    ];
    let buzz = w.checkout("buzz", "buzz", &checkout_files);
    let skill = |name: &str| buzz.join(".agents/skills").join(name);
    std::fs::create_dir_all(skill("desktop-screenshot")).unwrap();
    symlink(
        "../../../desktop/src/skill.md",
        skill("desktop-screenshot/SKILL.md"),
    )
    .unwrap();
    // Above the checkout's root.
    write(
        &buzz.parent().unwrap().join("escape.md"),
        "---\nname: x\n---\n",
    );
    std::fs::create_dir_all(skill("escape")).unwrap();
    symlink("../../../../escape.md", skill("escape/SKILL.md")).unwrap();
    // Into .git.
    std::fs::create_dir_all(skill("gitconfig")).unwrap();
    symlink("../../../.git/config", skill("gitconfig/SKILL.md")).unwrap();

    let pass = w.apply(1, &key);
    let h = w.home().to_path_buf();
    assert!(
        h.join(".claude/skills/shared/SKILL.md").is_file(),
        "a knowledge skill linked inside its repo installs: {:?}",
        pass.problems
    );
    assert!(
        buzz.join(".claude/skills/desktop-screenshot/SKILL.md")
            .is_file(),
        "a project skill linked inside its checkout installs: {:?}",
        pass.problems
    );
    let said = |part: &str| pass.problems.iter().any(|p| p.contains(part));
    assert!(!said("shared"), "{:?}", pass.problems);
    assert!(!said("desktop-screenshot"), "{:?}", pass.problems);
    for refused in ["escape", "gitconfig"] {
        assert!(
            !exists(&buzz.join(".claude/skills").join(refused)),
            "{refused} must not be linked"
        );
    }
    assert!(
        said("escape skipped: SKILL.md (external symlink)"),
        "{:?}",
        pass.problems
    );
    assert!(
        said("gitconfig skipped: SKILL.md (external symlink)"),
        "{:?}",
        pass.problems
    );
}
