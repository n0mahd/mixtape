//! Built-in T3 Code themes carried by mixtaped: `Mixtape Light` and `Mixtape Dark`,
//! derived from Mixtape's Tactile Studio palette.
//!
//! Written read-only (`0444`) under `~/.local/share/mixtape/builtin-t3-themes/<slug>.json`
//! only on machines where T3 Code (`~/.t3`) is present and only when missing or this build
//! carries different bytes (an idle pass writes nothing, decision 0042). Linked into
//! `~/.t3/userdata/themes/<slug>.json`; if the knowledge repo provides its own
//! `t3/themes/mixtape-light.json` or `t3/themes/mixtape-dark.json`, the owner's theme wins.

use std::fs;
use std::io;
use std::path::{Path, PathBuf};

use crate::desired::Desired;

/// Built-in light theme slug (`mixtape-light.json`).
pub const LIGHT_SLUG: &str = "mixtape-light";

/// Built-in dark theme slug (`mixtape-dark.json`).
pub const DARK_SLUG: &str = "mixtape-dark";

/// This build's `Mixtape Light` T3 Code theme JSON.
pub const LIGHT_JSON: &str = include_str!("../assets/t3-themes/mixtape-light.json");

/// This build's `Mixtape Dark` T3 Code theme JSON.
pub const DARK_JSON: &str = include_str!("../assets/t3-themes/mixtape-dark.json");

/// All built-in T3 Code themes as `(slug, json)` pairs.
pub const THEMES: [(&str, &str); 2] = [(LIGHT_SLUG, LIGHT_JSON), (DARK_SLUG, DARK_JSON)];

/// The built-in theme file under `root` (`Paths::builtin_t3_themes`).
#[must_use]
pub fn file(root: &Path, slug: &str) -> PathBuf {
    root.join(format!("{slug}.json"))
}

/// Writes one built-in theme under `root` unless it is already there with these bytes.
/// Returns `true` when it wrote.
///
/// # Errors
/// The folder or file couldn't be written.
pub fn ensure_one(root: &Path, slug: &str, content: &str) -> io::Result<bool> {
    let path = file(root, slug);
    if fs::read(&path).is_ok_and(|b| b == content.as_bytes()) {
        return Ok(false);
    }
    fs::create_dir_all(root)?;
    crate::fsx::write_atomic(&path, content.as_bytes(), Some(0o444))?;
    Ok(true)
}

/// Adds built-in T3 Code themes to `desired` when `~/.t3` exists on this machine, unless
/// the owner's knowledge repo already supplies a theme with the same slug.
///
/// With `write`, files are written read-only under `root` first; without (`--dry-run`,
/// preview), nothing is written and the plan shows the links the next run makes.
pub fn add(
    home: &Path,
    root: &Path,
    desired: &mut Desired,
    write: bool,
    problems: &mut Vec<String>,
) {
    if !home.join(".t3").exists() {
        return;
    }
    for (slug, content) in THEMES {
        if desired.t3_themes.contains_key(slug) {
            continue;
        }
        if write && let Err(e) = ensure_one(root, slug, content) {
            problems.push(format!(
                "couldn't write the built-in {slug} T3 Code theme in {}: {e}",
                root.display()
            ));
            continue;
        }
        desired.t3_themes.insert(slug.to_owned(), file(root, slug));
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use mixtape_harness::t3::{THEME_COLOR_KEYS, is_valid_hex_color, validate_theme_json};
    use serde_json::Value;
    use std::os::unix::fs::PermissionsExt as _;

    fn parse_rgb(hex: &str) -> (f64, f64, f64) {
        let h = hex.strip_prefix('#').unwrap();
        assert_eq!(h.len(), 6, "expected 6-digit hex color: {hex}");
        let r = f64::from(u8::from_str_radix(&h[0..2], 16).unwrap()) / 255.0;
        let g = f64::from(u8::from_str_radix(&h[2..4], 16).unwrap()) / 255.0;
        let b = f64::from(u8::from_str_radix(&h[4..6], 16).unwrap()) / 255.0;
        (r, g, b)
    }

    fn relative_luminance(hex: &str) -> f64 {
        let linear = |c: f64| {
            if c <= 0.03928 {
                c / 12.92
            } else {
                ((c + 0.055) / 1.055).powf(2.4)
            }
        };
        let (r, g, b) = parse_rgb(hex);
        0.2126 * linear(r) + 0.7152 * linear(g) + 0.0722 * linear(b)
    }

    fn contrast_ratio(fg: &str, bg: &str) -> f64 {
        let l1 = relative_luminance(fg);
        let l2 = relative_luminance(bg);
        let (hi, lo) = if l1 >= l2 { (l1, l2) } else { (l2, l1) };
        (hi + 0.05) / (lo + 0.05)
    }

    #[test]
    fn builtin_themes_match_t3_schema_hex_colors_and_wcag_aa_contrast() {
        for (slug, raw, expected_name, expected_appearance) in [
            (LIGHT_SLUG, LIGHT_JSON, "Mixtape Light", "light"),
            (DARK_SLUG, DARK_JSON, "Mixtape Dark", "dark"),
        ] {
            validate_theme_json(raw).unwrap_or_else(|e| panic!("{slug} failed validation: {e}"));
            let v: Value = serde_json::from_str(raw).unwrap();
            assert_eq!(v["name"].as_str(), Some(expected_name));
            assert_eq!(v["appearance"].as_str(), Some(expected_appearance));
            let canvas = v["canvas"].as_str().unwrap();
            let accent = v["accent"].as_str().unwrap();
            assert!(is_valid_hex_color(canvas), "{slug} canvas: {canvas}");
            assert!(is_valid_hex_color(accent), "{slug} accent: {accent}");

            let colors = v["colors"].as_object().unwrap();
            assert_eq!(colors.len(), THEME_COLOR_KEYS.len(), "{slug} colors count");
            for key in THEME_COLOR_KEYS {
                let hex = colors
                    .get(key)
                    .and_then(Value::as_str)
                    .unwrap_or_else(|| panic!("{slug} missing color {key}"));
                assert!(is_valid_hex_color(hex), "{slug} {key}: {hex}");
            }

            // WCAG AA (>= 4.5:1) on every text/foreground vs background pair.
            let c = |k: &str| colors[k].as_str().unwrap();
            for (label, fg, bg) in [
                ("text/canvas", c("text"), canvas),
                ("accent/canvas", accent, canvas),
                ("error/canvas", c("error"), canvas),
                ("warning/canvas", c("warning"), canvas),
                (
                    "toolbarForeground/toolbar",
                    c("toolbarForeground"),
                    c("toolbar"),
                ),
                (
                    "sidebarForeground/sidebar",
                    c("sidebarForeground"),
                    c("sidebar"),
                ),
                (
                    "sidebarForeground/hover",
                    c("sidebarForeground"),
                    c("sidebarRowHover"),
                ),
                (
                    "sidebarForeground/active",
                    c("sidebarForeground"),
                    c("sidebarRowActive"),
                ),
                (
                    "sidebarForeground/selected",
                    c("sidebarForeground"),
                    c("sidebarRowSelected"),
                ),
                (
                    "codeForeground/codeBackground",
                    c("codeForeground"),
                    c("codeBackground"),
                ),
                (
                    "terminalForeground/terminalBackground",
                    c("terminalForeground"),
                    c("terminalBackground"),
                ),
                (
                    "terminalForeground/terminalSelection",
                    c("terminalForeground"),
                    c("terminalSelection"),
                ),
                (
                    "terminalCursor/terminalBackground",
                    c("terminalCursor"),
                    c("terminalBackground"),
                ),
            ] {
                let ratio = contrast_ratio(fg, bg);
                assert!(
                    ratio >= 4.5,
                    "{slug} {label} ({fg} on {bg}) contrast {ratio:.2} < 4.5"
                );
            }
        }
    }

    #[test]
    fn written_read_only_only_when_t3_present_and_owner_override_wins() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();
        let root = home.join(".local/share/mixtape/builtin-t3-themes");
        let mut problems = Vec::new();

        // Without ~/.t3, nothing is planned or written.
        let mut d = Desired::default();
        add(home, &root, &mut d, true, &mut problems);
        assert!(d.t3_themes.is_empty());
        assert!(!root.exists());

        // With ~/.t3, dry-run plans both without writing.
        fs::create_dir_all(home.join(".t3")).unwrap();
        let mut dry = Desired::default();
        add(home, &root, &mut dry, false, &mut problems);
        assert_eq!(dry.t3_themes[LIGHT_SLUG], file(&root, LIGHT_SLUG));
        assert_eq!(dry.t3_themes[DARK_SLUG], file(&root, DARK_SLUG));
        assert!(!root.exists());

        // Owner override for dark theme wins; only light is written to root.
        let mut overridden = Desired::default();
        let custom = home.join("store/t3/themes/mixtape-dark.json");
        overridden
            .t3_themes
            .insert(DARK_SLUG.to_owned(), custom.clone());
        add(home, &root, &mut overridden, true, &mut problems);
        assert_eq!(overridden.t3_themes[DARK_SLUG], custom);
        assert_eq!(overridden.t3_themes[LIGHT_SLUG], file(&root, LIGHT_SLUG));
        assert!(file(&root, LIGHT_SLUG).is_file());
        assert!(!file(&root, DARK_SLUG).exists());
        assert_eq!(
            fs::metadata(file(&root, LIGHT_SLUG))
                .unwrap()
                .permissions()
                .mode()
                & 0o777,
            0o444
        );
        // Second ensure writes nothing.
        assert!(!ensure_one(&root, LIGHT_SLUG, LIGHT_JSON).unwrap());
        assert!(problems.is_empty(), "{problems:?}");
    }
}
