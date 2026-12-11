//! Claude Code's notes Mixtape lacks go back to the hub as proposals, once per content,
//! through the outbox; a run with nothing new writes nothing and sends nothing (decision
//! 0042). Notes Mixtape has, notes the owner left outside, Mixtape's own link and notes
//! holding a key stay here.

use std::fs;
use std::path::PathBuf;

use crate::common::{Key, World, write};
use mixtape_client::{memory_return, outbox};
use mixtape_core::proposal::Kind;
use mixtape_harness::claude_project_memory;

const HELD: &str = "---\nname: deploys\n---\nDeploys run from CI.\n";

/// A machine with a checkout of `shop` and update 1 applied, whose knowledge holds one of
/// shop's notes. Returns the world and Claude Code's memory folder for shop.
fn world(key: &Key) -> (World, PathBuf) {
    let mut w = World::with(key, &[("memory/projects/shop/deploys.md", HELD)]);
    let shop = w.checkout("shop", "shop", &[("AGENTS.md", "# Shop\n")]);
    w.apply(1, key);
    let memory = claude_project_memory(w.home(), &shop);
    (w, memory)
}

fn ledger(w: &World) -> PathBuf {
    w.paths.state.with_file_name(memory_return::LEDGER)
}

fn queue(w: &World) -> memory_return::Returned {
    memory_return::queue_new(&w.paths, &w.config, &w.state, 100)
}

#[test]
fn a_new_note_is_queued_once_and_an_idle_run_writes_and_sends_nothing() {
    let key = Key::new(1, "Laptop");
    let (w, memory) = world(&key);
    write(&memory.join("deploys.md"), HELD);
    write(&memory.join("staging.md"), "Staging resets nightly.\n");

    let first = queue(&w);
    assert_eq!(first.queued, ["shop/staging.md"], "Mixtape has deploys.md");
    assert!(first.held.is_empty(), "{:?}", first.held);
    let queued = outbox::list(&w.paths.outbox);
    assert_eq!(queued.len(), 1);
    let p = &queued[0].proposal;
    assert_eq!((p.kind, p.name.as_str()), (Kind::Note, "staging"));
    assert_eq!(
        p.project.as_ref().map(mixtape_core::kernel::Slug::as_str),
        Some("shop")
    );
    assert!(p.found.ends_with("/memory/staging.md"), "{}", p.found);
    let mode =
        std::os::unix::fs::PermissionsExt::mode(&fs::metadata(ledger(&w)).unwrap().permissions());
    assert_eq!(mode & 0o777, 0o600);

    // The hub took it: the outbox is empty again, as after a flush.
    outbox::remove(&w.paths.outbox, &p.key);
    let written = fs::metadata(ledger(&w)).unwrap().modified().unwrap();
    std::thread::sleep(std::time::Duration::from_millis(20));

    let idle = queue(&w);
    assert_eq!(idle, memory_return::Returned::default());
    assert!(
        outbox::list(&w.paths.outbox).is_empty(),
        "nothing to send, so a flush sends nothing"
    );
    assert_eq!(
        fs::metadata(ledger(&w)).unwrap().modified().unwrap(),
        written,
        "an idle run writes nothing"
    );

    // Edited on this machine: a new key, proposed afresh.
    write(&memory.join("staging.md"), "Staging resets at noon.\n");
    let edited = queue(&w);
    assert_eq!(edited.queued, ["shop/staging.md"]);
    let again = outbox::list(&w.paths.outbox);
    assert_eq!(again.len(), 1);
    assert_ne!(again[0].proposal.key, p.key);
}

#[test]
fn a_note_with_a_key_stays_here_and_is_said_once() {
    let key = Key::new(1, "Laptop");
    let (w, memory) = world(&key);
    write(
        &memory.join("deploy-keys.md"),
        "Deploy with\nOPENAI_API_KEY=sk-proj-0123456789abcdefABCDEF0123456789abcdefABCD\n",
    );
    let first = queue(&w);
    assert!(first.queued.is_empty(), "{:?}", first.queued);
    assert_eq!(first.held.len(), 1);
    assert!(
        first.held[0].contains("looks like it holds a key (line 2)"),
        "{:?}",
        first.held
    );
    assert!(!first.held[0].contains("sk-proj"));
    assert!(outbox::list(&w.paths.outbox).is_empty(), "never sent");
    assert_eq!(queue(&w), memory_return::Returned::default(), "said once");
}

#[test]
fn notes_left_outside_and_linked_folders_stay_here() {
    let key = Key::new(1, "Laptop");
    let (mut w, memory) = world(&key);
    write(&memory.join("kept.md"), "The owner left this outside.\n");
    let found = memory_return::found(&w.paths, &w.config, &w.state);
    assert_eq!(found.len(), 1, "offered until the owner leaves it outside");
    let shown = mixtape_client::display(w.home(), &memory.join("kept.md"));
    // Hub-local unqualified keep must NOT hide a remote machine's note.
    w.change_knowledge(&[(
        "mixtape/placements.toml",
        Some(&format!("[keep]\nitems = [\"memory:{shown}\"]\n")),
    )]);
    w.apply(2, &key);
    assert_eq!(
        memory_return::found(&w.paths, &w.config, &w.state).len(),
        1,
        "hub-local unqualified keep never hides a remote machine's note"
    );
    // Machine-qualified keep hides this machine's note.
    let machine_lower = w.config.machine.to_ascii_lowercase();
    w.change_knowledge(&[(
        "mixtape/placements.toml",
        Some(&format!(
            "[keep]\nitems = [\"memory:{machine_lower}:{shown}\"]\n"
        )),
    )]);
    w.apply(3, &key);
    assert_eq!(queue(&w), memory_return::Returned::default());

    // Mixtape's link: the notes are Mixtape's already.
    fs::remove_dir_all(&memory).unwrap();
    let elsewhere = w.home().join("elsewhere");
    write(&elsewhere.join("other.md"), "Written through a link.\n");
    std::os::unix::fs::symlink(&elsewhere, &memory).unwrap();
    assert_eq!(queue(&w), memory_return::Returned::default());
    assert!(outbox::list(&w.paths.outbox).is_empty(), "nothing sent");
}

#[test]
fn before_the_first_update_nothing_is_looked_at() {
    let key = Key::new(1, "Laptop");
    let mut w = World::new(&key);
    let shop = w.checkout("shop", "shop", &[("AGENTS.md", "# Shop\n")]);
    write(
        &claude_project_memory(w.home(), &shop).join("a.md"),
        "A note.\n",
    );
    assert_eq!(queue(&w), memory_return::Returned::default());
    assert!(!ledger(&w).exists());
}
