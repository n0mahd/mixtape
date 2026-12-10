//! A list of skill names that are off, in a settings file that allows comments: Gemini
//! CLI's `skills.disabled` in `~/.gemini/settings.json` and Copilot CLI's
//! `disabledSkills` in `~/.copilot/settings.json`.
//!
//! Both agents rewrite the file themselves when a skill is switched in their own UI, and
//! neither keeps a comment on a list item where it was (Gemini moves it to another item,
//! Copilot drops every comment), so a `// mixtape:` mark can't say which names are Mixtape's.
//! Mixtape lists them under its own top-level key instead, which both keep, as for Pi. The
//! file is edited in place ([`crate::jsonc`]), so the owner's comments and layout stay.
//! A name counts as Mixtape's only while it is in that list and in the agent's list too.

use std::collections::BTreeSet;

use crate::change::shape;
use crate::jsonc::{
    self, Member, NewMember, Object, finish_blank_or_bare, indent_unit, load_or_empty,
    nested_array_member, prune_empty_path, quoted, root_object, walk_objects,
};
use crate::{Change, FormatError};

/// Where one agent keeps the names.
pub(super) struct Listed {
    /// Keys from the top level down to the list.
    pub path: &'static [&'static str],
    /// Mixtape's own top-level key: the names it put in the list.
    pub record: &'static str,
    /// The agent matches names in any letter case (both do: Gemini's `setDisabledSkills`
    /// lowercases them, and Copilot says so in its help).
    pub any_case: bool,
}

pub(super) const GEMINI: Listed = Listed {
    path: &["skills", "disabled"],
    record: "mixtape:skills",
    any_case: true,
};

pub(super) const COPILOT: Listed = Listed {
    path: &["disabledSkills"],
    record: "mixtape:disabledSkills",
    any_case: true,
};

/// The strings of an array member, or a shape error naming `at`.
fn strings(m: &Member, at: &str) -> Result<Vec<String>, FormatError> {
    let list = m
        .value
        .as_array()
        .ok_or_else(|| shape(at, "a list of skill names"))?;
    list.members
        .iter()
        .map(|i| i.value.as_str().map(str::to_owned))
        .collect::<Option<_>>()
        .ok_or_else(|| shape(at, "a list of skill names"))
}

/// What the file holds now: the agent's list and Mixtape's record.
struct Found {
    list: Vec<String>,
    record: Vec<String>,
}

fn read(spec: &Listed, text: &str) -> Result<Found, FormatError> {
    let parsed = jsonc::parse(text)?;
    let root = root_object(&parsed)?;
    let (leaf_key, parents) = spec.path.split_last().expect("a path");
    let chain = walk_objects(root, parents)?;
    let list = if chain.len() == parents.len() {
        let holder = chain.last().map_or(root, |(_, o)| o);
        match holder.get(leaf_key) {
            Some(m) => strings(m, &spec.path.join("."))?,
            None => Vec::new(),
        }
    } else {
        Vec::new()
    };
    let record = match root.get(spec.record) {
        Some(m) => strings(m, spec.record)?,
        None => Vec::new(),
    };
    Ok(Found { list, record })
}

/// Adds `name` to the list, making the list (and the objects above it) when missing.
fn add(spec: &Listed, text: &str, name: &str) -> Result<String, FormatError> {
    let parsed = jsonc::parse(text)?;
    let root = root_object(&parsed)?;
    let (leaf_key, parents) = spec.path.split_last().expect("a path");
    let chain = walk_objects(root, parents)?;
    let holder = chain.last().map_or(root, |(_, o)| o);
    if chain.len() == parents.len()
        && let Some(m) = holder.get(leaf_key)
    {
        let array = m
            .value
            .as_array()
            .ok_or_else(|| shape(&spec.path.join("."), "a list of skill names"))?;
        return Ok(jsonc::append_members(
            text,
            array,
            &[NewMember {
                body: quoted(name),
                note: None,
            }],
        ));
    }
    let unit = indent_unit(text);
    let body = nested_array_member(&spec.path[chain.len()..], &quoted(name), &unit);
    Ok(jsonc::append_members(
        text,
        holder,
        &[NewMember { body, note: None }],
    ))
}

/// Removes the last item that is exactly `name`, and the list and the objects above it
/// when that leaves them empty.
fn remove(spec: &Listed, text: &str, name: &str) -> Result<String, FormatError> {
    let parsed = jsonc::parse(text)?;
    let root = root_object(&parsed)?;
    let (leaf_key, parents) = spec.path.split_last().expect("a path");
    let chain = walk_objects(root, parents)?;
    if chain.len() != parents.len() {
        return Ok(text.to_owned());
    }
    let holder: &Object = chain.last().map_or(root, |(_, o)| o);
    let Some(array) = holder.get(leaf_key).and_then(|m| m.value.as_array()) else {
        return Ok(text.to_owned());
    };
    let Some(at) = array
        .members
        .iter()
        .rposition(|m| m.value.as_str() == Some(name))
    else {
        return Ok(text.to_owned());
    };
    let mut out = jsonc::remove_member(text, array, at);
    prune_empty_path(&mut out, spec.path)?;
    Ok(out)
}

/// Writes Mixtape's record: the names it put in the list, or no key when there are none.
fn set_record(spec: &Listed, text: &str, names: &BTreeSet<String>) -> Result<String, FormatError> {
    let parsed = jsonc::parse(text)?;
    let root = root_object(&parsed)?;
    let mut out = match root.position(spec.record) {
        Some(i) => jsonc::remove_member(text, root, i),
        None => text.to_owned(),
    };
    if !names.is_empty() {
        let parsed = jsonc::parse(&out)?;
        let root = root_object(&parsed)?;
        let list = names
            .iter()
            .map(|n| quoted(n))
            .collect::<Vec<_>>()
            .join(", ");
        out = jsonc::append_members(
            &out,
            root,
            &[NewMember {
                body: format!("{}: [{list}]", quoted(spec.record)),
                note: None,
            }],
        );
    }
    Ok(out)
}

pub(super) fn render(
    spec: &Listed,
    current: Option<&[u8]>,
    off: &BTreeSet<String>,
) -> Result<Change, FormatError> {
    let (original, mut text, blank) = load_or_empty(current)?;
    let found = read(spec, &text)?;
    let same = |a: &str, b: &str| {
        if spec.any_case {
            a.eq_ignore_ascii_case(b)
        } else {
            a == b
        }
    };
    let ours: BTreeSet<String> = found
        .record
        .iter()
        .filter(|n| found.list.iter().any(|e| e == *n))
        .cloned()
        .collect();
    let mut kept = BTreeSet::new();
    for name in &ours {
        if off.contains(name) {
            kept.insert(name.clone());
        } else {
            text = remove(spec, &text, name)?;
        }
    }
    for name in off {
        if !ours.contains(name) && !found.list.iter().any(|e| same(e, name)) {
            text = add(spec, &text, name)?;
            kept.insert(name.clone());
        }
    }
    let recorded: BTreeSet<String> = found.record.iter().cloned().collect();
    if kept != recorded {
        text = set_record(spec, &text, &kept)?;
    }

    finish_blank_or_bare(&original, text, blank)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn names(list: &[&str]) -> BTreeSet<String> {
        list.iter().map(|s| (*s).to_owned()).collect()
    }

    fn run(spec: &Listed, text: &str, off: &[&str]) -> String {
        match render(spec, Some(text.as_bytes()), &names(off)).unwrap() {
            Change::Write(b) => String::from_utf8(b).unwrap(),
            Change::Unchanged => text.to_owned(),
            Change::Remove => String::new(),
        }
    }

    #[test]
    fn a_new_file_gets_the_nested_list_and_the_record() {
        let Change::Write(b) = render(&GEMINI, None, &names(&["pdf"])).unwrap() else {
            panic!()
        };
        let text = String::from_utf8(b).unwrap();
        assert_eq!(
            text,
            "{\n  \"skills\": {\n    \"disabled\": [\n      \"pdf\"\n    ]\n  },\n  \"mixtape:skills\": [\"pdf\"]\n}\n"
        );
        assert_eq!(
            render(&GEMINI, Some(text.as_bytes()), &names(&[])).unwrap(),
            Change::Remove
        );
    }

    #[test]
    fn nothing_off_and_no_file_writes_nothing() {
        assert_eq!(
            render(&COPILOT, None, &BTreeSet::new()).unwrap(),
            Change::Unchanged
        );
    }

    #[test]
    fn an_owner_entry_in_another_case_is_the_owners() {
        let text = "{\n  \"disabledSkills\": [\"PDF\"]\n}\n";
        assert_eq!(run(&COPILOT, text, &["pdf"]), text);
        let gemini = "{\n  \"skills\": {\"disabled\": [\"PDF\"]}\n}\n";
        assert_eq!(run(&GEMINI, gemini, &["pdf"]), gemini);
    }

    #[test]
    fn a_list_of_something_else_is_refused() {
        let text = "{\"disabledSkills\": \"pdf\"}";
        assert!(render(&COPILOT, Some(text.as_bytes()), &names(&["x"])).is_err());
    }
}
