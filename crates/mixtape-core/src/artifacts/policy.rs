//! Who may do what to an artifact. The owner (pages or CLI) may do everything. An agent
//! may publish, promote a private artifact nobody else can see, and read and answer
//! comments; it may never change who sees an artifact (visibility, share links, domains)
//! or delete and restore one. An agent's publish to something others can see (a public
//! artifact, or one with a live share link) always lands in preview, for the owner to
//! promote.

use thiserror::Error;

use super::{Artifact, Publisher, Target, Visibility};

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Action {
    Read,
    /// Publish a version, asking for this target.
    Publish(Target),
    Promote,
    SetVisibility,
    Share,
    Unshare,
    Domains,
    Delete,
    Restore,
    Comment,
    ResolveComment,
}

/// What the action does once allowed.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Effective {
    Allowed,
    /// A publish, landing here (which may differ from what was asked).
    Publish(Target),
}

#[derive(Debug, Clone, PartialEq, Eq, Error)]
pub enum Refusal {
    #[error("Agents can't {0}; ask the owner to do it in the hub.")]
    AgentMayNot(&'static str),
    #[error("That artifact is in Recently deleted; restore it first.")]
    Deleted,
    #[error("No artifact by that name.")]
    Missing,
}

/// Whether `by` may do `action` to `a` (None: it doesn't exist yet), which has
/// `live_shares` unexpired, unrevoked share links.
///
/// # Errors
/// The [`Refusal`] that says why not.
pub fn may(
    by: &Publisher,
    action: Action,
    a: Option<&Artifact>,
    live_shares: usize,
) -> Result<Effective, Refusal> {
    let deleted = a.is_some_and(|a| a.deleted_at.is_some());
    match action {
        Action::Restore | Action::Publish(_) => {}
        _ if a.is_none() => return Err(Refusal::Missing),
        _ if deleted => return Err(Refusal::Deleted),
        _ => {}
    }
    if deleted && matches!(action, Action::Publish(_)) {
        return Err(Refusal::Deleted);
    }
    let agent = by.is_agent();
    let seen_by_others = a.is_some_and(|a| a.visibility == Visibility::Public) || live_shares > 0;
    match action {
        Action::Read | Action::Comment | Action::Promote if !(agent && seen_by_others) => {
            Ok(Effective::Allowed)
        }
        Action::Read | Action::Comment => Ok(Effective::Allowed),
        Action::Publish(t) => Ok(Effective::Publish(if agent && seen_by_others {
            Target::Preview
        } else {
            t
        })),
        Action::Promote => Err(Refusal::AgentMayNot("promote an artifact others can see")),
        _ if !agent => {
            if action == Action::Restore && a.is_none() {
                return Err(Refusal::Missing);
            }
            Ok(Effective::Allowed)
        }
        Action::SetVisibility => Err(Refusal::AgentMayNot("change who sees an artifact")),
        Action::Share | Action::Unshare => Err(Refusal::AgentMayNot("manage share links")),
        Action::Domains => Err(Refusal::AgentMayNot("manage domains")),
        Action::Delete | Action::Restore => {
            Err(Refusal::AgentMayNot("delete or restore artifacts"))
        }
        Action::ResolveComment => Err(Refusal::AgentMayNot("resolve comments")),
    }
}

#[cfg(test)]
mod tests {
    use super::super::SiteSlug;
    use super::*;

    fn art(vis: Visibility, deleted: bool) -> Artifact {
        Artifact {
            slug: SiteSlug::new("x").unwrap(),
            title: "X".into(),
            description: String::new(),
            visibility: vis,
            live: None,
            preview: None,
            latest: 0,
            created_at: 0,
            updated_at: 0,
            deleted_at: deleted.then_some(1),
            public_versions: Vec::new(),
        }
    }

    #[test]
    fn the_matrix() {
        let agent = Publisher::Agent {
            machine: "box".into(),
        };
        let private = art(Visibility::Private, false);
        let public = art(Visibility::Public, false);
        let gone = art(Visibility::Private, true);
        let live = Action::Publish(Target::Live);
        for by in [Publisher::Owner, Publisher::Cli] {
            assert_eq!(
                may(&by, live, Some(&public), 3),
                Ok(Effective::Publish(Target::Live))
            );
            for a in [
                Action::SetVisibility,
                Action::Share,
                Action::Unshare,
                Action::Domains,
                Action::Delete,
                Action::Promote,
                Action::ResolveComment,
            ] {
                assert_eq!(
                    may(&by, a, Some(&public), 1),
                    Ok(Effective::Allowed),
                    "{a:?}"
                );
            }
            assert_eq!(
                may(&by, Action::Restore, Some(&gone), 0),
                Ok(Effective::Allowed)
            );
        }
        // An agent's publish lands live only where nobody else looks.
        assert_eq!(
            may(&agent, live, None, 0),
            Ok(Effective::Publish(Target::Live))
        );
        assert_eq!(
            may(&agent, live, Some(&private), 0),
            Ok(Effective::Publish(Target::Live))
        );
        assert_eq!(
            may(&agent, live, Some(&private), 1),
            Ok(Effective::Publish(Target::Preview))
        );
        assert_eq!(
            may(&agent, live, Some(&public), 0),
            Ok(Effective::Publish(Target::Preview))
        );
        assert_eq!(
            may(&agent, Action::Promote, Some(&private), 0),
            Ok(Effective::Allowed)
        );
        assert!(may(&agent, Action::Promote, Some(&public), 0).is_err());
        assert!(may(&agent, Action::Promote, Some(&private), 2).is_err());
        assert_eq!(
            may(&agent, Action::Comment, Some(&public), 2),
            Ok(Effective::Allowed)
        );
        for a in [
            Action::SetVisibility,
            Action::Share,
            Action::Unshare,
            Action::Domains,
            Action::Delete,
            Action::ResolveComment,
        ] {
            assert!(may(&agent, a, Some(&private), 0).is_err(), "{a:?}");
        }
        assert!(may(&agent, Action::Restore, Some(&gone), 0).is_err());
        // Deleted and missing artifacts.
        assert_eq!(
            may(&Publisher::Owner, live, Some(&gone), 0),
            Err(Refusal::Deleted)
        );
        assert_eq!(
            may(&Publisher::Owner, Action::Promote, None, 0),
            Err(Refusal::Missing)
        );
        assert_eq!(
            may(&Publisher::Owner, Action::Restore, None, 0),
            Err(Refusal::Missing)
        );
    }
}
