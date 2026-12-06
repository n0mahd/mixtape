//! What mixtaped carries for Artifacts while it is on in the signed update
//! (`mixtape/artifacts.toml`, decision 0111): the `mixtape-artifacts` skill, and a
//! `PostToolUse` hook that reminds an agent which just wrote a page to publish it and give
//! the user the hub link rather than a file path.
//!
//! The hook runs nothing it was sent: its command is a wrapper,
//! `~/.local/share/mixtape/builtin-hooks/artifacts/run.sh` (0555), whose one line runs this
//! signed mixtaped as `mixtaped artifacts nudge`. The nudge reads the harness's event on
//! stdin, never blocks and always exits 0; it says something only for an `.html`, `.htm`
//! or `.svg` written outside a git work tree (or anywhere under the temp folder).
//!
//! With Artifacts off, neither is wanted, so a pass removes Mixtape's hook entry and the
//! skill's links like anything else no longer in the update. The owner's own skill or hook
//! named `mixtape-artifacts` wins, and nothing is written for it.

use std::fs;
use std::io::{self, Read as _};
use std::path::{Path, PathBuf};

use mixtape_core::artifacts::{ARTIFACTS_FILE, ArtifactsSettings};
use mixtape_core::catalog::HookEvent;
use mixtape_core::kernel::Slug;
use mixtape_harness::hooks::ManagedHook;
use serde_json::Value;

use crate::config::Paths;
use crate::desired::{Desired, HookSpec, Needs};

/// The skill's and the hook's name.
pub const NAME: &str = "mixtape-artifacts";

/// This build's `SKILL.md`.
pub const SKILL_MD: &str = include_str!("../assets/artifacts-skill/SKILL.md");

/// What the nudge tells the agent.
pub const NUDGE: &str = "Mixtape Artifacts is on: publish with `mixtaped artifacts publish <dir> --slug <s>` (or `publish_artifact`) and give the user the hub link, not the file path.";

/// The tools whose writes the hook hears about.
pub const MATCHER: &str = "Write|Edit|MultiEdit";

/// The most of the event the nudge reads.
const MAX_EVENT: u64 = 1024 * 1024;

/// Whether Artifacts is on in the knowledge copy (`mixtape/artifacts.toml`, `enabled`).
/// Anything unreadable is off.
#[must_use]
pub fn enabled(knowledge: Option<&Path>) -> bool {
    knowledge
        .and_then(|k| fs::read_to_string(k.join(ARTIFACTS_FILE)).ok())
        .and_then(|t| toml::from_str::<ArtifactsSettings>(&t).ok())
        .is_some_and(|s| s.enabled)
}

/// The skill's folder under `Paths::builtin_skills`.
#[must_use]
pub fn skill_folder(builtin_skills: &Path) -> PathBuf {
    builtin_skills.join(NAME)
}

/// The hook's wrapper under `Paths::builtin_hooks`.
#[must_use]
pub fn wrapper(builtin_hooks: &Path) -> PathBuf {
    builtin_hooks.join("artifacts/run.sh")
}

/// The mixtaped the wrapper runs: the installed link (`~/.local/bin/mixtaped`, which a
/// signed self-update repoints) when there is one, else this very binary.
#[must_use]
pub fn mixtaped(home: &Path) -> Option<PathBuf> {
    let installed = home.join(".local/bin/mixtaped");
    if installed.exists() {
        return Some(installed);
    }
    let exe = std::env::current_exe().ok()?;
    let text = exe.to_str()?;
    Some(PathBuf::from(
        text.strip_suffix(" (deleted)").unwrap_or(text),
    ))
}

/// The wrapper's bytes for `exe`. None for a path a shell would read as more than a path.
#[must_use]
pub fn wrapper_text(exe: &Path) -> Option<String> {
    let text = exe.to_str()?;
    let plain = exe.is_absolute()
        && !text
            .chars()
            .any(|c| c.is_control() || matches!(c, '"' | '$' | '`' | '\\'));
    plain.then(|| format!("#!/bin/sh\nexec \"{text}\" artifacts nudge\n"))
}

/// Writes `bytes` to `file` (mode `mode`) unless it already holds them. True when it wrote.
fn ensure(file: &Path, bytes: &[u8], mode: u32) -> io::Result<bool> {
    if fs::read(file).is_ok_and(|b| b == bytes) {
        return Ok(false);
    }
    if let Some(dir) = file.parent() {
        fs::create_dir_all(dir)?;
    }
    crate::fsx::write_atomic(file, bytes, Some(mode))?;
    Ok(true)
}

fn hook(script: &Path) -> HookSpec {
    HookSpec {
        hook: ManagedHook {
            name: Slug::new(NAME).expect("a valid slug"),
            event: HookEvent::PostToolUse,
            matcher: Some(MATCHER.to_owned()),
            script: script.to_string_lossy().into_owned(),
            timeout: Some(5),
            replaces: None,
        },
        harnesses: None,
        machines: None,
        needs: Needs::default(),
    }
}

/// Adds the skill and the hook to `desired` while Artifacts is on in `knowledge`. With
/// `write`, their files are put in place first; without (a dry run, a preview) nothing is
/// written. A write that fails is said and that piece left out, so a pass never links to
/// a missing file.
pub fn add(
    paths: &Paths,
    knowledge: Option<&Path>,
    desired: &mut Desired,
    write: bool,
    problems: &mut Vec<String>,
) {
    if !enabled(knowledge) {
        return;
    }
    if !desired.skills.contains_key(NAME) {
        let folder = skill_folder(&paths.builtin_skills);
        match write.then(|| ensure(&folder.join("SKILL.md"), SKILL_MD.as_bytes(), 0o444)) {
            Some(Err(e)) => problems.push(format!(
                "couldn't write the built-in {NAME} skill in {}: {e}",
                folder.display()
            )),
            _ => {
                desired.skills.insert(NAME.to_owned(), folder);
            }
        }
    }
    if desired.hooks.iter().any(|h| h.hook.name.as_str() == NAME) {
        return;
    }
    let script = wrapper(&paths.builtin_hooks);
    let Some(text) = mixtaped(&paths.home).as_deref().and_then(wrapper_text) else {
        problems.push(format!(
            "couldn't find a mixtaped path to run for the built-in {NAME} hook"
        ));
        return;
    };
    if write && let Err(e) = ensure(&script, text.as_bytes(), 0o555) {
        problems.push(format!(
            "couldn't write the built-in {NAME} hook in {}: {e}",
            script.display()
        ));
        return;
    }
    desired.hooks.push(hook(&script));
}

/// `mixtaped artifacts nudge`: reads the event on stdin and prints the nudge when it is
/// due. Never fails: whatever goes wrong, it says nothing.
pub fn nudge_stdin() {
    let mut input = Vec::new();
    let mut stdin = io::stdin().lock();
    if (&mut stdin)
        .take(MAX_EVENT)
        .read_to_end(&mut input)
        .is_err()
    {
        return;
    }
    // The rest of an oversized event is read and dropped, so the harness never meets a
    // closed pipe; such an event is not looked at.
    if io::copy(&mut stdin, &mut io::sink()).is_ok_and(|n| n > 0) {
        return;
    }
    let tmp = std::env::temp_dir();
    if let Some(out) = nudge(&input, &tmp) {
        println!("{out}");
    }
}

/// What the hook prints for one event, if anything. `tmp` is the temp folder, where a page
/// is always worth publishing even inside a git work tree.
#[must_use]
pub fn nudge(input: &[u8], tmp: &Path) -> Option<String> {
    let event: Value = serde_json::from_slice(input).ok()?;
    let cwd = event
        .get("cwd")
        .and_then(Value::as_str)
        .map(PathBuf::from)
        .or_else(|| std::env::current_dir().ok());
    let due = written(&event).into_iter().any(|p| {
        let path = match (Path::new(&p).is_absolute(), &cwd) {
            (true, _) => PathBuf::from(&p),
            (false, Some(cwd)) => cwd.join(&p),
            (false, None) => return false,
        };
        is_page(&path) && (under_tmp(&path, tmp) || !in_git_tree(&path))
    });
    if !due {
        return None;
    }
    let name = event
        .get("hook_event_name")
        .or_else(|| event.get("hookEventName"))
        .and_then(Value::as_str)
        .unwrap_or("PostToolUse");
    Some(
        serde_json::json!({
            "hookSpecificOutput": {"hookEventName": name, "additionalContext": NUDGE}
        })
        .to_string(),
    )
}

/// The files an event says a tool wrote, in each harness's shape.
fn written(event: &Value) -> Vec<String> {
    const KEYS: [&str; 3] = ["file_path", "path", "filePath"];
    const INPUTS: [&str; 7] = [
        "tool_input",
        "toolInput",
        "toolArgs",
        "input",
        "args",
        "arguments",
        "parameters",
    ];
    let mut out = Vec::new();
    let look = |v: &Value, out: &mut Vec<String>| {
        for k in KEYS {
            if let Some(p) = v.get(k).and_then(Value::as_str) {
                out.push(p.to_owned());
            }
        }
        if let Some(edits) = v.get("edits").and_then(Value::as_array) {
            for e in edits {
                for k in KEYS {
                    if let Some(p) = e.get(k).and_then(Value::as_str) {
                        out.push(p.to_owned());
                    }
                }
            }
        }
    };
    let mut places = vec![event.clone()];
    if let Some(call) = event.get("toolCall").or_else(|| event.get("tool_call")) {
        places.push(call.clone());
    }
    let mut inputs = Vec::new();
    for place in &places {
        for k in INPUTS {
            match place.get(k) {
                Some(Value::String(s)) => match serde_json::from_str::<Value>(s) {
                    Ok(v @ Value::Object(_)) => inputs.push(v),
                    _ => patch_files(s, &mut out),
                },
                Some(v @ Value::Object(_)) => inputs.push(v.clone()),
                _ => {}
            }
        }
    }
    for v in places.iter().chain(&inputs) {
        look(v, &mut out);
    }
    for v in &inputs {
        for k in ["command", "patch", "input"] {
            if let Some(s) = v.get(k).and_then(Value::as_str) {
                patch_files(s, &mut out);
            }
        }
        if let Some(cmd) = v.get("command").and_then(Value::as_array) {
            for s in cmd.iter().filter_map(Value::as_str) {
                patch_files(s, &mut out);
            }
        }
    }
    out
}

/// The files an `apply_patch` body adds, changes or moves to.
fn patch_files(text: &str, out: &mut Vec<String>) {
    for line in text.lines() {
        for head in ["*** Add File: ", "*** Update File: ", "*** Move to: "] {
            if let Some(p) = line.strip_prefix(head) {
                out.push(p.trim().to_owned());
            }
        }
    }
}

fn is_page(path: &Path) -> bool {
    path.extension().and_then(|e| e.to_str()).is_some_and(|e| {
        ["html", "htm", "svg"]
            .iter()
            .any(|x| e.eq_ignore_ascii_case(x))
    })
}

fn under_tmp(path: &Path, tmp: &Path) -> bool {
    let real = |p: &Path| fs::canonicalize(p).unwrap_or_else(|_| p.to_path_buf());
    let file = path.parent().map_or_else(
        || path.to_path_buf(),
        |d| real(d).join(path.file_name().unwrap_or_default()),
    );
    [
        tmp.to_path_buf(),
        real(tmp),
        PathBuf::from("/tmp"),
        real(Path::new("/tmp")),
    ]
    .iter()
    .any(|t| path.starts_with(t) || file.starts_with(t))
}

/// Whether `path` is inside a git work tree: a `.git` in its folder or any above.
fn in_git_tree(path: &Path) -> bool {
    path.ancestors()
        .skip(1)
        .any(|d| d.join(".git").symlink_metadata().is_ok())
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::os::unix::fs::PermissionsExt as _;

    fn on(dir: &Path, enabled: bool) {
        fs::create_dir_all(dir.join("mixtape")).unwrap();
        fs::write(dir.join(ARTIFACTS_FILE), format!("enabled = {enabled}\n")).unwrap();
    }

    #[test]
    fn the_skill_is_short_and_says_how_to_publish() {
        let front = SKILL_MD.split("---").nth(1).unwrap();
        assert!(front.contains("\nname: mixtape-artifacts\n"), "{front}");
        for needle in [
            "mixtaped artifacts publish",
            "publish_artifact",
            "relative URLs",
            "list_artifact_comments",
            "reply_artifact_comment",
        ] {
            assert!(SKILL_MD.contains(needle), "missing {needle}");
        }
        assert!(SKILL_MD.lines().count() <= 60);
    }

    #[test]
    fn only_a_plain_absolute_path_goes_in_the_wrapper() {
        assert_eq!(
            wrapper_text(Path::new("/home/u/.local/bin/mixtaped")).unwrap(),
            "#!/bin/sh\nexec \"/home/u/.local/bin/mixtaped\" artifacts nudge\n"
        );
        for bad in ["rel/mixtaped", "/a\"b", "/a$(x)", "/a`x`", "/a\\b", "/a\nb"] {
            assert_eq!(wrapper_text(Path::new(bad)), None, "{bad:?}");
        }
    }

    #[test]
    fn on_adds_both_off_adds_nothing_and_the_owners_own_wins() {
        let tmp = tempfile::tempdir().unwrap();
        let paths = Paths::new(tmp.path());
        let knowledge = tmp.path().join("k");
        let mut problems = Vec::new();

        on(&knowledge, false);
        let mut d = Desired::default();
        add(&paths, Some(&knowledge), &mut d, true, &mut problems);
        assert!(d.skills.is_empty() && d.hooks.is_empty());
        assert!(!paths.builtin_hooks.exists() && !paths.builtin_skills.exists());

        on(&knowledge, true);
        let mut dry = Desired::default();
        add(&paths, Some(&knowledge), &mut dry, false, &mut problems);
        assert_eq!(dry.hooks.len(), 1);
        assert!(!paths.builtin_hooks.exists(), "a dry run writes nothing");

        let mut d = Desired::default();
        add(&paths, Some(&knowledge), &mut d, true, &mut problems);
        assert_eq!(problems, Vec::<String>::new());
        assert_eq!(d.skills[NAME], skill_folder(&paths.builtin_skills));
        let h = &d.hooks[0].hook;
        assert_eq!(h.event, HookEvent::PostToolUse);
        assert_eq!(h.matcher.as_deref(), Some(MATCHER));
        let run = wrapper(&paths.builtin_hooks);
        assert_eq!(Path::new(&h.script), run);
        let meta = fs::metadata(&run).unwrap();
        assert_eq!(meta.permissions().mode() & 0o777, 0o555);
        let text = fs::read_to_string(&run).unwrap();
        assert!(text.starts_with("#!/bin/sh\nexec \"/") && text.ends_with("\" artifacts nudge\n"));
        let skill = skill_folder(&paths.builtin_skills).join("SKILL.md");
        assert_eq!(
            fs::metadata(&skill).unwrap().permissions().mode() & 0o777,
            0o444
        );
        let mtime = meta.modified().unwrap();
        add(
            &paths,
            Some(&knowledge),
            &mut Desired::default(),
            true,
            &mut problems,
        );
        assert_eq!(
            fs::metadata(&run).unwrap().modified().unwrap(),
            mtime,
            "idle"
        );

        let mut own = Desired::default();
        own.skills.insert(NAME.to_owned(), tmp.path().join("mine"));
        let mut mine = hook(Path::new("/owner/run.sh"));
        mine.hook.matcher = None;
        own.hooks.push(mine);
        add(&paths, Some(&knowledge), &mut own, true, &mut problems);
        assert_eq!(own.skills[NAME], tmp.path().join("mine"));
        assert_eq!(own.hooks.len(), 1);
        assert_eq!(own.hooks[0].hook.script, "/owner/run.sh");

        assert!(!enabled(None));
        fs::write(knowledge.join(ARTIFACTS_FILE), "enabled = \"yes\"").unwrap();
        assert!(!enabled(Some(&knowledge)));
    }
}
