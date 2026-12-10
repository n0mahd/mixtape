//! Built-in T3 Code themes carried by mxtp: dual-mode `Mixtape` (dark default with light
//! variant and Tactile Studio CSS), `Mixtape Light`, and `Mixtape Dark`.
//!
//! Added to [`Desired::t3_themes`] only on machines where T3 Code (`~/.t3`) is present;
//! if the knowledge repo provides its own `t3/themes/<slug>.json`, the owner's theme wins.
//! [`crate::plan`] writes them as regular files into `~/.t3/userdata/themes/<slug>.json`
//! because T3 Code's `EnvironmentThemeService` opens theme files with `O_NOFOLLOW`.

use std::path::{Path, PathBuf};

use crate::desired::Desired;

/// Built-in dual-mode theme slug (`mixtape.json`, system light/dark switching).
pub const DUAL_SLUG: &str = "mixtape";

/// Built-in light theme slug (`mixtape-light.json`).
pub const LIGHT_SLUG: &str = "mixtape-light";

/// Built-in dark theme slug (`mixtape-dark.json`).
pub const DARK_SLUG: &str = "mixtape-dark";

/// This build's dual-mode `Mixtape` T3 Code theme JSON.
pub const DUAL_JSON: &str = include_str!("../assets/t3-themes/mixtape.json");

/// This build's `Mixtape Light` T3 Code theme JSON.
pub const LIGHT_JSON: &str = include_str!("../assets/t3-themes/mixtape-light.json");

/// This build's `Mixtape Dark` T3 Code theme JSON.
pub const DARK_JSON: &str = include_str!("../assets/t3-themes/mixtape-dark.json");

/// All built-in T3 Code themes as `(slug, json)` pairs.
pub const THEMES: [(&str, &str); 3] = [
    (DUAL_SLUG, DUAL_JSON),
    (LIGHT_SLUG, LIGHT_JSON),
    (DARK_SLUG, DARK_JSON),
];

/// Legacy staging path under `root` (`Paths::builtin_t3_themes`) used by older builds that
/// symlinked built-in themes into `~/.t3/userdata/themes/`.
#[must_use]
pub fn file(root: &Path, slug: &str) -> PathBuf {
    root.join(format!("{slug}.json"))
}

/// Adds built-in T3 Code themes to `desired` when `~/.t3` exists on this machine, unless
/// the owner's knowledge repo already supplies a theme with the same slug.
pub fn add(home: &Path, desired: &mut Desired) {
    if !home.join(".t3").exists() {
        return;
    }
    for (slug, content) in THEMES {
        desired
            .t3_themes
            .entry(slug.to_owned())
            .or_insert_with(|| content.as_bytes().to_vec());
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use mixtape_harness::t3::{THEME_COLOR_KEYS, is_valid_hex_color, validate_theme_json};
    use serde_json::Value;
    use std::fs;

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

    fn assert_palette_wcag_aa(
        slug: &str,
        canvas: &str,
        accent: &str,
        colors: &serde_json::Map<String, Value>,
    ) {
        assert!(is_valid_hex_color(canvas), "{slug} canvas: {canvas}");
        assert!(is_valid_hex_color(accent), "{slug} accent: {accent}");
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

    #[test]
    fn builtin_themes_match_t3_schema_hex_colors_and_wcag_aa_contrast() {
        for (slug, raw, expected_name, expected_appearance) in [
            (DUAL_SLUG, DUAL_JSON, "Mixtape", "dark"),
            (LIGHT_SLUG, LIGHT_JSON, "Mixtape Light", "light"),
            (DARK_SLUG, DARK_JSON, "Mixtape Dark", "dark"),
        ] {
            validate_theme_json(raw).unwrap_or_else(|e| panic!("{slug} failed validation: {e}"));
            let v: Value = serde_json::from_str(raw).unwrap();
            assert_eq!(v["name"].as_str(), Some(expected_name));
            assert_eq!(v["appearance"].as_str(), Some(expected_appearance));
            assert_palette_wcag_aa(
                slug,
                v["canvas"].as_str().unwrap(),
                v["accent"].as_str().unwrap(),
                v["colors"].as_object().unwrap(),
            );
        }

        // Dual-mode theme includes a complete WCAG-AA light variant and clean CSS.
        let dual: Value = serde_json::from_str(DUAL_JSON).unwrap();
        let light = dual["variants"]["light"].as_object().unwrap();
        assert_palette_wcag_aa(
            "mixtape.variants.light",
            light["canvas"].as_str().unwrap(),
            light["accent"].as_str().unwrap(),
            light["colors"].as_object().unwrap(),
        );
        let css = dual["css"].as_str().unwrap();
        assert_ne!(css.trim(), "");
        assert!(!css.contains("http://") && !css.contains("https://"));
    }

    #[test]
    fn added_only_when_t3_present_and_owner_override_wins() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();

        // Without ~/.t3, nothing is planned.
        let mut d = Desired::default();
        add(home, &mut d);
        assert!(d.t3_themes.is_empty());

        // With ~/.t3, all three built-in themes are planned with no disk writes.
        fs::create_dir_all(home.join(".t3")).unwrap();
        let mut planned = Desired::default();
        add(home, &mut planned);
        assert_eq!(planned.t3_themes[DUAL_SLUG], DUAL_JSON.as_bytes());
        assert_eq!(planned.t3_themes[LIGHT_SLUG], LIGHT_JSON.as_bytes());
        assert_eq!(planned.t3_themes[DARK_SLUG], DARK_JSON.as_bytes());

        // Owner override for dark theme wins; others still receive built-in bytes.
        let mut overridden = Desired::default();
        let custom = b"{\"name\":\"Custom Dark\"}".to_vec();
        overridden
            .t3_themes
            .insert(DARK_SLUG.to_owned(), custom.clone());
        add(home, &mut overridden);
        assert_eq!(overridden.t3_themes[DARK_SLUG], custom);
        assert_eq!(overridden.t3_themes[DUAL_SLUG], DUAL_JSON.as_bytes());
        assert_eq!(overridden.t3_themes[LIGHT_SLUG], LIGHT_JSON.as_bytes());
    }
}
