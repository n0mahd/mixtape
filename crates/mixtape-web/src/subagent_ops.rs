//! Subagent definitions in the store (`<knowledge>/agents/<name>.md`, decision 0028): new,
//! save, delete, bring in from an agent's own folder (as Bring into Mixtape does for skills)
//! and leave outside. Each function checks the owner's input and returns the change for
//! [`crate::change::commit_change`]; none takes axum or `AppState` types. The apply step
//! runs under the git lock and checks again what it depends on, so a change made
//! meanwhile refuses rather than being lost.
//!
//! Bringing one in copies it byte for byte. mxtp then replaces the original with Mixtape's
//! link on each machine only where the file holds exactly those bytes; anything else stays
//! and is reported, so nothing is lost.

use std::path::{Path, PathBuf};

use mixtape_core::catalog::PLACEMENTS_FILE;
use mixtape_core::catalog::edit::RepoKind;
use mixtape_core::kernel::Slug;
use mixtape_fs::library;
use mixtape_fs::subagents::{self, OutsideAgent, State};

use crate::change::{Apply, RepoChange, rewrite_placements};

/// A change to commit: the repos it touches and its apply step.
pub(crate) type Planned = (Vec<RepoChange>, Apply);

fn change(knowledge: &Path, rel: &str, message: String) -> Vec<RepoChange> {
    vec![RepoChange {
        kind: RepoKind::Knowledge,
        root: knowledge.to_path_buf(),
        paths: vec![PathBuf::from(rel)],
        message,
    }]
}

fn write(root: &Path, rel: &str, text: &str) -> Result<(), String> {
    library::write_file(root, rel, text.as_bytes()).map_err(|e| format!("{e}."))
}

/// A new subagent `name` with a one-line `description` and a starting prompt. Refused when
/// the store has anything at `agents/<name>.md`.
pub(crate) fn plan_create(
    knowledge: &Path,
    name: &Slug,
    description: &str,
) -> Result<Planned, String> {
    let description = crate::skill_ops::check_description(description)?;
    let text = subagents::template(name.as_str(), &description);
    subagents::check(name.as_str(), &text)?;
    if subagents::exists(knowledge, name) {
        return Err(format!(
            "Mixtape has a subagent called {name} already; pick another name."
        ));
    }
    let (root, slug, rel) = (knowledge.to_path_buf(), name.clone(), subagents::rel(name));
    let apply: Apply = Box::new(move || {
        if subagents::exists(&root, &slug) {
            return Err(format!(
                "A subagent called {slug} appeared meanwhile; pick another name."
            ));
        }
        write(&root, &subagents::rel(&slug), &text)
    });
    Ok((
        change(
            knowledge,
            &rel,
            format!("Create subagent {name} in Mixtape"),
        ),
        apply,
    ))
}

/// The editor's text for `name`, which it loaded with fingerprint `base`
/// (`mixtape_fs::edit::content_hash` of the text). The text must pass
/// [`subagents::check`]; Windows line ends are made plain.
pub(crate) fn plan_save(
    knowledge: &Path,
    name: &Slug,
    text: &str,
    base: &str,
) -> Result<Planned, String> {
    let text = text.replace("\r\n", "\n");
    subagents::check(name.as_str(), &text)?;
    crate::change::no_secret(&subagents::rel(name), &text)?;
    subagents::read(knowledge, name).map_err(|why| format!("agents/{name}.md: {why}."))?;
    let (root, slug, base) = (knowledge.to_path_buf(), name.clone(), base.to_owned());
    let apply: Apply = Box::new(move || {
        let now =
            subagents::read(&root, &slug).map_err(|why| format!("agents/{slug}.md: {why}."))?;
        if mixtape_fs::edit::content_hash(&now) != base {
            return Err(format!(
                "agents/{slug}.md changed since you opened it. Copy what you need and reload."
            ));
        }
        write(&root, &subagents::rel(&slug), &text)
    });
    Ok((
        change(
            knowledge,
            &subagents::rel(name),
            format!("Edit subagent {name} in Mixtape"),
        ),
        apply,
    ))
}

/// Deletes `agents/<name>.md`. mxtp removes its link on each machine with the next
/// update. A link at that name is refused (never followed).
pub(crate) fn plan_delete(knowledge: &Path, name: &Slug) -> Result<Planned, String> {
    let rel = subagents::rel(name);
    if !std::fs::symlink_metadata(knowledge.join(&rel)).is_ok_and(|m| m.is_file()) {
        return Err(format!("agents/{name}.md isn't a file in Mixtape."));
    }
    let (root, rel2) = (knowledge.to_path_buf(), rel.clone());
    let apply: Apply =
        Box::new(move || library::remove_file(&root, &rel2).map_err(|e| format!("{e}.")));
    Ok((
        change(
            knowledge,
            &rel,
            format!("Delete subagent {name} in Mixtape"),
        ),
        apply,
    ))
}

/// Brings `item` (found again in a fresh [`subagents::outside`] scan) into the store, byte
/// for byte. `take_theirs`: replace Mixtape's copy of that name, after comparing. None when
/// Mixtape holds it already, so nothing changes.
pub(crate) fn plan_bring_in(
    knowledge: &Path,
    item: &OutsideAgent,
    take_theirs: bool,
) -> Result<Option<Planned>, String> {
    if item.kept {
        return Err("You chose to leave it outside Mixtape.".to_owned());
    }
    match (&item.state, take_theirs) {
        (State::Blocked(why), _) => return Err(format!("{why}; Mixtape doesn't bring it in.")),
        (State::Same, _) => return Ok(None),
        (State::Differs, false) => {
            return Err(format!(
                "Mixtape has another {}. Compare them, then keep Mixtape's or take this machine's.",
                item.name
            ));
        }
        (State::New, true) => {
            return Err(format!("Mixtape has no {} to replace.", item.name));
        }
        (State::New, false) | (State::Differs, true) => {}
    }
    let name =
        Slug::new(&item.name).map_err(|_| "Its name isn't lowercase-with-hyphens.".to_owned())?;
    let text = subagents::outside_text(item)?;
    let rel = subagents::rel(&name);
    crate::change::no_secret(&rel, &text)?;
    let (root, slug, shown) = (knowledge.to_path_buf(), name.clone(), item.shown.clone());
    let apply: Apply = Box::new(move || {
        // What the scan saw is still so: free for a new one, a different copy to replace.
        let here = subagents::exists(&root, &slug);
        if here != take_theirs {
            return Err(format!(
                "agents/{slug}.md changed since the page was opened. Reload and try again."
            ));
        }
        if take_theirs {
            subagents::read(&root, &slug).map_err(|why| format!("agents/{slug}.md: {why}."))?;
        }
        write(&root, &subagents::rel(&slug), &text)
    });
    let message = if take_theirs {
        format!("Take {shown}'s copy of subagent {name} into Mixtape")
    } else {
        format!("Bring subagent {name} into Mixtape from {shown}")
    };
    Ok(Some((change(knowledge, &rel, message), apply)))
}

/// "Leave it outside": records `item`'s key in `[keep]` of `mixtape/placements.toml`, so it
/// isn't offered again.
pub(crate) fn plan_keep(knowledge: &Path, item: &OutsideAgent) -> Planned {
    plan_keep_key(knowledge, &item.key, &item.shown)
}

/// "Leave it outside" by explicit keep key (local `subagent:~/...` or machine-qualified
/// remote `subagent:<machine>:~/...`).
pub(crate) fn plan_keep_key(knowledge: &Path, key: &str, label: &str) -> Planned {
    let key = key.to_owned();
    let root = knowledge.to_path_buf();
    let apply: Apply = Box::new(move || {
        rewrite_placements(&root, |p| {
            p.keep.items.insert(key);
            Ok(())
        })
    });
    (
        change(
            knowledge,
            PLACEMENTS_FILE,
            format!("Leave {label} outside Mixtape"),
        ),
        apply,
    )
}

/// Brings a batch of new subagents `(slug, canonical_text, origin_label)` into the store in
/// a single atomic Knowledge commit, refusing secrets, invalid frontmatter, duplicates, or
/// concurrent collisions. Returns `Ok(None)` when `entries` is empty.
pub(crate) fn plan_bring_batch(
    knowledge: &Path,
    entries: Vec<(Slug, String, String)>,
) -> Result<Option<Planned>, String> {
    if entries.is_empty() {
        return Ok(None);
    }
    let mut seen = std::collections::BTreeSet::new();
    let mut paths = Vec::with_capacity(entries.len());
    let mut checked = Vec::with_capacity(entries.len());
    for (slug, text, origin) in entries {
        if !seen.insert(slug.clone()) {
            continue;
        }
        let text = text.replace("\r\n", "\n");
        subagents::check(slug.as_str(), &text)?;
        let rel = subagents::rel(&slug);
        crate::change::no_secret(&rel, &text)?;
        if subagents::exists(knowledge, &slug) {
            return Err(format!(
                "Mixtape has a subagent called {slug} already; reload and try again."
            ));
        }
        paths.push(PathBuf::from(&rel));
        checked.push((slug, rel, text, origin));
    }
    if checked.is_empty() {
        return Ok(None);
    }
    let message = if checked.len() == 1 {
        let (slug, _, _, origin) = &checked[0];
        format!("Bring subagent {slug} into Mixtape from {origin}")
    } else {
        format!("Bring {} subagents into Mixtape", checked.len())
    };
    let root = knowledge.to_path_buf();
    let apply: Apply = Box::new(move || {
        for (slug, _, _, _) in &checked {
            if subagents::exists(&root, slug) {
                return Err(format!(
                    "agents/{slug}.md appeared meanwhile; reload and try again."
                ));
            }
        }
        for (_, rel, text, _) in &checked {
            write(&root, rel, text)?;
        }
        Ok(())
    });
    Ok(Some((
        vec![RepoChange {
            kind: RepoKind::Knowledge,
            root: knowledge.to_path_buf(),
            paths,
            message,
        }],
        apply,
    )))
}

#[cfg(test)]
mod tests {
    use std::fs;

    use mixtape_core::catalog::Keep;

    use super::*;
    use crate::change::ChangeError;
    use crate::test_repo::{commit_plan as commit, git, repo};

    fn slug(s: &str) -> Slug {
        Slug::new(s).unwrap()
    }

    const REVIEWER: &str = "---\nname: reviewer\ndescription: Reviews diffs\n---\nReview.\n";

    #[test]
    fn create_edit_and_delete_are_one_commit_each() {
        let r = repo(&[]);
        let k = r.path();
        commit(plan_create(k, &slug("helper"), "Helps with \"things\"")).unwrap();
        let text = subagents::read(k, &slug("helper")).unwrap();
        assert_eq!(
            subagents::check("helper", &text).unwrap().description,
            "Helps with \"things\""
        );
        assert!(git(k, &["log", "-1", "--format=%B"]).contains("Mixtape-Change: hub"));
        assert!(
            plan_create(k, &slug("helper"), "again")
                .err()
                .unwrap()
                .contains("already")
        );

        let base = mixtape_fs::edit::content_hash(&text);
        let edited = "---\r\nname: helper\r\ndescription: d\r\n---\r\nNew.\r\n";
        commit(plan_save(k, &slug("helper"), edited, &base)).unwrap();
        assert_eq!(
            subagents::read(k, &slug("helper")).unwrap(),
            "---\nname: helper\ndescription: d\n---\nNew.\n"
        );
        // The first base is stale now.
        let stale = commit(plan_save(k, &slug("helper"), edited, &base));
        assert!(
            matches!(&stale, Err(ChangeError::Refused(m)) if m.contains("changed since you opened it")),
            "{stale:?}"
        );

        commit(plan_delete(k, &slug("helper"))).unwrap();
        assert!(!k.join("agents/helper.md").exists());
        assert_eq!(git(k, &["status", "--porcelain"]), "");
        assert!(plan_delete(k, &slug("helper")).is_err());
    }

    #[test]
    fn a_secret_in_a_subagent_or_a_new_description_is_refused() {
        let r = repo(&[("agents/reviewer.md", REVIEWER)]);
        let k = r.path();
        let base = mixtape_fs::edit::content_hash(REVIEWER);
        // Built here, so no key-shaped literal sits in the source.
        let key = format!("{}{}", "sk_live_", "Q7xK2mP9vR4tY8wZ3nB6cF1h");
        let keyed = format!("{REVIEWER}Use {key} to call the API.\n");
        let refused = plan_save(k, &slug("reviewer"), &keyed, &base)
            .err()
            .unwrap();
        assert!(
            refused.contains("Line 6 of agents/reviewer.md"),
            "{refused}"
        );
        assert!(!refused.contains(&key), "{refused}");
        let refused = plan_create(k, &slug("helper"), &format!("Calls with {key}"))
            .err()
            .unwrap();
        assert!(refused.contains("looks like a key"), "{refused}");
        assert_eq!(subagents::read(k, &slug("reviewer")).unwrap(), REVIEWER);
        assert!(!k.join("agents/helper.md").exists());
    }

    #[test]
    fn a_bad_header_a_dirty_file_or_a_link_is_refused() {
        let r = repo(&[("agents/reviewer.md", REVIEWER), ("secret.md", REVIEWER)]);
        let k = r.path();
        let base = mixtape_fs::edit::content_hash(REVIEWER);
        for (text, says) in [
            ("no header\n", "frontmatter block"),
            (
                "---\nname: other\ndescription: d\n---\n",
                "frontmatter name (other) must match its file name (reviewer.md)",
            ),
            (
                "---\nname: reviewer\ndescription: [x\n---\n",
                "isn't valid YAML",
            ),
        ] {
            let e = plan_save(k, &slug("reviewer"), text, &base).err().unwrap();
            assert!(e.contains(says), "{text:?}: {e}");
        }

        fs::write(
            k.join("agents/reviewer.md"),
            "---\nname: reviewer\ndescription: by hand\n---\n",
        )
        .unwrap();
        let now = mixtape_fs::edit::content_hash(
            &fs::read_to_string(k.join("agents/reviewer.md")).unwrap(),
        );
        let dirty = commit(plan_save(k, &slug("reviewer"), REVIEWER, &now));
        assert!(
            matches!(&dirty, Err(ChangeError::Refused(m)) if m.contains("uncommitted")),
            "{dirty:?}"
        );
        git(k, &["checkout", "--", "."]);

        fs::remove_file(k.join("agents/reviewer.md")).unwrap();
        std::os::unix::fs::symlink("../secret.md", k.join("agents/reviewer.md")).unwrap();
        let linked = plan_save(k, &slug("reviewer"), REVIEWER, &base)
            .err()
            .unwrap();
        assert!(linked.contains("link"), "{linked}");
        assert!(
            plan_delete(k, &slug("reviewer")).is_err(),
            "a link is never removed through"
        );
        assert_eq!(fs::read_to_string(k.join("secret.md")).unwrap(), REVIEWER);
    }

    /// A home with Claude Code's agents folder beside the knowledge repo.
    fn outside(k: &Path, home: &Path, files: &[(&str, &str)]) -> Vec<OutsideAgent> {
        let dir = home.join(".claude/agents");
        fs::create_dir_all(&dir).unwrap();
        for (f, t) in files {
            fs::write(dir.join(f), t).unwrap();
        }
        let (placements, _) = library::read_placements(k).unwrap();
        subagents::outside(home, k, &placements.keep)
    }

    #[test]
    fn bringing_in_copies_skips_identical_and_compares_a_clash() {
        let r = repo(&[("agents/reviewer.md", REVIEWER)]);
        let k = r.path();
        let home = tempfile::tempdir().unwrap();
        let theirs = "---\nname: reviewer\ndescription: Mine\n---\nMy way.\n";
        let planner = "---\nname: planner\ndescription: Plans\n---\nPlan.\n";
        let found = outside(
            k,
            home.path(),
            &[("reviewer.md", theirs), ("planner.md", planner)],
        );
        let by = |n: &str| found.iter().find(|o| o.name == n).unwrap();

        commit(plan_bring_in(k, by("planner"), false).map(Option::unwrap)).unwrap();
        assert_eq!(
            fs::read_to_string(k.join("agents/planner.md")).unwrap(),
            planner
        );
        assert!(
            last(k).starts_with(
                "Bring subagent planner into Mixtape from ~/.claude/agents/planner.md"
            )
        );

        let clash = plan_bring_in(k, by("reviewer"), false).err().unwrap();
        assert!(clash.contains("Compare them"), "{clash}");
        commit(plan_bring_in(k, by("reviewer"), true).map(Option::unwrap)).unwrap();
        assert_eq!(
            fs::read_to_string(k.join("agents/reviewer.md")).unwrap(),
            theirs
        );

        // Now both are exact copies: nothing to bring in.
        let again = outside(k, home.path(), &[]);
        assert!(again.iter().all(|o| o.state == State::Same), "{again:?}");
        assert!(plan_bring_in(k, &again[0], false).unwrap().is_none());
    }

    fn last(k: &Path) -> String {
        git(k, &["log", "-1", "--format=%s"])
    }

    #[test]
    fn a_blocked_file_is_refused_and_leave_outside_is_recorded() {
        let r = repo(&[]);
        let k = r.path();
        let home = tempfile::tempdir().unwrap();
        let found = outside(
            k,
            home.path(),
            &[
                ("odd.md", "---\nname: other\ndescription: d\n---\n"),
                ("keep-me.md", "---\nname: keep-me\ndescription: d\n---\n"),
            ],
        );
        let odd = found.iter().find(|o| o.name == "odd").unwrap();
        let e = plan_bring_in(k, odd, false).err().unwrap();
        assert!(e.contains("doesn't bring it in"), "{e}");

        let item = found.iter().find(|o| o.name == "keep-me").unwrap();
        commit(Ok(plan_keep(k, item))).unwrap();
        let (placements, _) = library::read_placements(k).unwrap();
        assert!(placements.keep.items.contains(&Keep::key(
            mixtape_core::catalog::KeepKind::Subagent,
            "~/.claude/agents/keep-me.md"
        )));
        let again = outside(k, home.path(), &[]);
        let kept = again.iter().find(|o| o.name == "keep-me").unwrap();
        assert!(kept.kept);
        assert!(plan_bring_in(k, kept, false).is_err());
    }
}
