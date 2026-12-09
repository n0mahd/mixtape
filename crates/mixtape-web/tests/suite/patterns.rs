//! Every `pattern="…"` in the templates must compile as the browser compiles it: with the
//! `v` flag, where a character class may not hold an unescaped `-` at either end, nor
//! `(`, `)`, `[`, `{`, `}`, `/` or `|`. A pattern that doesn't compile is dropped with a
//! console error, and the field is no longer checked at all (the publish sheet's slug
//! once was).

use std::path::Path;

/// The first thing in `pattern` the `v` flag refuses, if any.
fn v_flag_problem(pattern: &str) -> Option<String> {
    let chars: Vec<char> = pattern.chars().collect();
    let mut i = 0;
    while i < chars.len() {
        match chars[i] {
            '\\' => i += 2,
            '[' => {
                let start = i + 1 + usize::from(chars.get(i + 1) == Some(&'^'));
                let mut j = start;
                while j < chars.len() && chars[j] != ']' {
                    if chars[j] == '\\' {
                        j += 2;
                        continue;
                    }
                    if matches!(chars[j], '(' | ')' | '[' | '{' | '}' | '/' | '|') {
                        return Some(format!("an unescaped {:?} in a class", chars[j]));
                    }
                    let at_end = chars.get(j + 1) == Some(&']');
                    if chars[j] == '-' && (j == start || at_end) {
                        return Some("an unescaped - at the edge of a class".to_owned());
                    }
                    j += 1;
                }
                i = j + 1;
            }
            _ => i += 1,
        }
    }
    None
}

#[test]
fn every_template_pattern_compiles_with_the_v_flag() {
    let dir = Path::new(env!("CARGO_MANIFEST_DIR")).join("templates");
    let mut seen = 0;
    let mut bad = Vec::new();
    for entry in std::fs::read_dir(&dir).expect("templates folder") {
        let path = entry.expect("entry").path();
        let text = std::fs::read_to_string(&path).expect("template");
        for rest in text.split(" pattern=\"").skip(1) {
            let pattern = rest.split('"').next().unwrap_or_default();
            seen += 1;
            if let Some(why) = v_flag_problem(pattern) {
                bad.push(format!("{}: {pattern}: {why}", path.display()));
            }
        }
    }
    assert!(seen > 0, "no pattern attributes found: the scan is broken");
    assert!(
        bad.is_empty(),
        "patterns the browser drops:\n{}",
        bad.join("\n")
    );
}

#[test]
fn the_check_knows_what_the_v_flag_refuses() {
    assert!(v_flag_problem("[a-z0-9](?:[a-z0-9-]*[a-z0-9])?").is_some());
    assert!(v_flag_problem("[-a-z]").is_some());
    assert!(v_flag_problem("[a|b]").is_some());
    assert!(v_flag_problem("[a-z0-9](?:[a-z0-9\\-]*[a-z0-9])?").is_none());
    assert!(v_flag_problem("[A-Za-z0-9_\\-][A-Za-z0-9._\\-]*").is_none());
    assert!(v_flag_problem("(a|b)-[0-9]+").is_none());
}
