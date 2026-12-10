//! The build-time minifier (`build/minify.rs`) takes out only comments and whitespace that
//! carry no meaning, checked on table cases and on the hub's real files.

#[allow(clippy::module_inception)]
#[path = "../../build/minify.rs"]
mod minify;

const STATIC: &str = concat!(env!("CARGO_MANIFEST_DIR"), "/static/");

fn read(name: &str) -> String {
    std::fs::read_to_string(format!("{STATIC}{name}")).unwrap()
}

#[test]
fn css_keeps_every_token_and_the_spaces_that_mean_something() {
    for (src, want) in [
        ("a { color: red; }", "a{color:red}"),
        (".a :hover { x: y }", ".a :hover{x:y}"),
        ("/* note */ .a > .b , .c { m: 0 1px }", ".a>.b,.c{m:0 1px}"),
        (
            "@media (max-width: 720px) and (hover: none) { a { b: c } }",
            "@media (max-width:720px) and (hover:none){a{b:c}}",
        ),
        (
            "a { width: calc(100% - 2px); }",
            "a{width:calc(100% - 2px)}",
        ),
        (
            "a::after { content: \"/* x */ ; }\"; }",
            "a::after{content:\"/* x */ ; }\"}",
        ),
        ("a { content: 'it\\'s  here' }", "a{content:'it\\'s  here'}"),
        (
            "a { font: 400 13px/1.5 var(--ui), sans-serif }",
            "a{font:400 13px/1.5 var(--ui),sans-serif}",
        ),
    ] {
        assert_eq!(minify::css(src), want, "{src}");
    }
}

/// The stylesheet with every comment and whitespace character outside strings removed:
/// what a minifier may change nothing in.
fn css_tokens(src: &str) -> String {
    let mut out = String::new();
    let mut chars = src.chars().peekable();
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
        } else if c == ';' && {
            let rest: String = chars.clone().collect();
            rest.trim_start().starts_with('}')
        } {
        } else if !c.is_whitespace() {
            out.push(c);
            if c == '"' || c == '\'' {
                for d in chars.by_ref() {
                    out.push(d);
                    if d == c {
                        break;
                    }
                }
            }
        }
    }
    out
}

#[test]
fn the_real_stylesheets_lose_only_comments_and_spaces() {
    for name in ["mixtape.css", "optimistic.css"] {
        let src = read(name);
        let small = minify::css(&src);
        assert!(
            small.len() * 10 < src.len() * 9,
            "{name} shrinks by a tenth"
        );
        assert_eq!(css_tokens(&small), css_tokens(&src), "{name}");
    }
}

#[test]
fn js_drops_comment_lines_and_indentation_only() {
    let src = "// head\n(function () {\n  var a = 1; // kept\n\n  // gone\n  var t = `x\n    // inside a template\n  y`;\n})();\n";
    assert_eq!(
        minify::js(src),
        "(function () {\nvar a = 1; // kept\nvar t = `x\n    // inside a template\n  y`;\n})();\n"
    );
}

#[test]
fn the_real_scripts_keep_every_code_line_in_order() {
    for name in [
        "mixtape.js",
        "passkey.js",
        "home-tip.js",
        "optimistic.js",
        "this-machine.js",
        "sw.js",
    ] {
        let src = read(name);
        let small = minify::js(&src);
        let code: Vec<&str> = src
            .lines()
            .map(str::trim)
            .filter(|l| !l.is_empty() && !l.starts_with("//"))
            .collect();
        assert_eq!(small.lines().collect::<Vec<_>>(), code, "{name}");
        assert!(small.len() < src.len(), "{name} shrinks");
    }
}
