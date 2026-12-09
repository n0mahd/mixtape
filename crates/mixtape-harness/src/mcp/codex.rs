//! Codex: `[mcp_servers.<name>]` tables in `~/.codex/config.toml`, with `command`, `args`
//! and an `[mcp_servers.<name>.env]` table.
//!
//! Mixtape's tables end their header line with the comment `# mixtape:<name>`, as its skill
//! switch tables in the same file do. Edited with `toml_edit`, so the owner's comments
//! and layout stay as they are; a table without the mark is the owner's and never touched.
//!
//! Codex drops those comments when it rewrites `[mcp_servers]` itself (`codex mcp add`;
//! checked on 0.172.0 with `e2e/lib/mcp-probe.mjs`), and drops any key it doesn't know, so
//! the mark can't be the only record. mixtaped also keeps a [`Known`] list: a table without
//! the mark still counts as Mixtape's when its name is listed and its command, arguments and
//! env are exactly what Mixtape wrote ([`super::fingerprint`]); its mark is then put back.
//! A table the owner changed reads as theirs.

use std::collections::BTreeSet;

use toml_edit::{Array, DocumentMut, Item, Table, value};

use super::{Known, McpEntry, McpRender, shape};
use crate::{Change, FormatError};

const KEY: &str = "mcp_servers";
const MARKER: &str = "# mixtape:";

fn mark(name: &str) -> String {
    format!(" {MARKER}{name}")
}

/// Whether the table under `name` is one Mixtape wrote.
fn is_ours(name: &str, item: &Item) -> bool {
    item.as_table().is_some_and(|t| {
        t.decor()
            .suffix()
            .and_then(|s| s.as_str())
            .is_some_and(|s| s.trim() == mark(name).trim())
    })
}

/// The fingerprint of a table as Codex holds it (see [`super::fingerprint`]).
fn fingerprint_of(name: &str, item: &Item) -> Option<String> {
    let t = item.as_table_like()?;
    // The whole table counts: one with a setting Mixtape doesn't write (`enabled`, a
    // timeout) was changed by the owner, so it is theirs.
    if t.iter()
        .any(|(k, _)| !matches!(k, "command" | "args" | "env"))
    {
        return None;
    }
    let command = t.get("command")?.as_str()?.to_owned();
    let args = t
        .get("args")
        .and_then(Item::as_array)
        .map_or_else(Vec::new, |a| {
            a.iter()
                .filter_map(|v| v.as_str().map(str::to_owned))
                .collect()
        });
    let env = t.get("env").and_then(Item::as_table_like).map_or_else(
        std::collections::BTreeMap::new,
        |e| {
            e.iter()
                .filter_map(|(k, v)| Some((k.to_owned(), v.as_str()?.to_owned())))
                .collect()
        },
    );
    let slug = mixtape_core::kernel::Slug::new(name).ok()?;
    Some(super::fingerprint(&McpEntry {
        name: slug,
        command,
        args,
        env,
        gateway: None,
    }))
}

/// Mixtape's by its mark, or by `known` when Codex dropped the mark.
fn ours_in(name: &str, item: &Item, known: &Known) -> bool {
    is_ours(name, item)
        || known
            .get(name)
            .is_some_and(|fps| fingerprint_of(name, item).is_some_and(|f| fps.contains(&f)))
}

fn table(s: &McpEntry) -> Table {
    let name = s.name.as_str();
    let mut t = Table::new();
    t.insert("command", value(s.command.as_str()));
    let args: Array = s.args.iter().map(String::as_str).collect();
    t.insert("args", value(args));
    if !s.env.is_empty() {
        let mut env = Table::new();
        for (k, v) in &s.env {
            env.insert(k, value(v.as_str()));
        }
        env.decor_mut().set_suffix(mark(name));
        t.insert("env", Item::Table(env));
    }
    t.decor_mut().set_suffix(mark(name));
    t
}

/// Whether a Mixtape table already says what `s` wants, ignoring layout.
fn same(t: &Table, s: &McpEntry) -> bool {
    let args: Option<Vec<&str>> = t
        .get("args")
        .and_then(Item::as_array)
        .and_then(|a| a.iter().map(|v| v.as_str()).collect());
    let env_ok = match t.get("env") {
        None => s.env.is_empty(),
        Some(Item::Table(env)) => {
            env.len() == s.env.len()
                && s.env
                    .iter()
                    .all(|(k, v)| env.get(k).and_then(Item::as_str) == Some(v.as_str()))
        }
        Some(_) => false,
    };
    let keys_ok = t
        .iter()
        .all(|(k, _)| matches!(k, "command" | "args" | "env"));
    keys_ok
        && t.get("command").and_then(Item::as_str) == Some(s.command.as_str())
        && args.is_some_and(|a| a.iter().copied().eq(s.args.iter().map(String::as_str)))
        && env_ok
}

/// One past the highest table position in the document, so new tables go at the end.
fn next_position(doc: &DocumentMut) -> isize {
    fn walk(t: &Table, max: &mut isize) {
        if let Some(p) = t.position() {
            *max = (*max).max(p);
        }
        for (_, item) in t {
            match item {
                Item::Table(sub) => walk(sub, max),
                Item::ArrayOfTables(a) => a.iter().for_each(|sub| walk(sub, max)),
                _ => {}
            }
        }
    }
    let mut max = 0;
    walk(doc.as_table(), &mut max);
    max + 1
}

fn place(t: &mut Table, at: &mut isize) {
    t.set_position(Some(*at));
    *at += 1;
    if let Some(Item::Table(env)) = t.get_mut("env") {
        env.set_position(Some(*at));
        *at += 1;
    }
}

pub(super) fn render(
    current: Option<&[u8]>,
    servers: &[McpEntry],
    leave: &BTreeSet<String>,
    known: &Known,
) -> Result<McpRender, FormatError> {
    let text = match current {
        Some(bytes) => std::str::from_utf8(bytes)?,
        None => "",
    };
    let mut doc: DocumentMut = text
        .parse()
        .map_err(|e| crate::change::toml_error(text, &e))?;
    match doc.get(KEY) {
        None | Some(Item::Table(_)) => {}
        Some(_) => return Err(shape(KEY, "[mcp_servers.<name>] tables")),
    }
    let mut at = next_position(&doc);
    if doc.get(KEY).is_none() {
        let mut t = Table::new();
        t.set_implicit(true);
        doc.insert(KEY, Item::Table(t));
    }
    let mcp = doc
        .get_mut(KEY)
        .and_then(Item::as_table_mut)
        .ok_or_else(|| shape(KEY, "a table"))?;

    let ours: Vec<String> = mcp
        .iter()
        .filter(|(k, item)| ours_in(k, item, known))
        .map(|(k, _)| k.to_owned())
        .collect();
    let mut hand_made = Vec::new();
    for name in &ours {
        match servers.iter().find(|s| s.name.as_str() == name) {
            Some(s) => {
                let Some(Item::Table(t)) = mcp.get_mut(name) else {
                    continue;
                };
                if !same(t, s) || !is_ours(name, &Item::Table(t.clone())) {
                    let mut fresh = table(s);
                    fresh
                        .decor_mut()
                        .set_prefix(t.decor().prefix().cloned().unwrap_or_default());
                    fresh.set_position(t.position());
                    if let (Some(Item::Table(env)), Some(Item::Table(old))) =
                        (fresh.get_mut("env"), t.get("env"))
                    {
                        env.set_position(old.position());
                    }
                    if let Some(Item::Table(env)) = fresh.get_mut("env")
                        && env.position().is_none()
                    {
                        env.set_position(Some(at));
                        at += 1;
                    }
                    *t = fresh;
                }
            }
            None if leave.contains(name) => {}
            None => {
                mcp.remove(name);
            }
        }
    }
    for s in servers {
        let name = s.name.as_str();
        if ours.iter().any(|n| n == name) {
            continue;
        }
        if mcp.contains_key(name) {
            hand_made.push(name.to_owned());
            continue;
        }
        let mut t = table(s);
        place(&mut t, &mut at);
        mcp.insert(name, Item::Table(t));
    }
    if mcp.is_empty() && mcp.is_implicit() {
        doc.remove(KEY);
    }

    let out = doc.to_string();
    let change = if out == text {
        Change::Unchanged
    } else if out.trim().is_empty() {
        Change::Remove
    } else {
        Change::Write(out.into_bytes())
    };
    Ok(McpRender { change, hand_made })
}

pub(super) fn managed_known(bytes: &[u8], known: &Known) -> Vec<String> {
    let Some(doc) = std::str::from_utf8(bytes)
        .ok()
        .and_then(|t| t.parse::<DocumentMut>().ok())
    else {
        return Vec::new();
    };
    doc.get(KEY)
        .and_then(Item::as_table)
        .map_or_else(Vec::new, |t| {
            t.iter()
                .filter(|(k, item)| ours_in(k, item, known))
                .map(|(k, _)| k.to_owned())
                .collect()
        })
}
