//! Pure schema validation and home paths for T3 Code's user-configurable theme and
//! keybindings files (`~/.t3/userdata/themes/*.json` and `~/.t3/userdata/keybindings.json`).
//!
//! Zero I/O: mxtp reads the files from the pinned knowledge copy and validates them
//! through these functions before linking them into `~/.t3/userdata/`.

use serde_json::Value;

/// Home-relative folder where T3 Code loads user themes (`*.json`).
pub const THEMES_DIR: &str = ".t3/userdata/themes";

/// Home-relative file where T3 Code loads user keybindings (a JSON array).
pub const KEYBINDINGS_FILE: &str = ".t3/userdata/keybindings.json";

/// Knowledge-repo folder holding optional user-supplied T3 Code themes (`<slug>.json`).
pub const STORE_THEMES_DIR: &str = "t3/themes";

/// Knowledge-repo file holding optional user-supplied T3 Code keybindings.
pub const STORE_KEYBINDINGS_FILE: &str = "t3/keybindings.json";

/// Every color token in T3 Code's theme `colors` schema.
pub const THEME_COLOR_KEYS: [&str; 23] = [
    "chrome",
    "toolbar",
    "toolbarForeground",
    "toolbarBorder",
    "text",
    "border",
    "focus",
    "sidebar",
    "sidebarForeground",
    "sidebarBorder",
    "sidebarRowHover",
    "sidebarRowActive",
    "sidebarRowSelected",
    "error",
    "warning",
    "codeBackground",
    "codeForeground",
    "terminalBackground",
    "terminalForeground",
    "terminalCursor",
    "terminalSelection",
    "terminalScrollbar",
    "terminalScrollbarHover",
];

/// Whether `value` is a CSS hex color (`#RGB`, `#RGBA`, `#RRGGBB`, or `#RRGGBBAA`).
#[must_use]
pub fn is_valid_hex_color(value: &str) -> bool {
    let Some(hex) = value.strip_prefix('#') else {
        return false;
    };
    matches!(hex.len(), 3 | 4 | 6 | 8) && hex.bytes().all(|b| b.is_ascii_hexdigit())
}

/// Validates a `"colors"` object whose values must all be non-empty strings.
fn validate_colors_map(
    colors: &serde_json::Map<String, Value>,
    prefix: &str,
) -> Result<(), String> {
    for (k, v) in colors {
        if v.as_str().is_none_or(|s| s.trim().is_empty()) {
            return Err(format!("`{prefix}.{k}` must be a non-empty string"));
        }
    }
    Ok(())
}

/// Validates a T3 Code theme JSON file (`t3/themes/<slug>.json`).
///
/// Requires a JSON object with non-empty string `"name"`, `"appearance"` (`"light"` or
/// `"dark"`), non-empty string `"canvas"`, non-empty string `"accent"`, and a `"colors"`
/// object whose values are non-empty strings. Optionally validates `"css"` (string) and
/// `"variants"` (an object keyed by `"light"`/`"dark"` whose values are override objects
/// containing optional `"canvas"`, `"accent"`, `"colors"`, and `"css"`).
///
/// # Errors
/// Plain-English description of why the theme JSON is invalid.
pub fn validate_theme_json(text: &str) -> Result<(), String> {
    let value: Value = serde_json::from_str(text)
        .map_err(|e| format!("not valid JSON (line {}, column {})", e.line(), e.column()))?;
    let Some(obj) = value.as_object() else {
        return Err("top-level JSON value must be an object".to_owned());
    };
    let non_empty_str = |key: &str| -> Result<&str, String> {
        obj.get(key)
            .and_then(Value::as_str)
            .filter(|s| !s.trim().is_empty())
            .ok_or_else(|| format!("missing or non-string `{key}`"))
    };
    let _name = non_empty_str("name")?;
    let appearance = non_empty_str("appearance")?;
    if !matches!(appearance, "light" | "dark") {
        return Err("`appearance` must be \"light\" or \"dark\"".to_owned());
    }
    let _canvas = non_empty_str("canvas")?;
    let _accent = non_empty_str("accent")?;
    let Some(colors) = obj.get("colors").and_then(Value::as_object) else {
        return Err("missing or non-object `colors`".to_owned());
    };
    validate_colors_map(colors, "colors")?;
    if let Some(css) = obj.get("css")
        && !css.is_string()
    {
        return Err("`css` must be a string".to_owned());
    }
    if let Some(variants_val) = obj.get("variants") {
        let Some(variants) = variants_val.as_object() else {
            return Err("`variants` must be an object".to_owned());
        };
        for (mode, variant_val) in variants {
            if !matches!(mode.as_str(), "light" | "dark") {
                return Err(format!(
                    "`variants.{mode}` key must be \"light\" or \"dark\""
                ));
            }
            let Some(variant) = variant_val.as_object() else {
                return Err(format!("`variants.{mode}` must be an object"));
            };
            for field in ["canvas", "accent"] {
                if let Some(v) = variant.get(field)
                    && v.as_str().is_none_or(|s| s.trim().is_empty())
                {
                    return Err(format!(
                        "`variants.{mode}.{field}` must be a non-empty string"
                    ));
                }
            }
            if let Some(v_colors_val) = variant.get("colors") {
                let Some(v_colors) = v_colors_val.as_object() else {
                    return Err(format!("`variants.{mode}.colors` must be an object"));
                };
                validate_colors_map(v_colors, &format!("variants.{mode}.colors"))?;
            }
            if let Some(v_css) = variant.get("css")
                && !v_css.is_string()
            {
                return Err(format!("`variants.{mode}.css` must be a string"));
            }
        }
    }
    Ok(())
}

/// Validates a T3 Code `keybindings.json` file (`t3/keybindings.json`).
///
/// Requires a JSON array of binding objects.
///
/// # Errors
/// Plain-English description of why the keybindings JSON is invalid.
pub fn validate_keybindings_json(text: &str) -> Result<(), String> {
    let value: Value = serde_json::from_str(text)
        .map_err(|e| format!("not valid JSON (line {}, column {})", e.line(), e.column()))?;
    let Some(items) = value.as_array() else {
        return Err("top-level JSON value must be an array".to_owned());
    };
    for (i, item) in items.iter().enumerate() {
        if !item.is_object() {
            return Err(format!("entry {} must be a JSON object", i + 1));
        }
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn hex_color_validation() {
        for ok in ["#fff", "#FFFF", "#1A6F82", "#3EC6E080", "#0a0a0c"] {
            assert!(is_valid_hex_color(ok), "{ok}");
        }
        for bad in ["", "1A6F82", "#12", "#12345", "#1234567", "#GGGGGG", "red"] {
            assert!(!is_valid_hex_color(bad), "{bad}");
        }
    }

    #[test]
    fn theme_validation_checks_required_fields() {
        let ok = r##"{
            "name": "Custom",
            "appearance": "dark",
            "canvas": "#0D0C10",
            "accent": "#3EC6E0",
            "colors": { "text": "#EDEAE4" }
        }"##;
        assert!(validate_theme_json(ok).is_ok());
        assert!(validate_theme_json("[]").is_err());
        assert!(validate_theme_json("{broken").is_err());
        assert!(
            validate_theme_json(
                r##"{"name":"X","appearance":"sepia","canvas":"#000","accent":"#fff","colors":{}}"##
            )
            .is_err()
        );
        assert!(
            validate_theme_json(
                r##"{"name":"X","appearance":"light","canvas":"#000","accent":"#fff","colors":[]}"##
            )
            .is_err()
        );
        assert!(
            validate_theme_json(r##"{"name":"X","appearance":"light","canvas":"#000","accent":"#fff","colors":{"text":123}}"##)
                .is_err()
        );
    }

    #[test]
    fn theme_validation_supports_dual_variants_and_css() {
        let dual = r##"{
            "name": "Mixtape",
            "appearance": "dark",
            "canvas": "#0D0C10",
            "accent": "#3EC6E0",
            "colors": { "text": "#EDEAE4" },
            "variants": {
                "light": {
                    "canvas": "#F5F2EB",
                    "accent": "#1A6F82",
                    "colors": { "text": "#17171A" },
                    "css": ":root { color-scheme: light; }"
                }
            },
            "css": ":root { --mixtape-radius: 6px; }"
        }"##;
        assert!(validate_theme_json(dual).is_ok());
        assert!(
            validate_theme_json(
                r##"{"name":"X","appearance":"dark","canvas":"#000","accent":"#fff","colors":{},"css":42}"##
            )
            .is_err()
        );
        assert!(
            validate_theme_json(
                r##"{"name":"X","appearance":"dark","canvas":"#000","accent":"#fff","colors":{},"variants":[]}"##
            )
            .is_err()
        );
        assert!(
            validate_theme_json(
                r##"{"name":"X","appearance":"dark","canvas":"#000","accent":"#fff","colors":{},"variants":{"sepia":{}}}"##
            )
            .is_err()
        );
        assert!(
            validate_theme_json(
                r##"{"name":"X","appearance":"dark","canvas":"#000","accent":"#fff","colors":{},"variants":{"light":"bad"}}"##
            )
            .is_err()
        );
        assert!(
            validate_theme_json(
                r##"{"name":"X","appearance":"dark","canvas":"#000","accent":"#fff","colors":{},"variants":{"light":{"canvas":""}}}"##
            )
            .is_err()
        );
        assert!(
            validate_theme_json(
                r##"{"name":"X","appearance":"dark","canvas":"#000","accent":"#fff","colors":{},"variants":{"light":{"colors":{"text":false}}}}"##
            )
            .is_err()
        );
        assert!(
            validate_theme_json(
                r##"{"name":"X","appearance":"dark","canvas":"#000","accent":"#fff","colors":{},"variants":{"light":{"css":[]}}}"##
            )
            .is_err()
        );
    }

    #[test]
    fn keybindings_validation_requires_array_of_objects() {
        assert!(validate_keybindings_json("[]").is_ok());
        assert!(validate_keybindings_json(r#"[{"key":"mod+k","command":"palette.open"}]"#).is_ok());
        assert!(validate_keybindings_json("{}").is_err());
        assert!(validate_keybindings_json(r#"["bad"]"#).is_err());
        assert!(validate_keybindings_json("[broken").is_err());
    }
}
