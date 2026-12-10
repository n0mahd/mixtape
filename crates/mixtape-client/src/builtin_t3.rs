//! Built-in dual-mode T3 Code theme carried by mxtp: `Mixtape` (`mixtape.json`, dark default
//! with flat `variants.light` and full Tactile Studio CSS).
//!
//! Added to [`Desired::t3_themes`] only on machines where T3 Code (`~/.t3`) is present;
//! if the knowledge repo provides its own `t3/themes/mixtape.json`, the owner's theme wins.
//! [`crate::plan`] writes it as a regular file into `~/.t3/userdata/themes/mixtape.json`
//! because T3 Code's `EnvironmentThemeService` opens theme files with `O_NOFOLLOW`.

use std::path::{Path, PathBuf};

use crate::desired::Desired;

/// Built-in dual-mode theme slug (`mixtape.json`, system light/dark switching).
pub const DUAL_SLUG: &str = "mixtape";

/// This build's dual-mode `Mixtape` T3 Code theme JSON.
pub const DUAL_JSON: &str = include_str!("../assets/t3-themes/mixtape.json");

/// All built-in T3 Code themes as `(slug, json)` pairs.
/// Installs only the single dual-mode `mixtape.json` in T3 Code's theme picker.
pub const THEMES: [(&str, &str); 1] = [(DUAL_SLUG, DUAL_JSON)];

/// Legacy split T3 Code themes installed by older Mixtape builds as `(slug, sha256_hex)` pairs.
/// Passive sync and `mxtp themes apply|remove t3` automatically remove unmodified copies or
/// Mixtape-managed symlinks for these slugs, while never deleting user-customized files.
pub const LEGACY_SPLIT_THEMES: &[(&str, &str)] = &[
    (
        "mixtape-light",
        "b3a5e1c5f5da09242e24b677405b889ebfc572dc53ccd5b3fa2a93197bc8f737",
    ),
    (
        "mixtape-dark",
        "8aca4f7df663bf6df8c88b320d82f33a98ea3ad59ee4a3f61552ab6bb4789fd9",
    ),
];

/// Whether `slug` is one of the retired split built-in T3 Code theme slugs.
#[must_use]
pub fn is_legacy_split_slug(slug: &str) -> bool {
    LEGACY_SPLIT_THEMES.iter().any(|(s, _)| *s == slug)
}

/// Returns the known legacy SHA-256 hex digest if `filename` is `<legacy-slug>.json`.
#[must_use]
pub fn legacy_split_sha_for_filename(filename: &str) -> Option<&'static str> {
    let slug = filename.strip_suffix(".json")?;
    LEGACY_SPLIT_THEMES
        .iter()
        .find_map(|(s, sha)| (*s == slug).then_some(*sha))
}

/// Legacy staging path under `root` (`Paths::builtin_t3_themes`) used by older builds that
/// symlinked built-in themes into `~/.t3/userdata/themes/`.
#[must_use]
pub fn file(root: &Path, slug: &str) -> PathBuf {
    root.join(format!("{slug}.json"))
}

/// Adds the built-in dual-mode T3 Code theme to `desired` when `~/.t3` exists on this
/// machine, unless the owner's knowledge repo already supplies a theme with the same slug.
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
        assert!(
            colors.len() >= THEME_COLOR_KEYS.len(),
            "{slug} colors count: {}",
            colors.len()
        );
        for (k, v) in colors {
            let hex = v
                .as_str()
                .unwrap_or_else(|| panic!("{slug} {k} must be a string"));
            assert!(is_valid_hex_color(hex), "{slug} {k}: {hex}");
        }
        for key in THEME_COLOR_KEYS {
            let hex = colors
                .get(key)
                .and_then(Value::as_str)
                .unwrap_or_else(|| panic!("{slug} missing color {key}"));
            assert!(is_valid_hex_color(hex), "{slug} {key}: {hex}");
        }

        // WCAG AA (>= 4.5:1) on every text/foreground vs background pair; `warning` is an
        // indicator/icon token (>= 3.0:1 UI contrast) paired with `warningForeground` for text.
        let c = |k: &str| colors[k].as_str().unwrap();
        let warn_ui = contrast_ratio(c("warning"), canvas);
        assert!(
            warn_ui >= 3.0,
            "{slug} warning/canvas ({} on {canvas}) contrast {warn_ui:.2} < 3.0",
            c("warning")
        );
        for (label, fg, bg) in [
            ("text/canvas", c("text"), canvas),
            ("accent/canvas", accent, canvas),
            ("error/canvas", c("error"), canvas),
            ("warningForeground/canvas", c("warningForeground"), canvas),
            (
                "warningForeground/warningSurface",
                c("warningForeground"),
                c("warningSurface"),
            ),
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
    fn builtin_theme_matches_t3_schema_flat_light_variant_css_and_wcag_aa() {
        assert_eq!(THEMES.len(), 1);
        assert_eq!(THEMES[0].0, DUAL_SLUG);

        validate_theme_json(DUAL_JSON)
            .unwrap_or_else(|e| panic!("mixtape.json failed validation: {e}"));
        let dual: Value = serde_json::from_str(DUAL_JSON).unwrap();
        assert_eq!(dual["version"].as_u64(), Some(1));
        assert_eq!(dual["name"].as_str(), Some("Mixtape"));
        assert_eq!(dual["appearance"].as_str(), Some("dark"));
        assert_eq!(dual["colors"].as_object().unwrap().len(), 61);
        assert_palette_wcag_aa(
            DUAL_SLUG,
            dual["canvas"].as_str().unwrap(),
            dual["accent"].as_str().unwrap(),
            dual["colors"].as_object().unwrap(),
        );

        // Flat variants.light (no nested `variants.light.colors`).
        let light = dual["variants"]["light"].as_object().unwrap();
        assert!(
            !light.contains_key("colors"),
            "variants.light must be flat color tokens, not nested under `colors`"
        );
        assert_eq!(light.len(), 61);
        assert_palette_wcag_aa(
            "mixtape.variants.light",
            light["canvas"].as_str().unwrap(),
            light["accent"].as_str().unwrap(),
            light,
        );

        // Full Tactile Studio CSS with rotating cassette reel hubs and no remote URLs.
        let css = dual["css"].as_str().unwrap();
        assert!(css.contains("@keyframes mx-reel-spin"));
        assert!(!css.contains("https://"));
        assert!(
            !css.replace("http://www.w3.org/2000/svg", "")
                .contains("http://")
        );

        // Exact expected SHA-256 of the built-in theme and legacy split theme table.
        assert_eq!(
            crate::plan::sha256_hex(DUAL_JSON.as_bytes()),
            "9d80bf586b77958b25d47f2696b2faabfe6aea1cc625875b426db6c6896c2dbb"
        );
        assert_eq!(LEGACY_SPLIT_THEMES.len(), 2);
        assert_eq!(
            legacy_split_sha_for_filename("mixtape-light.json"),
            Some("b3a5e1c5f5da09242e24b677405b889ebfc572dc53ccd5b3fa2a93197bc8f737")
        );
        assert_eq!(
            legacy_split_sha_for_filename("mixtape-dark.json"),
            Some("8aca4f7df663bf6df8c88b320d82f33a98ea3ad59ee4a3f61552ab6bb4789fd9")
        );
        assert_eq!(legacy_split_sha_for_filename("mixtape.json"), None);
    }

    #[test]
    fn added_only_when_t3_present_and_owner_override_wins() {
        let tmp = tempfile::tempdir().unwrap();
        let home = tmp.path();

        // Without ~/.t3, nothing is planned.
        let mut d = Desired::default();
        add(home, &mut d);
        assert!(d.t3_themes.is_empty());

        // With ~/.t3, ONLY the single dual-mode `mixtape` theme is planned.
        fs::create_dir_all(home.join(".t3")).unwrap();
        let mut planned = Desired::default();
        add(home, &mut planned);
        assert_eq!(planned.t3_themes.len(), 1);
        assert_eq!(planned.t3_themes[DUAL_SLUG], DUAL_JSON.as_bytes());
        assert!(!planned.t3_themes.contains_key("mixtape-light"));
        assert!(!planned.t3_themes.contains_key("mixtape-dark"));

        // Owner override for `mixtape` wins.
        let mut overridden = Desired::default();
        let custom = b"{\"name\":\"Custom Mixtape\"}".to_vec();
        overridden
            .t3_themes
            .insert(DUAL_SLUG.to_owned(), custom.clone());
        add(home, &mut overridden);
        assert_eq!(overridden.t3_themes.len(), 1);
        assert_eq!(overridden.t3_themes[DUAL_SLUG], custom);
    }
}
