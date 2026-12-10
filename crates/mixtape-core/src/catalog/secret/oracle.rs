//! The key detector's line checks as they were before their fast paths: no pre-checks, no
//! shortcuts. Test-only. `super::tests` holds the live code to this, output for output, on
//! the repo's own files and on generated text seeded with every trigger the checks look
//! for. A fast path that changes one answer fails there. Change a check here and in
//! `super` together.

#![allow(clippy::pedantic)]

use super::{
    Bare, auth_tuple, bot_token, command_credential, expansion_default, known_token,
    password_in_url, private_key_block, scheme_literal, secret_key_name, typed, value_after,
    webhook_url, words,
};

/// [`super::secret_lines`] without its fast paths.
pub(crate) fn secret_lines(text: &str) -> Vec<usize> {
    // In a shell script, `$name` inside double quotes is an expansion, not a literal.
    let shell = text.lines().next().is_some_and(|l| {
        l.starts_with("#!")
            && ["sh", "bash", "zsh", "dash", "ksh"]
                .iter()
                .any(|s| l.split(['/', ' ']).any(|w| w == *s))
    });
    let lines: Vec<&str> = text.lines().collect();
    let mut found: Vec<usize> = (0..lines.len())
        .filter(|&i| private_key_block(lines[i], lines.get(i + 1).copied()))
        .map(|i| i + 1)
        .collect();
    found.extend(
        logical_lines(text)
            .into_iter()
            .filter(|(_, l)| secret_in_line(l, shell))
            .map(|(n, _)| n),
    );
    found.sort_unstable();
    found.dedup();
    found
}

/// The lines of `text` with their numbers, a string continued on the next line
/// (`("abc"` then `"def")`) joined to its first line, and strings joined by `+` read as one.
fn logical_lines(text: &str) -> Vec<(usize, String)> {
    let mut out: Vec<(usize, String)> = Vec::new();
    let mut open = false;
    for (i, raw) in text.lines().enumerate() {
        let line = raw.trim_end_matches('\r');
        let t = line.trim_start();
        let continues = open && t.starts_with(['"', '\'']);
        if continues && let Some((_, last)) = out.last_mut() {
            let q = t.chars().next().unwrap_or('"');
            if last.ends_with(q) {
                last.pop();
                last.push_str(&t[1..]);
            } else {
                last.push_str(t);
            }
        } else {
            out.push((i + 1, line.to_owned()));
        }
        open = out.last().is_some_and(|(_, l)| {
            let l = l.trim_end();
            l.ends_with(['"', '\'']) && l.contains('(') && !l.contains(')')
        });
    }
    for (_, l) in &mut out {
        for joint in ["\" + \"", "' + '", "\"+\"", "'+'"] {
            *l = l.replace(joint, "");
        }
    }
    out
}

fn secret_in_line(line: &str, shell: bool) -> bool {
    let t = line.trim_start();
    let comment = (t.starts_with('#') && !t.starts_with("#!"))
        || t.starts_with("//")
        || t.starts_with("/*")
        || t.starts_with("* ")
        || t.starts_with("-- ");
    // A key's own shape counts anywhere, comments and prose included.
    let shaped =
        webhook_url(line) || bot_token(line) || token_words(line).any(|w| known_token(w) || jwt(w));
    if shaped || comment {
        return shaped;
    }
    password_in_url(line)
        || expansion_default(line, shell)
        || scheme_literal(line)
        || command_credential(line)
        || auth_tuple(line, shell)
        || assigned_literal(line, shell)
}

/// The words of a line a token is made of, without the names of variables (`$npm_x`).
fn token_words(line: &str) -> impl Iterator<Item = &str> {
    let b = line.as_bytes();
    let mut words = Vec::new();
    let mut start = None;
    for (i, c) in line
        .char_indices()
        .chain(std::iter::once((line.len(), ' ')))
    {
        let part = c.is_ascii_alphanumeric() || matches!(c, '_' | '-' | '.');
        match (part, start) {
            (true, None) => start = Some(i),
            (false, Some(s)) => {
                let variable =
                    s > 0 && (b[s - 1] == b'$' || (b[s - 1] == b'{' && s > 1 && b[s - 2] == b'$'));
                if !variable {
                    words.push(&line[s..i]);
                }
                start = None;
            }
            _ => {}
        }
    }
    words.into_iter()
}

/// A JSON web token: three base64url parts, the first a JSON header.
fn jwt(token: &str) -> bool {
    let parts: Vec<&str> = token.split('.').collect();
    parts.len() == 3
        && token.starts_with("eyJ")
        && parts.iter().all(|p| {
            p.len() >= 4
                && p.chars()
                    .all(|c| c.is_ascii_alphanumeric() || c == '-' || c == '_')
        })
}

/// A literal assigned to a key-named name: quoted (`API_KEY = "…"`, `"token": "…"`,
/// `password: str = "…"`), unquoted shell-style (`NAME=value`) or as YAML (`api_key: v`),
/// in a header written in a string (`"X-Api-Key: v"`), or as a fallback default
/// (`os.getenv("PW", "…")`, `process.env.X || "…"`).
fn assigned_literal(line: &str, shell: bool) -> bool {
    let b = line.as_bytes();
    let ident = |c: u8| c.is_ascii_alphanumeric() || matches!(c, b'_' | b'-');
    let first_word = line.trim_start().trim_start_matches("- ");
    let mut i = 0;
    while i < b.len() {
        if !ident(b[i]) {
            i += 1;
            continue;
        }
        let start = i;
        while i < b.len() && ident(b[i]) {
            i += 1;
        }
        let name = &line[start..i];
        if !secret_key_name(name) {
            continue;
        }
        let words = words(name);
        let opened = start > 0 && matches!(b[start - 1], b'"' | b'\'');
        let mut j = i;
        let closed = matches!(b.get(j), Some(b'"' | b'\''));
        if closed {
            j += 1;
            // A subscript: `os.environ["X_API_KEY"] = …`, `headers[ 'X-Api-Key' ] = …`.
            let mut k = j;
            while matches!(b.get(k), Some(b' ' | b'\t')) {
                k += 1;
            }
            if b.get(k) == Some(&b']') {
                j = k + 1;
            }
        }
        let spaced = matches!(b.get(j), Some(b' ' | b'\t'));
        while matches!(b.get(j), Some(b' ' | b'\t')) {
            j += 1;
        }
        let (op, at) = match (b.get(j), b.get(j + 1)) {
            (Some(b'='), Some(b'=')) | (Some(b':'), Some(b':')) => continue,
            (Some(b':'), Some(b'=')) => (2, j),
            (Some(b'='), _) if j > 0 && matches!(b[j - 1], b'!' | b'<' | b'>') => continue,
            (Some(b'=' | b':'), _) => (1, j),
            _ => continue,
        };
        // `password: str = "…"`: a type between the name and `=`.
        let (op, at) = match typed(line, at, op) {
            Some(eq) => (1, eq),
            None => (op, at),
        };
        let colon = b[at] == b':';
        let header = colon && opened && !closed;
        let yaml = colon && !opened && first_word.starts_with(name);
        let shell_style = !spaced && b[at] == b'=';
        let bare = if yaml {
            Bare::Yaml
        } else if shell_style {
            Bare::Shell
        } else {
            Bare::None
        };
        if value_after(line, at + op, shell, &words, (bare, header)) {
            return true;
        }
    }
    false
}
