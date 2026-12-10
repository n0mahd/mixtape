//! A Global hook's files as the hub's editor sees them: `<knowledge>/hooks/<name>/hook.toml`
//! (decision 0011) and the script it runs. [`manifest_text`] turns the editor's fields into
//! a manifest that reads back as `mixtape_core::catalog::HookManifest`; [`check_script`] and
//! [`check_run`] are the script's rules; [`read`] loads a hook for editing and refuses one
//! that holds a link, since mxtp skips such a hook (decision 0040). Writes go through
//! `library` (`write_file` for the manifest, `write_file_mode` for the script, which leaves
//! it executable, as mxtp requires).

use std::fmt::Write as _;
use std::io::Read as _;
use std::path::Path;

use mixtape_core::catalog::{HookEvent, HookManifest};
use mixtape_core::kernel::{HarnessKind, Slug};

use crate::library;

/// The hooks folder in the knowledge repo.
pub const DIR: &str = "hooks";
/// The hooks folder in a project repo.
pub const PROJECT_DIR: &str = ".agents/hooks";
/// The manifest's file name in a hook's folder.
pub const MANIFEST: &str = "hook.toml";
/// The biggest manifest or script the editor reads or saves.
pub const MAX_BYTES: u64 = 64 * 1024;
/// The longest timeout the editor accepts, in seconds.
pub const MAX_TIMEOUT: u32 = 3600;
/// The longest one-line description.
pub const MAX_DESCRIPTION: usize = 1024;

/// Harnesses Mixtape writes hooks for (their layout has a hook config), for the editor's
/// "Only for" choice.
#[must_use]
pub fn hook_harnesses() -> Vec<HarnessKind> {
    mixtape_harness::layouts()
        .iter()
        .filter(|l| l.hook_config.is_some() && !l.kind.is_host())
        .map(|l| l.kind)
        .collect()
}

/// The editor's fields, already split into values.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct Fields {
    pub description: String,
    pub event: HookEvent,
    pub matcher: Option<String>,
    pub run: String,
    pub timeout: Option<u32>,
    /// None: every harness that has the event.
    pub harnesses: Option<Vec<HarnessKind>>,
    /// Carried from the hook's manifest, never typed: see `HookManifest::replaces`.
    pub replaces: Option<String>,
    /// Carried from the hook's manifest, never typed: see `HookManifest::machines`.
    pub machines: Option<Vec<String>>,
    /// Whether machines install and run this hook. Omitted from `hook.toml` when `true`.
    pub enabled: bool,
}

impl Fields {
    /// The fields of a manifest read from disk.
    #[must_use]
    pub fn of(m: &HookManifest) -> Self {
        Self {
            description: m.description.clone(),
            event: m.event,
            matcher: m.matcher.clone(),
            run: m.run.clone(),
            timeout: m.timeout,
            harnesses: m.harnesses.clone(),
            replaces: m.replaces.clone(),
            machines: m.machines.clone(),
            enabled: m.enabled,
        }
    }
}

fn one_line(what: &str, text: &str, max: usize) -> Result<(), String> {
    if text.contains(['\n', '\r']) || text.chars().any(char::is_control) {
        return Err(format!("Keep the {what} to one line."));
    }
    if text.chars().count() > max {
        return Err(format!("Keep the {what} under {max} characters."));
    }
    Ok(())
}

/// The script's file name: a plain name in the hook's folder (letters, digits, `.`, `_`,
/// `-`), not hidden and not the manifest.
///
/// # Errors
/// Any other name.
pub fn check_run(run: &str) -> Result<(), String> {
    let plain = !run.is_empty()
        && run.len() <= 64
        && !run.starts_with('.')
        && run
            .chars()
            .all(|c| c.is_ascii_alphanumeric() || matches!(c, '.' | '_' | '-'));
    if !plain || run == MANIFEST {
        return Err(
            "The script is a file in the hook's folder, named with letters, digits, dots and hyphens, such as run.sh."
                .to_owned(),
        );
    }
    Ok(())
}

/// The manifest for `fields`, checked: it must read back as a `HookManifest` with the same
/// values. TOML strings are written with `toml`'s own quoting, so any text round-trips.
///
/// # Errors
/// A sentence naming the first field that is wrong.
pub fn manifest_text(fields: &Fields) -> Result<String, String> {
    let description = fields.description.trim();
    if description.is_empty() {
        return Err("Add a one-line description of what the hook does.".to_owned());
    }
    one_line("description", description, MAX_DESCRIPTION)?;
    let matcher = fields
        .matcher
        .as_deref()
        .map(str::trim)
        .filter(|m| !m.is_empty());
    if let Some(m) = matcher {
        if !fields.event.takes_matcher() {
            return Err(format!(
                "Only the tool events take a matcher; \"{}\" runs without one.",
                fields.event.label()
            ));
        }
        one_line("matcher", m, 200)?;
    }
    check_run(&fields.run)?;
    if let Some(t) = fields.timeout
        && (t == 0 || t > MAX_TIMEOUT)
    {
        return Err(format!(
            "The timeout is in seconds, from 1 to {MAX_TIMEOUT}."
        ));
    }
    let harnesses = match &fields.harnesses {
        Some(h) if h.is_empty() => None,
        Some(h) => {
            let allowed = hook_harnesses();
            if let Some(k) = h.iter().find(|k| !allowed.contains(k)) {
                return Err(format!(
                    "Mixtape doesn't write {}'s hooks.",
                    k.display_name()
                ));
            }
            Some(h.clone())
        }
        None => None,
    };
    let q = |s: &str| toml::Value::String(s.to_owned()).to_string();
    let mut text = format!(
        "description = {}\nevent = \"{}\"\n",
        q(description),
        fields.event.id()
    );
    if let Some(m) = matcher {
        let _ = writeln!(text, "matcher = {}", q(m));
    }
    let _ = writeln!(text, "run = {}", q(&fields.run));
    if let Some(t) = fields.timeout {
        let _ = writeln!(text, "timeout = {t}");
    }
    if let Some(h) = &harnesses {
        let ids: Vec<String> = h.iter().map(|k| q(k.id())).collect();
        let _ = writeln!(text, "harnesses = [{}]", ids.join(", "));
    }
    if let Some(r) = &fields.replaces {
        let _ = writeln!(text, "replaces = {}", q(r));
    }
    if let Some(m) = &fields.machines {
        let names: Vec<String> = m.iter().map(|n| q(n)).collect();
        let _ = writeln!(text, "machines = [{}]", names.join(", "));
    }
    if !fields.enabled {
        let _ = writeln!(text, "enabled = false");
    }
    let back: HookManifest = toml::from_str(&text).map_err(|e| e.message().to_owned())?;
    let expected = Fields {
        description: description.to_owned(),
        matcher: matcher.map(str::to_owned),
        harnesses,
        ..fields.clone()
    };
    if Fields::of(&back) != expected {
        return Err("The manifest wouldn't read back as written.".to_owned());
    }
    Ok(text)
}

/// The script's rules: text that starts with a `#!` line (mxtp runs the file itself),
/// within [`MAX_BYTES`] and without NUL.
///
/// # Errors
/// The first rule it breaks.
pub fn check_script(text: &str) -> Result<(), String> {
    if !text.starts_with("#!") {
        return Err(
            "Start the script with a #! line, such as #!/bin/sh: machines run the file itself."
                .to_owned(),
        );
    }
    if text.len() as u64 > MAX_BYTES {
        return Err(format!(
            "A hook's script is at most {} KB here.",
            MAX_BYTES / 1024
        ));
    }
    if text.contains('\0') {
        return Err("The script holds a NUL character; it must be plain text.".to_owned());
    }
    Ok(())
}

/// A hook's folder inside the knowledge repo.
#[must_use]
pub fn folder_rel(name: &Slug) -> String {
    folder_rel_in(DIR, name)
}

/// A hook's folder inside `hooks_dir` (`"hooks"` for Global, `".agents/hooks"` for a project).
#[must_use]
pub fn folder_rel_in(hooks_dir: &str, name: &Slug) -> String {
    format!("{hooks_dir}/{name}")
}

/// A Global hook as the editor loads it.
#[derive(Clone, Debug)]
pub struct Loaded {
    pub manifest: HookManifest,
    pub manifest_text: String,
    /// The script's text; empty when the file is missing.
    pub script: String,
    pub script_missing: bool,
    /// Whether git will see the script as executable.
    pub executable: bool,
    /// A fingerprint of both files, so a save refuses a change made meanwhile.
    pub base: String,
}

/// The fingerprint a save compares: both files' texts.
#[must_use]
pub fn base_of(manifest: &str, script: &str) -> String {
    crate::edit::content_hash(&format!("{}\0{manifest}\0{script}", manifest.len()))
}

fn read_small(path: &Path) -> Result<Option<(String, bool)>, String> {
    use std::os::unix::fs::PermissionsExt as _;
    let meta = match std::fs::symlink_metadata(path) {
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => return Ok(None),
        Err(e) => return Err(e.to_string()),
        Ok(m) => m,
    };
    if !meta.is_file() {
        return Err("isn't a regular file".to_owned());
    }
    if meta.len() > MAX_BYTES {
        return Err(format!("is over {} KB", MAX_BYTES / 1024));
    }
    let mut bytes = Vec::new();
    std::fs::File::open(path)
        .and_then(|f| f.take(MAX_BYTES + 1).read_to_end(&mut bytes))
        .map_err(|e| e.to_string())?;
    let text = String::from_utf8(bytes).map_err(|_| "isn't UTF-8 text".to_owned())?;
    Ok(Some((text, meta.permissions().mode() & 0o111 != 0)))
}

/// Loads Global hook `name` for editing. Refuses a hook whose `hooks` folder, own folder
/// or any file in it is a link (machines skip it, and an edit would write through it).
///
/// # Errors
/// Missing, a link, unreadable, or a manifest that isn't valid.
pub fn read(knowledge: &Path, name: &Slug) -> Result<Loaded, String> {
    read_in(knowledge, DIR, name)
}

/// Loads hook `name` from `root/<hooks_dir>/<name>`. Refuses a hook when any parent
/// component of `hooks_dir`, the hook's own folder, or any file inside it is a symlink.
///
/// # Errors
/// Missing, a link, unreadable, or a manifest that isn't valid.
pub fn read_in(root: &Path, hooks_dir: &str, name: &Slug) -> Result<Loaded, String> {
    let mut cur = root.to_path_buf();
    for part in Path::new(hooks_dir).components() {
        cur.push(part);
        if !library::is_real_dir(&cur) {
            return Err(format!(
                "{hooks_dir}/{name} isn't a folder in Mixtape (or it is a link, which machines skip)."
            ));
        }
    }
    let folder = cur.join(name.as_str());
    if !library::is_real_dir(&folder) {
        return Err(format!(
            "{hooks_dir}/{name} isn't a folder in Mixtape (or it is a link, which machines skip)."
        ));
    }
    if let Some(link) = library::links_in(&folder)?.first() {
        return Err(format!(
            "{hooks_dir}/{name}/{} is a link, so machines skip this hook. Replace the link with the file itself first.",
            link.display()
        ));
    }
    let (manifest_text, _) = read_small(&folder.join(MANIFEST))
        .map_err(|e| format!("{hooks_dir}/{name}/{MANIFEST} {e}."))?
        .ok_or_else(|| format!("{hooks_dir}/{name} has no {MANIFEST}."))?;
    let manifest: HookManifest = toml::from_str(&manifest_text)
        .map_err(|e| format!("{hooks_dir}/{name}/{MANIFEST} isn't valid: {}", e.message()))?;
    check_run(&manifest.run)?;
    let script = read_small(&folder.join(&manifest.run))
        .map_err(|e| format!("{hooks_dir}/{name}/{} {e}.", manifest.run))?;
    let (script, executable, missing) = match script {
        Some((t, x)) => (t, x, false),
        None => (String::new(), false, true),
    };
    Ok(Loaded {
        base: base_of(&manifest_text, &script),
        manifest,
        manifest_text,
        script,
        script_missing: missing,
        executable,
    })
}

#[cfg(test)]
mod tests {
    use super::*;

    fn fields() -> Fields {
        Fields {
            description: "Keep worktrees out".to_owned(),
            event: HookEvent::PreToolUse,
            matcher: Some("Bash".to_owned()),
            run: "run.sh".to_owned(),
            timeout: Some(10),
            harnesses: Some(vec![HarnessKind::ClaudeCode]),
            replaces: None,
            machines: None,
            enabled: true,
        }
    }

    #[test]
    fn disabled_hook_writes_enabled_false_and_active_omits_it() {
        let active = manifest_text(&fields()).unwrap();
        assert!(!active.contains("enabled"));
        let back: HookManifest = toml::from_str(&active).unwrap();
        assert!(back.enabled);

        let paused = Fields {
            enabled: false,
            ..fields()
        };
        let paused_text = manifest_text(&paused).unwrap();
        assert!(paused_text.ends_with("enabled = false\n"), "{paused_text}");
        let back: HookManifest = toml::from_str(&paused_text).unwrap();
        assert!(!back.enabled);
    }

    #[test]
    fn read_in_supports_project_hooks_and_refuses_ancestor_symlinks() {
        let tmp = tempfile::tempdir().unwrap();
        let proj = tmp.path().join("proj");
        let dir = proj.join(".agents/hooks/lint");
        std::fs::create_dir_all(&dir).unwrap();
        std::fs::write(
            dir.join(MANIFEST),
            "description = \"Lint\"\nevent = \"stop\"\nrun = \"run.sh\"\nenabled = false\n",
        )
        .unwrap();
        std::fs::write(dir.join("run.sh"), "#!/bin/sh\nexit 0\n").unwrap();
        let name = Slug::new("lint").unwrap();
        let loaded = read_in(&proj, PROJECT_DIR, &name).unwrap();
        assert!(!loaded.manifest.enabled);

        // Symlinked `.agents` ancestor must be refused.
        let evil = tmp.path().join("evil");
        std::fs::create_dir_all(&evil).unwrap();
        std::os::unix::fs::symlink(proj.join(".agents"), evil.join(".agents")).unwrap();
        assert!(read_in(&evil, PROJECT_DIR, &name).is_err());
    }

    #[test]
    fn fields_become_a_manifest_that_reads_back() {
        let text = manifest_text(&fields()).unwrap();
        assert_eq!(
            text,
            "description = \"Keep worktrees out\"\nevent = \"pre-tool-use\"\nmatcher = \"Bash\"\nrun = \"run.sh\"\ntimeout = 10\nharnesses = [\"claude-code\"]\n"
        );
        let odd = Fields {
            description: "Quotes \" and \\ stay".to_owned(),
            replaces: Some("python3 ~/x.py # \"hi\"".to_owned()),
            machines: Some(vec!["laptop \"one\"".to_owned()]),
            harnesses: Some(Vec::new()),
            ..fields()
        };
        let back: HookManifest = toml::from_str(&manifest_text(&odd).unwrap()).unwrap();
        assert_eq!(back.description, "Quotes \" and \\ stay");
        assert_eq!(back.harnesses, None);
        assert_eq!(back.replaces.as_deref(), Some("python3 ~/x.py # \"hi\""));
        assert_eq!(back.machines, Some(vec!["laptop \"one\"".to_owned()]));
    }

    #[test]
    fn bad_fields_are_refused_with_a_reason() {
        let cases: [(Fields, &str); 7] = [
            (
                Fields {
                    description: " ".into(),
                    ..fields()
                },
                "Add a one-line description",
            ),
            (
                Fields {
                    description: "a\nb".into(),
                    ..fields()
                },
                "one line",
            ),
            (
                Fields {
                    event: HookEvent::Stop,
                    ..fields()
                },
                "Only the tool events take a matcher",
            ),
            (
                Fields {
                    run: "../x".into(),
                    ..fields()
                },
                "a file in the hook's folder",
            ),
            (
                Fields {
                    run: "hook.toml".into(),
                    ..fields()
                },
                "a file in the hook's folder",
            ),
            (
                Fields {
                    timeout: Some(0),
                    ..fields()
                },
                "from 1 to 3600",
            ),
            (
                Fields {
                    harnesses: Some(vec![HarnessKind::Pi]),
                    ..fields()
                },
                "doesn't write Pi's hooks",
            ),
        ];
        for (f, says) in cases {
            let e = manifest_text(&f).unwrap_err();
            assert!(e.contains(says), "{f:?}: {e}");
        }
    }

    #[test]
    fn a_script_starts_with_a_shebang() {
        assert!(check_script("#!/bin/sh\necho hi\n").is_ok());
        assert!(check_script("echo hi\n").unwrap_err().contains("#!"));
        assert!(check_script("#!/bin/sh\n\0").unwrap_err().contains("NUL"));
        assert_eq!("user-prompt".parse(), Ok(HookEvent::UserPrompt));
        assert!("Stop".parse::<HookEvent>().is_err());
    }

    #[test]
    fn a_hook_with_a_link_inside_is_not_loaded() {
        let tmp = tempfile::tempdir().unwrap();
        let k = tmp.path();
        let dir = k.join("hooks/guard");
        std::fs::create_dir_all(&dir).unwrap();
        std::fs::write(
            dir.join(MANIFEST),
            "description = \"d\"\nevent = \"stop\"\nrun = \"run.sh\"\n",
        )
        .unwrap();
        std::fs::write(dir.join("run.sh"), "#!/bin/sh\n").unwrap();
        let name = Slug::new("guard").unwrap();
        let loaded = read(k, &name).unwrap();
        assert!(!loaded.executable && !loaded.script_missing);
        std::os::unix::fs::symlink("/etc/hostname", dir.join("helper.sh")).unwrap();
        assert!(read(k, &name).unwrap_err().contains("helper.sh is a link"));
    }
}
