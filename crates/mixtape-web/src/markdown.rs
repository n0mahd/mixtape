//! The only place untrusted markdown becomes HTML.

use std::collections::HashSet;

use mixtape_core::untrusted::{Markdown, Untrusted};
use pulldown_cmark::{Options, Parser, html};

/// Renders markdown and sanitises the result. `[[name]]` links become links to the
/// memory page of that name when one exists.
#[must_use]
pub fn render(source: &Untrusted<Markdown>, memory_names: &HashSet<&str>) -> String {
    let text = link_wiki_names(source.raw().as_str(), memory_names);
    to_clean_html(&text)
}

/// An artifact's Markdown file as sanitised HTML: no wiki links, relative links kept.
#[must_use]
pub fn render_artifact(text: &str) -> String {
    to_clean_html(text)
}

/// Renders an editor's markdown text for the live Preview tab.
///
/// Strips a valid YAML frontmatter block (`---\n...\n---\n`) so skills, subagents and
/// memory notes preview the same markdown body their detail pages show, with `[[name]]`
/// wiki links resolved and the HTML sanitised through `ammonia`.
#[must_use]
pub fn render_preview(raw: &str, memory_names: &HashSet<&str>) -> String {
    let body = match mixtape_core::catalog::split_frontmatter(raw) {
        Ok((_, body)) => body,
        Err(_) => raw,
    };
    if body.trim().is_empty() {
        return String::new();
    }
    render(&Untrusted::new(Markdown(body.to_owned())), memory_names)
}

fn to_clean_html(text: &str) -> String {
    let mut options = Options::empty();
    options.insert(Options::ENABLE_TABLES);
    options.insert(Options::ENABLE_STRIKETHROUGH);
    options.insert(Options::ENABLE_TASKLISTS);
    let mut out = String::with_capacity(text.len() * 3 / 2);
    html::push_html(&mut out, Parser::new_ext(text, options));
    ammonia::Builder::default()
        .link_rel(Some("noopener noreferrer"))
        .url_relative(ammonia::UrlRelative::PassThrough)
        .clean(&out)
        .to_string()
}

fn link_wiki_names(text: &str, names: &HashSet<&str>) -> String {
    let mut out = String::with_capacity(text.len());
    let mut rest = text;
    while let Some(start) = rest.find("[[") {
        out.push_str(&rest[..start]);
        let after = &rest[start + 2..];
        match after.find("]]") {
            Some(end) if linkable(after[..end].trim(), names) => {
                let name = after[..end].trim();
                out.extend(["[", name, "](/memory/", name, ")"]);
                rest = &after[end + 2..];
            }
            Some(_) => {
                out.push_str("[[");
                rest = after;
            }
            // No closing `]]` anywhere after this: nothing more can link.
            None => {
                out.push_str("[[");
                out.push_str(after);
                return out;
            }
        }
    }
    out.push_str(rest);
    out
}

/// Only plain names become links, so a page name can't inject markdown.
fn linkable(name: &str, names: &HashSet<&str>) -> bool {
    !name.is_empty()
        && name
            .bytes()
            .all(|b| b.is_ascii_alphanumeric() || matches!(b, b'-' | b'_' | b'.'))
        && names.contains(name)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn md(s: &str) -> Untrusted<Markdown> {
        Untrusted::new(Markdown(s.to_owned()))
    }

    #[test]
    fn strips_scripts_and_handlers() {
        let html = render(
            &md(
                "# Hi\n<script>alert(1)</script>\n<img src=x onerror=alert(1)>\n\n[x](javascript:alert(1))",
            ),
            &HashSet::new(),
        );
        assert!(html.contains("<h1>Hi</h1>"));
        for bad in ["<script", "onerror", "href=\"javascript"] {
            assert!(!html.contains(bad), "{bad} in {html}");
        }
    }

    #[test]
    fn unclosed_brackets_stay_fast() {
        let hostile = "[[".repeat(500_000);
        let start = std::time::Instant::now();
        let html = render(&md(&hostile), &HashSet::from(["x"]));
        assert!(html.len() >= hostile.len());
        assert!(start.elapsed().as_secs() < 2, "took {:?}", start.elapsed());
    }

    #[test]
    fn links_known_memory_pages_only() {
        let names = HashSet::from(["known"]);
        let html = render(&md("See [[known]] and [[unknown]]."), &names);
        assert!(
            html.contains(r#"<a href="/memory/known" rel="noopener noreferrer">known</a>"#),
            "{html}"
        );
        assert!(html.contains("[[unknown]]"));
    }

    #[test]
    fn preview_strips_frontmatter_and_sanitises() {
        let names = HashSet::from(["deploy"]);
        let raw = "---\nname: demo\ndescription: A demo\n---\n# Title\n\nSee [[deploy]] and <script>alert(1)</script>.\n";
        let html = render_preview(raw, &names);
        assert!(html.contains("<h1>Title</h1>"), "{html}");
        assert!(!html.contains("description: A demo"), "{html}");
        assert!(!html.contains("<script"), "{html}");
        assert!(
            html.contains(r#"<a href="/memory/deploy" rel="noopener noreferrer">deploy</a>"#),
            "{html}"
        );
        assert_eq!(render_preview("---\nname: only\n---\n   \n", &names), "");
        let unclosed = "---\nname: draft\n# Still typing\n";
        assert!(render_preview(unclosed, &names).contains("Still typing"));
    }
}
