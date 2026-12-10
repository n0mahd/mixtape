//! `OpenCode`: `"permission": {"skill": {"<name>": "deny"}}` in `opencode.jsonc`.
//!
//! `OpenCode` reads its config as JSONC, so the owner's comments are kept: the file is
//! edited in place ([`crate::jsonc`]) and Mixtape's entries end with the comment
//! `// mixtape:<name>`. The last matching rule decides, so Mixtape adds its entries at the end
//! of `permission.skill`. `<name>` is the `name` in the skill's header, which Mixtape's
//! skills keep equal to their folder name.
//!
//! A file Mixtape creates starts with [`SKELETON`]: a comment saying Mixtape made it, and the
//! `$schema` line `OpenCode` would otherwise add itself. When Mixtape's entries go and only
//! that is left, the file goes too.

use std::collections::BTreeSet;

use crate::jsonc::{
    self, Member, NewMember, Object, append_at_object_path, load_or_skeleton, mixtape_note,
    prune_empty_path, quoted, root_object, walk_objects,
};
use crate::{Change, FormatError};

/// What a file Mixtape creates holds before any entry.
pub(crate) const SKELETON: &str = "// Mixtape made this file to switch skills off for OpenCode, \
and deletes it once nothing else is in it.\n{\n  \"$schema\": \"https://opencode.ai/config.json\"\n}\n";

const SKILL_PATH: &[&str] = &["permission", "skill"];

fn is_ours(text: &str, m: &Member) -> bool {
    m.value.as_str() == Some("deny") && m.note(text) == Some(mixtape_note(&m.key).as_str())
}

fn skill_object(parsed: &jsonc::Value) -> Result<Option<&Object>, FormatError> {
    let chain = walk_objects(root_object(parsed)?, SKILL_PATH)?;
    Ok((chain.len() == SKILL_PATH.len()).then(|| chain[1].1))
}

/// Removes the first of Mixtape's entries that shouldn't stay. False when there is none.
fn remove_one(text: &mut String, off: &BTreeSet<String>) -> Result<bool, FormatError> {
    let parsed = jsonc::parse(text)?;
    let Some(skill) = skill_object(&parsed)? else {
        return Ok(false);
    };
    let mut seen = BTreeSet::new();
    let stale = skill
        .members
        .iter()
        .position(|m| is_ours(text, m) && (!off.contains(&m.key) || !seen.insert(m.key.as_str())));
    match stale {
        Some(i) => {
            *text = jsonc::remove_member(text, skill, i);
            Ok(true)
        }
        None => Ok(false),
    }
}

/// Nothing but `{}` and whitespace.
fn is_empty_doc(text: &str) -> Result<bool, FormatError> {
    let parsed = jsonc::parse(text)?;
    Ok(parsed.as_object().is_some_and(|o| {
        o.is_bare(text) && text[..o.open].trim().is_empty() && text[o.close + 1..].trim().is_empty()
    }))
}

pub(super) fn render(
    current: Option<&[u8]>,
    off: &BTreeSet<String>,
) -> Result<Change, FormatError> {
    let original = load_or_skeleton(current, SKELETON)?;
    let mut text = original.clone();
    let mut removed = false;
    while remove_one(&mut text, off)? {
        removed = true;
    }
    if removed {
        prune_empty_path(&mut text, SKILL_PATH)?;
    }

    let parsed = jsonc::parse(&text)?;
    let skill = skill_object(&parsed)?;
    let missing: Vec<NewMember> = off
        .iter()
        .filter(|n| skill.is_none_or(|s| s.get(n).is_none()))
        .map(|n| NewMember {
            body: format!("{}: \"deny\"", quoted(n)),
            note: Some(mixtape_note(n)),
        })
        .collect();
    if !missing.is_empty() {
        text = append_at_object_path(&text, SKILL_PATH, &missing)?;
    }

    Ok(if text == original {
        Change::Unchanged
    } else if text == SKELETON || is_empty_doc(&text)? {
        Change::Remove
    } else {
        Change::Write(text.into_bytes())
    })
}
