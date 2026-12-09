//! Machine-only overrides (Local Mixtape): a skill or hook turned off on this machine stays
//! out of what mixtaped installs here, comes back when turned on again, and is reported.

use std::fs;

use crate::common::{Key, World, exists};
use mixtape_client::overrides;
use mixtape_core::distribution::Overrides;

#[test]
fn a_skill_and_a_hook_off_here_stay_off_until_turned_on() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let h = w.home().to_path_buf();
    w.apply(1, &key);
    assert!(exists(&h.join(".claude/skills/alpha")));
    // Mixtape removes a settings file that held only its own hooks, so a missing one is empty.
    let settings = || fs::read_to_string(h.join(".claude/settings.json")).unwrap_or_default();
    assert!(settings().contains("# mixtape:guard"));

    let off = Overrides {
        skills_off: vec!["alpha".into()],
        hooks_off: vec!["guard".into()],
    };
    overrides::save(&w.paths.overrides, &off).unwrap();
    let mode = fs::metadata(&w.paths.overrides).unwrap();
    assert_eq!(
        std::os::unix::fs::PermissionsExt::mode(&mode.permissions()) & 0o777,
        0o600
    );
    let pass = w.apply(1, &key);
    assert!(!exists(&h.join(".claude/skills/alpha")), "{:?}", pass.lines);
    assert!(!exists(&h.join(".agents/skills/alpha")));
    assert!(exists(&h.join(".claude/skills/gamma")), "other skills stay");
    assert!(
        !settings().contains("# mixtape:guard"),
        "the hook is gone here"
    );
    assert_eq!(pass.report.overrides, off, "the hub hears what is off here");

    overrides::save(&w.paths.overrides, &Overrides::default()).unwrap();
    assert!(!w.paths.overrides.exists(), "nothing off: no file");
    let pass = w.apply(1, &key);
    assert!(exists(&h.join(".claude/skills/alpha")));
    assert!(settings().contains("# mixtape:guard"));
    assert!(pass.report.overrides.is_empty());
}

#[test]
fn a_broken_overrides_file_turns_nothing_off_and_says_so() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    fs::create_dir_all(w.paths.overrides.parent().unwrap()).unwrap();
    fs::write(&w.paths.overrides, "skills_off = [unquoted]\n").unwrap();
    let pass = w.apply(1, &key);
    assert!(exists(&w.home().join(".claude/skills/alpha")));
    assert!(
        pass.problems
            .iter()
            .any(|p| p.contains("overrides.toml isn't valid")),
        "{:?}",
        pass.problems
    );
}
