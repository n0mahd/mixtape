//! A small, conservative minifier for the hub's own stylesheets and scripts, run at build
//! time by `crates/mixtape-web/build.rs` and `crates/mixtape-client/build.rs` (included
//! with `#[path]`), so the readable files stay as they are in git.
//!
//! CSS: comments go, whitespace runs become one space or none where no token needs it,
//! and the last `;` of a block goes. Strings are copied untouched.
//! JS: blank lines, whole-line `//` comments and each line's indentation go; every other
//! line is kept as it is, line breaks included, so automatic semicolon insertion reads the
//! script exactly as before. Inside a template literal that spans lines nothing changes.

/// Characters a space next to which never changes what CSS means.
fn css_tight(c: char) -> bool {
    matches!(c, '{' | '}' | ';' | ',' | '>')
}

/// The stylesheet with comments and needless whitespace taken out.
pub fn css(src: &str) -> String {
    let mut out = String::with_capacity(src.len());
    let mut chars = src.chars().peekable();
    let mut space = false;
    while let Some(c) = chars.next() {
        if c == '/' && chars.peek() == Some(&'*') {
            chars.next();
            let mut prev = '\0';
            for d in chars.by_ref() {
                if prev == '*' && d == '/' {
                    break;
                }
                prev = d;
            }
            space = true;
            continue;
        }
        if c.is_whitespace() {
            space = true;
            continue;
        }
        if space {
            space = false;
            let last = out.chars().last();
            // After ':' only a value follows ("color: red"); before ':' the space can be a
            // descendant combinator (".a :hover"), so it stays.
            if let Some(l) = last
                && !css_tight(l)
                && !css_tight(c)
                && l != ':'
                && l != '('
                && c != ')'
            {
                out.push(' ');
            }
        }
        if c == '}' && out.ends_with(';') {
            out.pop();
        }
        out.push(c);
        if c == '"' || c == '\'' {
            let mut escaped = false;
            for d in chars.by_ref() {
                out.push(d);
                if escaped {
                    escaped = false;
                } else if d == '\\' {
                    escaped = true;
                } else if d == c {
                    break;
                }
            }
        }
    }
    out
}

/// The script without blank lines, whole-line `//` comments or indentation.
pub fn js(src: &str) -> String {
    let mut out = String::with_capacity(src.len());
    let mut in_template = false;
    for line in src.lines() {
        if in_template {
            out.push_str(line);
            out.push('\n');
        } else {
            let t = line.trim();
            if t.is_empty() || t.starts_with("//") {
                continue;
            }
            out.push_str(t);
            out.push('\n');
        }
        // A line with an odd number of backticks opens or closes a template literal.
        let ticks = line.matches('`').count() - line.matches("\\`").count();
        if ticks % 2 == 1 {
            in_template = !in_template;
        }
    }
    out
}
