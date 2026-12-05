//! Project skills on this machine (Local Mixtape): edited in the person's own checkout and
//! committed there, on `main`, with the hub's save rules (decision 0003; the one commit
//! pipeline, `mixtape_fs::change`). Checkouts are the projects found under `project_roots`.
//! Nothing is pushed: the checkout is the person's, and they push it as they always do.

use std::path::PathBuf;
use std::sync::Mutex;

use mixtape_core::catalog::SkillHome;
use mixtape_core::catalog::edit::{EditTarget, RepoKind};
use mixtape_core::kernel::Slug;
use mixtape_fs::change::{self, Outcome, RepoChange};
use mixtape_fs::edit::{self, EditError};
use mixtape_fs::{Project, Sources};

use crate::bring::local_sources;
use crate::config::{Config, Paths};

/// One change at a time from this process.
static ONE_AT_A_TIME: Mutex<()> = Mutex::new(());

/// A project checkout here and its skills.
#[derive(Clone, Debug)]
pub struct Checkout {
    pub project: Project,
    pub shown: String,
    pub skills: Vec<String>,
}

/// The projects under this login's `project_roots` that hold agent files, with the skills
/// in their `.agents/skills`.
#[must_use]
pub fn found(paths: &Paths, config: &Config) -> Vec<Checkout> {
    let mut out = Vec::new();
    for root in config.project_root_paths(&paths.home) {
        let (projects, _) = mixtape_fs::discover_projects(&root);
        for project in projects {
            let dir = project.root.join(".agents/skills");
            let mut skills: Vec<String> = std::fs::read_dir(&dir)
                .into_iter()
                .flatten()
                .flatten()
                .filter(|e| e.file_type().is_ok_and(|t| t.is_dir()))
                .filter_map(|e| e.file_name().into_string().ok())
                .filter(|n| Slug::new(n.as_str()).is_ok())
                .filter(|n| dir.join(n).join("SKILL.md").is_file())
                .collect();
            skills.sort();
            out.push(Checkout {
                shown: crate::display(&paths.home, &project.root),
                project,
                skills,
            });
        }
    }
    out.sort_by(|a, b| a.project.name.cmp(&b.project.name));
    out
}

fn sources_for(paths: &Paths, project: Project) -> Sources {
    let mut sources = local_sources(paths);
    sources.projects = vec![project];
    sources
}

/// A project skill's `SKILL.md` as it stands, with the fingerprint a save checks.
#[derive(Clone, Debug)]
pub struct Opened {
    pub text: String,
    pub base: String,
    /// The file, `~/...`.
    pub shown: String,
}

fn located(
    paths: &Paths,
    config: &Config,
    project: &str,
    skill: &str,
) -> Result<edit::Located, String> {
    let gone = || "That project skill isn't here any more.".to_owned();
    let name = Slug::new(skill).map_err(|_| gone())?;
    let checkout = found(paths, config)
        .into_iter()
        .find(|c| c.project.name.as_str() == project)
        .ok_or_else(gone)?;
    let slug = checkout.project.name.clone();
    let sources = sources_for(paths, checkout.project);
    edit::locate(
        &sources,
        &EditTarget::Skill {
            home: SkillHome::Project(slug),
            name,
        },
    )
    .ok_or_else(gone)
}

/// Reads a project skill to edit.
///
/// # Errors
/// It isn't there, is a link, or can't be read.
pub fn open(paths: &Paths, config: &Config, project: &str, skill: &str) -> Result<Opened, String> {
    let at = located(paths, config, project, skill)?;
    let text = edit::read_raw(&at).map_err(|e| format!("It can't be opened: {e}."))?;
    Ok(Opened {
        base: edit::content_hash(&text),
        shown: at.shown.clone(),
        text,
    })
}

/// What a save came to.
#[derive(Clone, Debug, PartialEq, Eq)]
pub enum Saved {
    /// Committed in the checkout; the short commit id.
    Committed(String),
    /// The text was already that.
    Unchanged,
}

/// Saves a project skill's `SKILL.md` as one commit in the checkout, if it still holds
/// what was opened (`base`).
///
/// # Errors
/// A save rule refused it (not on `main`, other uncommitted changes in the file, changed
/// since it was opened, a link) or the commit failed; in words. Nothing changed then.
pub fn save(
    paths: &Paths,
    config: &Config,
    project: &str,
    skill: &str,
    text: &str,
    base: &str,
) -> Result<Saved, String> {
    let at = located(paths, config, project, skill)?;
    let prepared =
        mixtape_core::catalog::edit::prepare(text, at.markdown).map_err(|e| format!("{e}."))?;
    let RepoKind::Project(_) = &at.kind else {
        return Err("Only project skills are edited here.".to_owned());
    };
    let repos = vec![RepoChange {
        kind: at.kind.clone(),
        root: at.root.clone(),
        paths: vec![PathBuf::from(&at.rel)],
        message: format!("Edit {skill} in Mixtape"),
    }];
    let base = base.to_owned();
    let apply: change::Apply =
        Box::new(
            move || match edit::write_if_unchanged(&at, &base, &prepared) {
                Ok(()) => Ok(()),
                Err(EditError::Changed) => {
                    Err("The file changed since you opened it; reload to see it.".to_owned())
                }
                Err(e) => Err(format!("{e}.")),
            },
        );
    match change::run(&ONE_AT_A_TIME, false, &repos, apply)? {
        Outcome::Committed { sha, .. } => Ok(Saved::Committed(sha[..sha.len().min(10)].to_owned())),
        Outcome::Unchanged => Ok(Saved::Unchanged),
    }
}
