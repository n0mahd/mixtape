//! Creating and editing a Global hook (`<knowledge>/hooks/<name>/`, decision 0011) from the
//! hub's editor. Each function checks the owner's input and returns the change for
//! [`crate::change::commit_change`] (its repos and its apply step); it takes no axum or
//! `AppState` types, so another front end can use it as it is. The apply step runs under
//! the git lock and checks again what it depends on (the folder is still free, or still
//! what the editor loaded), so a change made meanwhile refuses rather than being lost.
//!
//! A new or edited hook reaches machines only in a signed update, and the check before
//! sending (`review`, decision 0040) lists it with its script, since it reads hooks from
//! the commits the update pins: nothing here needs to tell it.

use std::path::{Path, PathBuf};

use mixtape_core::catalog::edit::RepoKind;
use mixtape_core::kernel::Slug;
use mixtape_fs::hook_files::{self, Fields, MANIFEST};
use mixtape_fs::library::{self, Tree, TreeFile};

use crate::change::{Apply, RepoChange};
use mixtape_core::catalog::secret::secret_line;

/// What the owner typed: the manifest's fields and the script's text.
#[derive(Clone, Debug)]
pub(crate) struct HookInput {
    pub fields: Fields,
    pub script: String,
}

/// The script with Windows line ends made plain, so `#!/bin/sh\r` still runs.
pub(crate) fn plain_script(text: &str) -> String {
    text.replace("\r\n", "\n")
}

/// The script secret detector (`mixtape_core::catalog::secret::secret_line`, the one Bring
/// in uses) over both files: secrets never go in git. `Err` names the file and line
/// without repeating it.
pub(crate) fn secret_check(manifest: &str, script: &str) -> Result<(), String> {
    for (what, text) in [("script", script), ("hook.toml", manifest)] {
        if let Some(line) = secret_line(text) {
            return Err(format!(
                "Line {line} of the {what} looks like a key, token or password; secrets never go in git. Read it from an environment variable instead, such as \"$MY_TOKEN\"."
            ));
        }
    }
    Ok(())
}

/// Why [`checked`] refused a hook: the sentence for the owner, and whether it was a secret
/// (the MCP server's use log records that reason apart from the others).
#[derive(Debug)]
pub(crate) struct Refused {
    pub secret: bool,
    pub message: String,
}

impl From<Refused> for String {
    fn from(r: Refused) -> Self {
        r.message
    }
}

/// Checks the input and returns the manifest text and script to write. Every front end
/// (the hub's editor, the CLI and the built-in MCP server) checks a hook here, so they
/// refuse the same things.
pub(crate) fn checked(input: &HookInput) -> Result<(String, String), Refused> {
    let invalid = |message| Refused {
        secret: false,
        message,
    };
    let manifest = hook_files::manifest_text(&input.fields).map_err(invalid)?;
    let script = plain_script(&input.script);
    hook_files::check_script(&script).map_err(invalid)?;
    secret_check(&manifest, &script).map_err(|message| Refused {
        secret: true,
        message,
    })?;
    Ok((manifest, script))
}

fn change(knowledge: &Path, name: &Slug, message: String) -> Vec<RepoChange> {
    vec![RepoChange {
        kind: RepoKind::Knowledge,
        root: knowledge.to_path_buf(),
        paths: vec![PathBuf::from(hook_files::folder_rel(name))],
        message,
    }]
}

/// A new hook `name`: its `hook.toml` and an executable script, as one new folder.
/// Refused when the name is taken by anything in `hooks/` (a folder, file or link).
pub(crate) fn plan_create(
    knowledge: &Path,
    name: &Slug,
    input: &HookInput,
) -> Result<(Vec<RepoChange>, Apply), String> {
    let (manifest, script) = checked(input)?;
    let rel = hook_files::folder_rel(name);
    let taken = |root: &Path, rel: &str| std::fs::symlink_metadata(root.join(rel)).is_ok();
    if taken(knowledge, &rel) {
        return Err(format!(
            "Mixtape has a hook called {name} already; pick another name."
        ));
    }
    let run = input.fields.run.clone();
    let root = knowledge.to_path_buf();
    let name_text = name.to_string();
    let apply: Apply = Box::new(move || {
        if taken(&root, &rel) {
            return Err(format!(
                "A hook called {name_text} appeared meanwhile; pick another name."
            ));
        }
        let file = |rel: &str, text: String, executable: bool| TreeFile {
            rel: PathBuf::from(rel),
            bytes: text.into_bytes(),
            executable,
        };
        let tree = Tree {
            files: vec![file(MANIFEST, manifest, false), file(&run, script, true)],
            skipped: Vec::new(),
        };
        library::write_tree(&root, &rel, &tree).map_err(|e| format!("{e}."))
    });
    Ok((
        change(knowledge, name, format!("Create hook {name} in Mixtape")),
        apply,
    ))
}

/// New text for hook `name` as the editor loaded it (`base`, [`hook_files::Loaded::base`]).
/// The script keeps the name its manifest gives it and stays executable; `replaces` is
/// carried from the manifest on disk, never from the form. Refused when the hook holds a
/// link or changed since it was loaded.
pub(crate) fn plan_edit(
    knowledge: &Path,
    name: &Slug,
    input: &HookInput,
    base: &str,
) -> Result<(Vec<RepoChange>, Apply), String> {
    let loaded = hook_files::read(knowledge, name)?;
    let fields = Fields {
        run: loaded.manifest.run.clone(),
        replaces: loaded.manifest.replaces.clone(),
        machines: loaded.manifest.machines.clone(),
        ..input.fields.clone()
    };
    let input = HookInput {
        fields,
        script: input.script.clone(),
    };
    let (manifest, script) = checked(&input)?;
    let root = knowledge.to_path_buf();
    let slug = name.clone();
    let base = base.to_owned();
    let apply: Apply = Box::new(move || {
        let now = hook_files::read(&root, &slug)?;
        if now.base != base || now.manifest.run != input.fields.run {
            return Err(format!(
                "hooks/{slug} changed since you opened it. Copy what you need and reload."
            ));
        }
        let dir = hook_files::folder_rel(&slug);
        let fail = |e: library::LibraryError| format!("{e}.");
        library::write_file(&root, &format!("{dir}/{MANIFEST}"), manifest.as_bytes())
            .map_err(fail)?;
        library::write_file_mode(
            &root,
            &format!("{dir}/{}", input.fields.run),
            script.as_bytes(),
            true,
        )
        .map_err(fail)
    });
    Ok((
        change(knowledge, name, format!("Edit hook {name} in Mixtape")),
        apply,
    ))
}

/// Pauses or enables hook `name` in `scope` (`"global"` or a registered project slug) by
/// updating only `enabled` in its `hook.toml` and leaving its script untouched.
///
/// Refuses symlinks (in the hooks folder, hook folder, or inside it), invalid manifests,
/// and unknown scopes. When the hook is already in the requested state, `apply` writes
/// nothing so [`mixtape_fs::change::run_with`] returns `Outcome::Unchanged`.
pub(crate) fn plan_set_enabled(
    sources: &mixtape_fs::Sources,
    scope: &str,
    name: &str,
    enabled: bool,
) -> Result<(Vec<RepoChange>, Apply), String> {
    let slug = Slug::new(name).map_err(|_| "That isn't a hook Mixtape knows.".to_owned())?;
    if scope == "global" && sources.projects.iter().any(|p| p.name.as_str() == scope) {
        return Err(
            "A project is named global, so Mixtape can't tell which hook this is; edit it by hand."
                .to_owned(),
        );
    }
    let verb = if enabled { "Enable" } else { "Pause" };
    let (kind, root, hooks_dir, message) = if scope == "global" {
        (
            RepoKind::Knowledge,
            sources.knowledge.clone(),
            hook_files::DIR,
            format!("{verb} hook {slug} in Mixtape"),
        )
    } else {
        let project = sources
            .projects
            .iter()
            .find(|p| p.name.as_str() == scope)
            .ok_or_else(|| "That isn't a project Mixtape knows.".to_owned())?;
        (
            RepoKind::Project(project.name.clone()),
            project.root.clone(),
            hook_files::PROJECT_DIR,
            format!("{verb} hook {slug} in {} in Mixtape", project.name),
        )
    };
    let loaded = hook_files::read_in(&root, hooks_dir, &slug)?;
    let fields = Fields {
        enabled,
        ..Fields::of(&loaded.manifest)
    };
    let manifest = hook_files::manifest_text(&fields)?;
    secret_check(&manifest, "")?;

    let rel_dir = hook_files::folder_rel_in(hooks_dir, &slug);
    let manifest_rel = format!("{rel_dir}/{MANIFEST}");
    let repos = vec![RepoChange {
        kind,
        root: root.clone(),
        paths: vec![PathBuf::from(&manifest_rel)],
        message,
    }];
    let apply: Apply = Box::new(move || {
        let now = hook_files::read_in(&root, hooks_dir, &slug)?;
        if now.manifest.enabled == enabled {
            return Ok(());
        }
        let fields = Fields {
            enabled,
            ..Fields::of(&now.manifest)
        };
        let manifest = hook_files::manifest_text(&fields)?;
        secret_check(&manifest, "")?;
        library::write_file(&root, &manifest_rel, manifest.as_bytes()).map_err(|e| format!("{e}."))
    });
    Ok((repos, apply))
}

#[cfg(test)]
mod tests {
    use std::fs;
    use std::sync::Mutex;

    use mixtape_core::catalog::HookEvent;
    use mixtape_core::kernel::HarnessKind;

    use super::*;
    use crate::change::{ChangeError, Outcome};
    use crate::test_repo::{git, repo};

    fn input(script: &str) -> HookInput {
        HookInput {
            fields: Fields {
                description: "Keep worktrees out".to_owned(),
                event: HookEvent::PreToolUse,
                matcher: Some("Bash".to_owned()),
                run: "run.sh".to_owned(),
                timeout: Some(10),
                harnesses: Some(vec![HarnessKind::ClaudeCode]),
                replaces: None,
                machines: None,
                enabled: true,
            },
            script: script.to_owned(),
        }
    }

    fn commit(plan: Result<(Vec<RepoChange>, Apply), String>) -> Result<Outcome, ChangeError> {
        let (repos, apply) = plan.map_err(ChangeError::Refused)?;
        mixtape_fs::change::run(&Mutex::new(()), false, &repos, apply).map_err(ChangeError::Refused)
    }

    fn guard() -> Slug {
        Slug::new("guard").unwrap()
    }

    #[test]
    fn a_new_hook_is_one_commit_with_an_executable_script() {
        let r = repo(&[]);
        let k = r.path();
        let got = commit(plan_create(k, &guard(), &input("#!/bin/sh\r\nexit 0\r\n"))).unwrap();
        assert!(matches!(got, Outcome::Committed { .. }), "{got:?}");
        assert_eq!(
            git(k, &["ls-files", "-s", "hooks/guard"])
                .lines()
                .map(|l| &l[..6])
                .collect::<Vec<_>>(),
            ["100644", "100755"],
            "hook.toml, then run.sh executable"
        );
        assert_eq!(
            fs::read_to_string(k.join("hooks/guard/run.sh")).unwrap(),
            "#!/bin/sh\nexit 0\n"
        );
        let message = git(k, &["log", "-1", "--format=%B"]);
        assert!(
            message.starts_with("Create hook guard in Mixtape")
                && message.contains("Mixtape-Change: hub"),
            "{message}"
        );
        // The manifest is what mxtp and the catalog read.
        let back: mixtape_core::catalog::HookManifest =
            toml::from_str(&fs::read_to_string(k.join("hooks/guard/hook.toml")).unwrap()).unwrap();
        assert_eq!(back.matcher.as_deref(), Some("Bash"));

        let again = plan_create(k, &guard(), &input("#!/bin/sh\n"))
            .err()
            .unwrap();
        assert!(again.contains("already"), "{again}");
    }

    /// An update pinning the knowledge repo's HEAD, as the hub builds one.
    fn update_at(k: &Path, number: u64) -> mixtape_core::release::Manifest {
        let rev = |what: &str| git(k, &["rev-parse", what]).trim().to_owned();
        serde_json::from_value(serde_json::json!({
            "format": 1, "number": number, "created": 0, "hub": "https://hub.test",
            "sources": [{
                "id": { "kind": "knowledge" }, "remote": "unused",
                "commit": rev("HEAD"), "tree": rev("HEAD^{tree}"),
            }],
            "owner_keys": [],
        }))
        .unwrap()
    }

    #[test]
    fn the_check_before_sending_lists_a_new_or_edited_hook_with_its_script() {
        let r = repo(&[]);
        let k = r.path();
        let sources = mixtape_fs::Sources {
            home: k.to_path_buf(),
            knowledge: k.to_path_buf(),
            public_skills: None,
            projects: Vec::new(),
        };
        let first = update_at(k, 1);
        commit(plan_create(k, &guard(), &input("#!/bin/sh\necho guard\n"))).unwrap();
        let second = update_at(k, 2);
        let review = crate::review::review(&sources, Some(&first), &second);
        assert!(review.needs_look());
        let [hook] = &review.hooks[..] else {
            panic!("{:?}", review.hooks)
        };
        assert!(
            hook.new && !hook.not_runnable && hook.link.is_empty(),
            "{hook:?}"
        );
        assert!(
            hook.files.iter().any(|f| f.text.contains("echo guard")),
            "{hook:?}"
        );

        let base = hook_files::read(k, &guard()).unwrap().base;
        commit(plan_edit(
            k,
            &guard(),
            &input("#!/bin/sh\necho changed\n"),
            &base,
        ))
        .unwrap();
        let review = crate::review::review(&sources, Some(&second), &update_at(k, 3));
        let [hook] = &review.hooks[..] else {
            panic!("{:?}", review.hooks)
        };
        assert!(!hook.new, "{hook:?}");
        assert!(
            hook.diff.iter().any(|l| l.text.contains("echo changed")),
            "{hook:?}"
        );
    }

    #[test]
    fn bad_input_and_secrets_are_refused_before_anything_is_written() {
        let r = repo(&[]);
        let k = r.path();
        for (script, says) in [
            ("exit 0\n", "#! line"),
            (
                "#!/bin/sh\ncurl -H \"Authorization: Bearer abc123def\" x\n",
                "secret",
            ),
            ("#!/bin/sh\nAPI_KEY=abc123 notify.sh\n", "secret"),
        ] {
            let e = plan_create(k, &guard(), &input(script)).err().unwrap();
            assert!(e.contains(says), "{script:?}: {e}");
        }
        assert!(!k.join("hooks").exists());
        assert!(secret_check("", "#!/bin/sh\nTOKEN=\"$MY_TOKEN\" notify.sh\n").is_ok());
        assert!(secret_check("", "#!/bin/sh\necho keep worktrees out\n").is_ok());
        let e = secret_check(
            "description = \"ghp_0123456789abcdefABCDEF0123456789abcd\"\n",
            "#!/bin/sh\n",
        )
        .unwrap_err();
        assert!(e.contains("Line 1 of the hook.toml"), "{e}");
    }

    #[test]
    fn an_edit_keeps_replaces_and_refuses_a_change_made_meanwhile() {
        let r = repo(&[
            (
                "hooks/guard/hook.toml",
                "description = \"d\"\nevent = \"pre-tool-use\"\nrun = \"check.sh\"\nreplaces = \"python3 x.py\"\n",
            ),
            ("hooks/guard/check.sh", "#!/bin/sh\nexit 1\n"),
        ]);
        let k = r.path();
        let base = hook_files::read(k, &guard()).unwrap().base;
        // The form can't rename the script or drop `replaces`.
        let mut edit = input("#!/bin/sh\nexit 0\n");
        edit.fields.run = "other.sh".to_owned();
        commit(plan_edit(k, &guard(), &edit, &base)).unwrap();
        let loaded = hook_files::read(k, &guard()).unwrap();
        assert_eq!(loaded.manifest.run, "check.sh");
        assert_eq!(loaded.manifest.replaces.as_deref(), Some("python3 x.py"));
        assert_eq!(loaded.script, "#!/bin/sh\nexit 0\n");
        assert!(loaded.executable, "an edit makes the script executable");
        assert!(git(k, &["ls-files", "-s", "hooks/guard/check.sh"]).starts_with("100755"));

        // The old base no longer matches.
        let stale = commit(plan_edit(k, &guard(), &input("#!/bin/sh\n"), &base));
        assert!(
            matches!(&stale, Err(ChangeError::Refused(m)) if m.contains("changed since you opened it")),
            "{stale:?}"
        );
    }

    #[test]
    fn a_dirty_or_linked_hook_is_refused() {
        let r = repo(&[
            (
                "hooks/guard/hook.toml",
                "description = \"d\"\nevent = \"stop\"\nrun = \"run.sh\"\n",
            ),
            ("hooks/guard/run.sh", "#!/bin/sh\n"),
        ]);
        let k = r.path();
        let base = hook_files::read(k, &guard()).unwrap().base;
        fs::write(k.join("hooks/guard/run.sh"), "#!/bin/sh\necho by hand\n").unwrap();
        let mut stop = input("#!/bin/sh\n");
        stop.fields.matcher = None;
        stop.fields.event = HookEvent::Stop;
        let dirty = commit(plan_edit(k, &guard(), &stop, &base));
        assert!(
            matches!(&dirty, Err(ChangeError::Refused(m)) if m.contains("uncommitted")),
            "{dirty:?}"
        );
        assert_eq!(
            fs::read_to_string(k.join("hooks/guard/run.sh")).unwrap(),
            "#!/bin/sh\necho by hand\n"
        );
        git(k, &["checkout", "--", "."]);
        std::os::unix::fs::symlink("/etc/hostname", k.join("hooks/guard/helper.sh")).unwrap();
        let linked = plan_edit(k, &guard(), &stop, &base).err().unwrap();
        assert!(linked.contains("helper.sh is a link"), "{linked}");
    }

    #[test]
    fn pause_and_enable_preserve_manifest_and_script_and_show_in_review() {
        let r = repo(&[
            (
                "hooks/guard/hook.toml",
                "description = \"Keep worktrees out\"\nevent = \"pre-tool-use\"\nmatcher = \"Bash\"\nrun = \"check.sh\"\ntimeout = 10\nharnesses = [\"claude-code\"]\nreplaces = \"python3 x.py\"\nmachines = [\"laptop\"]\n",
            ),
            ("hooks/guard/check.sh", "#!/bin/sh\necho keep\n"),
        ]);
        let k = r.path();
        let sources = mixtape_fs::Sources {
            home: k.to_path_buf(),
            knowledge: k.to_path_buf(),
            public_skills: None,
            projects: Vec::new(),
        };
        let u1 = update_at(k, 1);

        // Pausing writes enabled = false, leaves script untouched, and commits cleanly.
        let paused = commit(plan_set_enabled(&sources, "global", "guard", false)).unwrap();
        assert!(matches!(paused, Outcome::Committed { .. }), "{paused:?}");
        assert!(git(k, &["log", "-1", "--format=%s"]).starts_with("Pause hook guard in Mixtape"));
        let toml = fs::read_to_string(k.join("hooks/guard/hook.toml")).unwrap();
        assert!(toml.contains("enabled = false\n"), "{toml}");
        let loaded = hook_files::read(k, &guard()).unwrap();
        assert!(!loaded.manifest.enabled);
        assert_eq!(loaded.manifest.description, "Keep worktrees out");
        assert_eq!(loaded.manifest.matcher.as_deref(), Some("Bash"));
        assert_eq!(loaded.manifest.run, "check.sh");
        assert_eq!(loaded.manifest.timeout, Some(10));
        assert_eq!(
            loaded.manifest.harnesses,
            Some(vec![HarnessKind::ClaudeCode])
        );
        assert_eq!(loaded.manifest.replaces.as_deref(), Some("python3 x.py"));
        assert_eq!(loaded.manifest.machines, Some(vec!["laptop".to_owned()]));
        assert_eq!(loaded.script, "#!/bin/sh\necho keep\n");

        // Pausing again is Unchanged (no extra commit).
        let again = commit(plan_set_enabled(&sources, "global", "guard", false)).unwrap();
        assert_eq!(again, Outcome::Unchanged);

        // Pausing shows in review.
        let u2 = update_at(k, 2);
        let rev_pause = crate::review::review(&sources, Some(&u1), &u2);
        assert!(rev_pause.needs_look());
        assert_eq!(rev_pause.hooks.len(), 1);
        assert!(
            rev_pause.hooks[0]
                .diff
                .iter()
                .any(|l| l.text.contains("+enabled = false")),
            "{:?}",
            rev_pause.hooks[0].diff
        );

        // Re-enabling removes `enabled = false`, shows in review (never bypasses review!).
        let enabled = commit(plan_set_enabled(&sources, "global", "guard", true)).unwrap();
        assert!(matches!(enabled, Outcome::Committed { .. }), "{enabled:?}");
        assert!(git(k, &["log", "-1", "--format=%s"]).starts_with("Enable hook guard in Mixtape"));
        let toml = fs::read_to_string(k.join("hooks/guard/hook.toml")).unwrap();
        assert!(!toml.contains("enabled"), "{toml}");
        assert!(hook_files::read(k, &guard()).unwrap().manifest.enabled);

        let u3 = update_at(k, 3);
        let rev_enable = crate::review::review(&sources, Some(&u2), &u3);
        assert!(rev_enable.needs_look());
        assert_eq!(rev_enable.hooks.len(), 1);
        assert!(
            rev_enable.hooks[0]
                .diff
                .iter()
                .any(|l| l.text.contains("-enabled = false")),
            "{:?}",
            rev_enable.hooks[0].diff
        );

        // Enabling again is Unchanged.
        let again = commit(plan_set_enabled(&sources, "global", "guard", true)).unwrap();
        assert_eq!(again, Outcome::Unchanged);
    }

    #[test]
    fn pause_and_enable_work_for_project_hooks() {
        let k = repo(&[]);
        let p = repo(&[
            (
                ".agents/hooks/lint/hook.toml",
                "description = \"Lint\"\nevent = \"stop\"\nrun = \"run.sh\"\n",
            ),
            (".agents/hooks/lint/run.sh", "#!/bin/sh\nexit 0\n"),
        ]);
        let sources = mixtape_fs::Sources {
            home: k.path().to_path_buf(),
            knowledge: k.path().to_path_buf(),
            public_skills: None,
            projects: vec![mixtape_fs::Project {
                name: Slug::new("shop").unwrap(),
                root: p.path().to_path_buf(),
            }],
        };
        let paused = commit(plan_set_enabled(&sources, "shop", "lint", false)).unwrap();
        assert!(matches!(paused, Outcome::Committed { .. }), "{paused:?}");
        assert!(
            git(p.path(), &["log", "-1", "--format=%s"])
                .starts_with("Pause hook lint in shop in Mixtape")
        );
        assert!(
            !hook_files::read_in(
                p.path(),
                hook_files::PROJECT_DIR,
                &Slug::new("lint").unwrap()
            )
            .unwrap()
            .manifest
            .enabled
        );
    }
}
