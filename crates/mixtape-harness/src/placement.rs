//! Which folders a skill's link goes in so that exactly the wanted agents see it.
//!
//! Agents share folders: `~/.agents/skills` is read by Codex, `OpenCode`, Amp, Muse and Grok
//! Build, `~/.claude/skills` by Claude Code, `OpenCode`, Amp, Muse and Grok Build. A link
//! therefore reaches every agent that reads its folder. When an unwanted agent reads the
//! only folder that reaches a wanted one, the unwanted agent is switched off by its own
//! setting if it has one (see `switches`), and otherwise reported as unable to be
//! excluded. Pure: the caller says which agents are present.

use std::collections::BTreeSet;

use mixtape_core::kernel::HarnessKind;

use crate::Layout;

/// Which folders a placement is solved over: skill folders in the login's home or inside
/// a repo, or the home's slash command or subagent folders (`commands`). The solver is the
/// same for all four.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Reach {
    Home,
    Project,
    Commands,
    Agents,
}

impl Reach {
    /// The folders `layout` loads skills from at this reach.
    #[must_use]
    pub const fn dirs(self, layout: &Layout) -> &'static [&'static str] {
        match self {
            Self::Home => layout.skill_dirs,
            Self::Project => layout.project_skill_dirs,
            Self::Commands => layout.command_dirs,
            Self::Agents => layout.agent_dirs,
        }
    }
}

/// The outcome for one skill.
#[derive(Clone, Debug, Default, PartialEq, Eq)]
pub struct Solved {
    /// Folders (relative to the home or the repo) that get a link, in layout order.
    pub folders: Vec<&'static str>,
    /// Present agents that read a chosen folder (or the skill's own folder) but must not
    /// use the skill, and have a setting that switches it off.
    pub switch_off: BTreeSet<HarnessKind>,
    /// Present agents that will see the skill although it is off for them: every folder
    /// that reaches a wanted agent is also read by them, and they have no such setting.
    pub stuck_on: BTreeSet<HarnessKind>,
}

impl Solved {
    /// Whether `kind` will be able to use the skill.
    #[must_use]
    pub fn sees(&self, kind: HarnessKind, present: &[&Layout], reach: Reach, own: &[&str]) -> bool {
        if self.switch_off.contains(&kind) {
            return false;
        }
        present
            .iter()
            .filter(|l| l.kind == kind)
            .flat_map(|l| reach.dirs(l))
            .any(|d| self.folders.contains(d) || own.contains(d))
    }
}

/// Picks folders for one skill.
///
/// `present` are the agents set up for this login (or in this repo), in layout order.
/// `wanted` are the agents that should get the skill. `own` lists folders that already
/// hold the skill itself rather than a link, such as a project's `.agents/skills`: their
/// readers see it whatever Mixtape does. `switchable` says whether an agent can switch a
/// skill off by its own setting at this reach.
///
/// The choice is the best one possible: fewest agents that see a skill they shouldn't,
/// then fewest switched off by a setting, then fewest wanted agents that see it twice,
/// then fewest links. The simple pass (each wanted agent's first folder that no unwanted
/// agent reads, else one whose unwanted readers can be switched off) is kept whenever it
/// is already best on the first two, so with every present agent wanted and no `own`
/// folders the links are exactly those mxtp made before placements existed.
#[must_use]
pub fn solve(
    present: &[&Layout],
    wanted: &BTreeSet<HarnessKind>,
    reach: Reach,
    own: &[&str],
    switchable: impl Fn(HarnessKind) -> bool,
) -> Solved {
    let simple = simple_pass(present, wanted, reach, own, &switchable);
    if simple.stuck_on.is_empty() && simple.switch_off.is_empty() {
        return simple;
    }
    let best = search(present, wanted, reach, own, &switchable);
    match best {
        Some(best)
            if (best.stuck_on.len(), best.switch_off.len())
                < (simple.stuck_on.len(), simple.switch_off.len()) =>
        {
            best
        }
        _ => simple,
    }
}

/// The agents (present, at this reach) that read `dir`.
fn readers(present: &[&Layout], reach: Reach, dir: &str) -> BTreeSet<HarnessKind> {
    present
        .iter()
        .filter(|l| reach.dirs(l).contains(&dir))
        .map(|l| l.kind)
        .collect()
}

/// Fills in `switch_off` and `stuck_on` for a set of folders.
fn finish(
    folders: Vec<&'static str>,
    present: &[&Layout],
    wanted: &BTreeSet<HarnessKind>,
    reach: Reach,
    own: &[&str],
    switchable: &impl Fn(HarnessKind) -> bool,
) -> Solved {
    let mut out = Solved {
        folders,
        ..Solved::default()
    };
    let reached: BTreeSet<HarnessKind> = out
        .folders
        .iter()
        .copied()
        .chain(own.iter().copied())
        .flat_map(|d| readers(present, reach, d))
        .filter(|k| !wanted.contains(k))
        .collect();
    for kind in reached {
        if switchable(kind) {
            out.switch_off.insert(kind);
        } else {
            out.stuck_on.insert(kind);
        }
    }
    out
}

/// One bit per agent kind, for the search's bitmasks.
const fn bit(kind: HarnessKind) -> u32 {
    1 << kind as u32
}

/// Tries every set of folders (there are at most a dozen distinct ones) and returns the
/// best that reaches every wanted agent, or `None` when there are too many to try.
///
/// Readers are bitmasks over agent kinds, worked out once per folder, so trying a set
/// allocates nothing; a [`Solved`] is built only for a set that beats the best so far.
fn search(
    present: &[&Layout],
    wanted: &BTreeSet<HarnessKind>,
    reach: Reach,
    own: &[&str],
    switchable: &impl Fn(HarnessKind) -> bool,
) -> Option<Solved> {
    let mut dirs: Vec<&'static str> = Vec::new();
    for l in present {
        for d in reach.dirs(l) {
            if !dirs.contains(d) && !own.contains(d) {
                dirs.push(d);
            }
        }
    }
    if dirs.len() > 16 {
        return None;
    }
    let readers_of = |d: &str| {
        present
            .iter()
            .filter(|l| reach.dirs(l).contains(&d))
            .fold(0_u32, |m, l| m | bit(l.kind))
    };
    let dir_readers: Vec<u32> = dirs.iter().map(|d| readers_of(d)).collect();
    let own_readers = own.iter().fold(0_u32, |m, d| m | readers_of(d));
    let unwanted = !wanted.iter().fold(0_u32, |m, k| m | bit(*k));
    let switch = present
        .iter()
        .filter(|l| switchable(l.kind))
        .fold(0_u32, |m, l| m | bit(l.kind));
    // Per wanted agent with folders: which of `dirs` it reads, and how many `own` ones.
    let needs: Vec<(u32, u32)> = present
        .iter()
        .filter(|l| wanted.contains(&l.kind) && !reach.dirs(l).is_empty())
        .map(|l| {
            let mut mask = 0_u32;
            let mut owned = 0;
            for d in reach.dirs(l) {
                match dirs.iter().position(|x| x == d) {
                    Some(i) => mask |= 1 << i,
                    None => owned += u32::from(own.contains(d)),
                }
            }
            (mask, owned)
        })
        .collect();

    let mut best: Option<((u32, u32, u32, u32), u32)> = None;
    for mask in 0_u32..(1 << dirs.len()) {
        let mut twice = 0;
        let mut all = true;
        for &(reads, owned) in &needs {
            let seen = (reads & mask).count_ones() + owned;
            all &= seen > 0;
            twice += seen.saturating_sub(1);
        }
        if !all {
            continue;
        }
        let reached = dir_readers
            .iter()
            .enumerate()
            .filter(|(i, _)| mask & (1 << i) != 0)
            .fold(own_readers, |m, (_, r)| m | r)
            & unwanted;
        let score = (
            (reached & !switch).count_ones(),
            (reached & switch).count_ones(),
            twice,
            mask.count_ones(),
        );
        // Masks run in layout order, so on a tie the earlier folders win.
        if best.is_none_or(|(s, _)| score < s) {
            best = Some((score, mask));
        }
    }
    best.map(|(_, mask)| {
        let chosen = dirs
            .iter()
            .enumerate()
            .filter(|(i, _)| mask & (1 << i) != 0)
            .map(|(_, d)| *d)
            .collect();
        finish(chosen, present, wanted, reach, own, switchable)
    })
}

fn simple_pass(
    present: &[&Layout],
    wanted: &BTreeSet<HarnessKind>,
    reach: Reach,
    own: &[&str],
    switchable: &impl Fn(HarnessKind) -> bool,
) -> Solved {
    let unwanted_readers = |dir: &str| -> BTreeSet<HarnessKind> {
        readers(present, reach, dir)
            .into_iter()
            .filter(|k| !wanted.contains(k))
            .collect()
    };
    let mut out = Solved::default();
    for layout in present {
        let dirs = reach.dirs(layout);
        if !wanted.contains(&layout.kind) || dirs.is_empty() {
            continue;
        }
        let covered = dirs
            .iter()
            .any(|d| out.folders.contains(d) || own.contains(d));
        if covered {
            continue;
        }
        let clean = dirs.iter().find(|d| unwanted_readers(d).is_empty());
        let fixable = || {
            dirs.iter()
                .find(|d| unwanted_readers(d).iter().all(|&k| switchable(k)))
        };
        if let Some(dir) = clean.or_else(fixable).or_else(|| dirs.first()) {
            out.folders.push(dir);
        }
    }
    finish(out.folders, present, wanted, reach, own, switchable)
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::layouts;

    fn present(kinds: &[HarnessKind]) -> Vec<&'static Layout> {
        layouts()
            .iter()
            .filter(|l| kinds.contains(&l.kind))
            .collect()
    }

    use HarnessKind::{Amp, Antigravity, ClaudeCode, Codex, Grok, Muse, OpenCode, Pi};
    use Reach::{Agents, Commands, Home, Project};

    fn check(
        p: &[HarnessKind],
        wanted: &[HarnessKind],
        reach: Reach,
        dirs: &[&str],
        stuck: &[HarnessKind],
    ) {
        let p = present(p);
        let wanted: BTreeSet<HarnessKind> = wanted.iter().copied().collect();
        let got = solve(&p, &wanted, reach, &[], |_| false);
        assert_eq!(got.folders, dirs, "{wanted:?} @ {reach:?}");
        assert!(got.switch_off.is_empty(), "{got:?}");
        assert_eq!(got.stuck_on, stuck.iter().copied().collect(), "{got:?}");
    }

    #[test]
    fn placement_scenarios() {
        let all5 = &[ClaudeCode, Codex, OpenCode, Pi, Antigravity][..];
        let cmd4 = &[ClaudeCode, Grok, OpenCode, Pi][..];
        let ag3 = &[ClaudeCode, Codex, Grok][..];
        // Pi reads Codex's `~/.agents/skills` too (checked on Pi 1.7.0), so it needs no link.
        let home3 = &[".claude/skills", ".agents/skills", ".gemini/config/skills"][..];
        let cmds3 = &[
            ".claude/commands",
            ".config/opencode/commands",
            ".pi/agent/prompts",
        ][..];
        check(all5, all5, Home, home3, &[]);
        check(&[Codex, OpenCode], &[Codex], Home, &[".codex/skills"], &[]);
        check(&[Codex, Amp], &[Amp], Project, &[".claude/skills"], &[]);
        check(
            &[Codex, Amp, Muse, Grok],
            &[Codex],
            Home,
            &[".codex/skills"],
            &[Muse],
        );
        check(
            &[Codex, Pi, Antigravity, Amp, Grok],
            &[Amp],
            Project,
            &[".claude/skills"],
            &[Grok],
        );
        check(cmd4, cmd4, Commands, cmds3, &[]);
        check(cmd4, &[Grok], Commands, &[".grok/commands"], &[]);
        check(
            cmd4,
            &[ClaudeCode],
            Commands,
            &[".claude/commands"],
            &[Grok],
        );
        check(ag3, ag3, Agents, &[".claude/agents", ".codex/agents"], &[]);

        // Own-folder preference, switch-off, unavoidable own-dir, and empty wanted.
        for (p, w, r, sw, dirs, off, stuck) in [
            (
                &[ClaudeCode, OpenCode][..],
                &[OpenCode][..],
                Home,
                ClaudeCode,
                &[".config/opencode/skills"][..],
                &[][..],
                &[][..],
            ),
            (
                &[ClaudeCode, Grok],
                &[Grok],
                Home,
                ClaudeCode,
                &[".grok/skills"],
                &[],
                &[],
            ),
            (
                &[ClaudeCode, Codex, Amp],
                &[Amp],
                Project,
                Codex,
                &[".agents/skills"],
                &[Codex],
                &[],
            ),
            (
                &[Codex, OpenCode, Muse],
                &[Codex],
                Home,
                OpenCode,
                &[".codex/skills"],
                &[],
                &[Muse],
            ),
        ] {
            let p = present(p);
            let wanted: BTreeSet<_> = w.iter().copied().collect();
            let got = solve(&p, &wanted, r, &[], |k| k == sw);
            assert_eq!(got.folders, dirs, "{wanted:?}");
            assert_eq!(got.switch_off, off.iter().copied().collect(), "{wanted:?}");
            assert_eq!(got.stuck_on, stuck.iter().copied().collect(), "{wanted:?}");
        }
        let p = present(&[Codex, Grok]);
        let got = solve(
            &p,
            &BTreeSet::from([Codex]),
            Project,
            &[".agents/skills"],
            |_| false,
        );
        assert_eq!(
            (got.folders, got.stuck_on),
            (Vec::<&str>::new(), BTreeSet::from([Grok]))
        );
        let p = present(&[ClaudeCode, Codex]);
        assert_eq!(
            solve(&p, &BTreeSet::new(), Home, &[], |_| true),
            Solved::default()
        );
    }

    /// The search as first written, building every candidate: the oracle the bitmask
    /// search must match exactly.
    fn reference_search(
        present: &[&Layout],
        wanted: &BTreeSet<HarnessKind>,
        reach: Reach,
        own: &[&str],
        switchable: &impl Fn(HarnessKind) -> bool,
    ) -> Option<Solved> {
        let mut dirs: Vec<&'static str> = Vec::new();
        for l in present {
            for d in reach.dirs(l) {
                if !dirs.contains(d) && !own.contains(d) {
                    dirs.push(d);
                }
            }
        }
        if dirs.len() > 16 {
            return None;
        }
        let needs: Vec<&Layout> = present
            .iter()
            .copied()
            .filter(|l| wanted.contains(&l.kind) && !reach.dirs(l).is_empty())
            .collect();
        let mut best: Option<((usize, usize, usize, usize), Solved)> = None;
        for mask in 0_u32..(1 << dirs.len()) {
            let chosen: Vec<&'static str> = dirs
                .iter()
                .enumerate()
                .filter(|(i, _)| mask & (1 << i) != 0)
                .map(|(_, d)| *d)
                .collect();
            let mut twice = 0;
            let mut all = true;
            for l in &needs {
                let seen = reach
                    .dirs(l)
                    .iter()
                    .filter(|d| chosen.contains(d) || own.contains(d))
                    .count();
                all &= seen > 0;
                twice += seen.saturating_sub(1);
            }
            if !all {
                continue;
            }
            let n = chosen.len();
            let solved = finish(chosen, present, wanted, reach, own, switchable);
            let score = (solved.stuck_on.len(), solved.switch_off.len(), twice, n);
            // Masks run in layout order, so on a tie the earlier folders win.
            if best.as_ref().is_none_or(|(s, _)| score < *s) {
                best = Some((score, solved));
            }
        }
        best.map(|(_, s)| s)
    }

    #[test]
    fn every_wanted_agent_sees_it_and_no_better_choice_exists() {
        let agents: Vec<&Layout> = layouts()
            .iter()
            .filter(|l| !l.skill_dirs.is_empty())
            .collect();
        let switchable = |k: HarnessKind| matches!(k, ClaudeCode | Codex);
        let cases: [(Reach, &[&str]); 3] = [
            (Reach::Home, &[]),
            (Reach::Project, &[]),
            (Reach::Project, &[".agents/skills"]),
        ];
        for (reach, own) in cases {
            for pmask in 0_u32..(1 << agents.len()) {
                if pmask.count_ones() > 5 {
                    continue;
                }
                let p: Vec<&Layout> = agents
                    .iter()
                    .enumerate()
                    .filter(|(i, _)| pmask & (1 << i) != 0)
                    .map(|(_, l)| *l)
                    .collect();
                for wmask in 0_u32..(1 << p.len()) {
                    let wanted: BTreeSet<HarnessKind> = p
                        .iter()
                        .enumerate()
                        .filter(|(i, _)| wmask & (1 << i) != 0)
                        .map(|(_, l)| l.kind)
                        .collect();
                    let got = solve(&p, &wanted, reach, own, switchable);
                    for k in &wanted {
                        assert!(got.sees(*k, &p, reach, own), "{k:?} misses it: {got:?}");
                    }
                    let best = search(&p, &wanted, reach, own, &switchable);
                    // The oracle is slow; up to four agents keeps the test quick (it
                    // matched over every set of all eight when the search was rewritten).
                    if p.len() <= 4 {
                        assert_eq!(
                            best,
                            reference_search(&p, &wanted, reach, own, &switchable),
                            "{wanted:?} of {p:?}"
                        );
                    }
                    if let Some(best) = best {
                        assert!(
                            (got.stuck_on.len(), got.switch_off.len())
                                <= (best.stuck_on.len(), best.switch_off.len()),
                            "{wanted:?}: {got:?} is worse than {best:?}"
                        );
                    }
                }
            }
        }
    }

    #[test]
    fn a_project_skill_reaches_its_folders_readers_whatever_mixtape_does() {
        let p = present(&[ClaudeCode, Codex, Antigravity]);
        let wanted = BTreeSet::from([ClaudeCode, Antigravity]);
        let got = solve(&p, &wanted, Reach::Project, &[".agents/skills"], |k| {
            k == Codex
        });
        // Claude needs a link; Antigravity already reads .agents/skills; Codex must be
        // switched off because the skill sits in a folder it reads.
        assert_eq!(got.folders, [".claude/skills"]);
        assert_eq!(got.switch_off, BTreeSet::from([Codex]));
        assert!(got.sees(ClaudeCode, &p, Reach::Project, &[".agents/skills"]));
        assert!(!got.sees(Codex, &p, Reach::Project, &[".agents/skills"]));
    }
}
