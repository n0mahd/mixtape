/// The YAML block at the top of a markdown file, still unparsed. The filesystem adapter
/// parses it into the shapes this module defines.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub struct Frontmatter<'a>(pub &'a str);

#[derive(Debug, Clone, PartialEq, Eq, thiserror::Error)]
pub enum FrontmatterError {
    #[error("the file starts a frontmatter block (---) but never closes it")]
    Unclosed,
}

/// Splits `---\n<yaml>\n---\n<body>` into its frontmatter and body. A file that doesn't
/// start with `---` has no frontmatter and is all body.
///
/// # Errors
/// [`FrontmatterError::Unclosed`] if the opening `---` has no closing line.
pub fn split_frontmatter(text: &str) -> Result<(Option<Frontmatter<'_>>, &str), FrontmatterError> {
    let text = text.strip_prefix('\u{feff}').unwrap_or(text);
    let Some(rest) = text
        .strip_prefix("---\n")
        .or_else(|| text.strip_prefix("---\r\n"))
    else {
        return Ok((None, text));
    };
    let mut offset = 0;
    for line in rest.split_inclusive('\n') {
        if line.trim_end_matches(['\r', '\n']) == "---" {
            let body = &rest[offset + line.len()..];
            return Ok((Some(Frontmatter(&rest[..offset])), body));
        }
        offset += line.len();
    }
    Err(FrontmatterError::Unclosed)
}

#[cfg(test)]
mod tests {
    use super::*;

    type SplitCase<'a> = (
        &'a str,
        &'a str,
        Result<(Option<&'a str>, &'a str), FrontmatterError>,
    );

    #[test]
    fn split_frontmatter_cases() {
        const CASES: &[SplitCase<'_>] = &[
            (
                "basic",
                "---\nname: a\n---\n# Title\n",
                Ok((Some("name: a\n"), "# Title\n")),
            ),
            (
                "crlf_and_bom",
                "\u{feff}---\r\nname: a\r\n---\r\nbody",
                Ok((Some("name: a\r\n"), "body")),
            ),
            ("empty_block", "---\n---\n", Ok((Some(""), ""))),
            ("no_frontmatter", "# Hi\n---\n", Ok((None, "# Hi\n---\n"))),
            (
                "unclosed",
                "---\nname: a\n",
                Err(FrontmatterError::Unclosed),
            ),
            (
                "dashed_line_after_close",
                "---\na: 1\n---\nb\n---\n",
                Ok((Some("a: 1\n"), "b\n---\n")),
            ),
        ];
        for (name, input, want) in CASES {
            let want = want.clone().map(|(fm, body)| (fm.map(Frontmatter), body));
            assert_eq!(split_frontmatter(input), want, "case {name}");
        }
    }
}
