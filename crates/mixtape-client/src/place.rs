//! Which folders each skill's links go in, and which agents must switch which skills
//! off, from `mixtape_harness::placement::solve` (decision 0027). Skills with the same
//! agents off share one solution, so hundreds of skills cost a handful of solves.

use std::collections::{BTreeMap, BTreeSet};
use std::path::{Path, PathBuf};

use mixtape_core::kernel::HarnessKind;
use mixtape_harness::Layout;
use mixtape_harness::placement::{Reach, Solved, solve};
use mixtape_harness::switches::can_switch_off;

/// The folders a set of skills' links go in, and the agents that must switch some off.
#[derive(Clone, Debug, Default)]
pub(crate) struct Placed {
    /// Folders (relative to the home or the repo) and what each should hold, name →
    /// source, in the order they are planned.
    pub folders: Vec<(&'static str, BTreeMap<String, PathBuf>)>,
    /// Agent → skill name → the folder it loads that skill from, for its switch.
    pub off: BTreeMap<HarnessKind, BTreeMap<String, PathBuf>>,
    /// Skills an agent will see although they are off for it, in words.
    pub stuck: Vec<String>,
}

pub(crate) struct Placer<'a> {
    harnesses: &'a [&'static Layout],
    reach: Reach,
    /// The home or the repo: folders are relative to it.
    base: &'a Path,
    cache: BTreeMap<(BTreeSet<HarnessKind>, Vec<&'static str>), Solved>,
    /// What is placed, in the report's words: "skill", "command" or "subagent".
    noun: &'static str,
    pub placed: Placed,
}

impl<'a> Placer<'a> {
    pub(crate) fn new(harnesses: &'a [&'static Layout], reach: Reach, base: &'a Path) -> Self {
        Self {
            harnesses,
            reach,
            base,
            cache: BTreeMap::new(),
            noun: "skill",
            placed: Placed::default(),
        }
    }

    /// The same for slash commands or subagents (`Reach::Commands`, `Reach::Agents`).
    pub(crate) const fn named(mut self, noun: &'static str) -> Self {
        self.noun = noun;
        self
    }

    fn solved(&mut self, off: &BTreeSet<HarnessKind>, own: &[&'static str]) -> Solved {
        let (harnesses, reach) = (self.harnesses, self.reach);
        self.cache
            .entry((off.clone(), own.to_vec()))
            .or_insert_with(|| {
                let wanted = HarnessKind::ALL
                    .into_iter()
                    .filter(|k| !off.contains(k))
                    .collect();
                solve(harnesses, &wanted, reach, own, |k| can_switch_off(k, reach))
            })
            .clone()
    }

    fn folder(&mut self, folder: &'static str) -> &mut BTreeMap<String, PathBuf> {
        let at = self
            .placed
            .folders
            .iter()
            .position(|(f, _)| *f == folder)
            .unwrap_or_else(|| {
                self.placed.folders.push((folder, BTreeMap::new()));
                self.placed.folders.len() - 1
            });
        &mut self.placed.folders[at].1
    }

    /// Lists the folders used when nothing is off, so a skill that leaves one is unlinked
    /// there. With every agent wanted that is each harness's first folder, unless a folder
    /// it reads already has the links (`OpenCode` reads Claude's and Codex's), and never a
    /// harness's other folders, or it would see every skill twice (Codex reads both
    /// `~/.agents/skills` and `~/.codex/skills`).
    pub(crate) fn seed(&mut self, own: &[&'static str]) {
        for f in self.solved(&BTreeSet::new(), own).folders {
            self.folder(f);
        }
    }

    /// Places one skill whose links point at `source`. `own` lists folders that already
    /// hold the skill itself.
    pub(crate) fn add(
        &mut self,
        name: &str,
        source: &Path,
        off: &BTreeSet<HarnessKind>,
        own: &[&'static str],
    ) {
        self.add_inner(name, source, off, own, true);
    }

    /// Like [`Self::add`], but suppresses `stuck_on` conflict lines (used when a project's
    /// own skill is turned off for this machine as a whole: link-based and switch-capable
    /// project agents exclude it cleanly without raising red machine faults for agents that
    /// read `.agents/skills` directly and lack project-level switch files).
    pub(crate) fn add_best_effort(
        &mut self,
        name: &str,
        source: &Path,
        off: &BTreeSet<HarnessKind>,
        own: &[&'static str],
    ) {
        self.add_inner(name, source, off, own, false);
    }

    fn add_inner(
        &mut self,
        name: &str,
        source: &Path,
        off: &BTreeSet<HarnessKind>,
        own: &[&'static str],
        report_stuck: bool,
    ) {
        let s = self.solved(off, own);
        for f in &s.folders {
            self.folder(f).insert(name.to_owned(), source.to_path_buf());
        }
        for &kind in &s.switch_off {
            let reads = self
                .harnesses
                .iter()
                .filter(|l| l.kind == kind)
                .flat_map(|l| self.reach.dirs(l))
                .find(|d| s.folders.contains(d) || own.contains(d));
            if let Some(dir) = reads {
                let path = self.base.join(dir).join(name);
                self.placed
                    .off
                    .entry(kind)
                    .or_default()
                    .insert(name.to_owned(), path);
            }
        }
        if report_stuck && !s.stuck_on.is_empty() {
            let who: Vec<&str> = s.stuck_on.iter().map(|k| k.display_name()).collect();
            let noun = self.noun;
            self.placed.stuck.push(format!(
                "{noun} {name} is off for {}, but Mixtape can't hide it from them: they have no \
                 setting to switch it off",
                who.join(", ")
            ));
        }
    }
}
