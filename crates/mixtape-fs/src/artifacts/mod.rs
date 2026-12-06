//! Artifacts on the hub's disk ([`store::FsArtifactStore`]) and, with the `zip` feature
//! (the hub only; mixtaped never builds it), reading and writing `.zip` uploads and
//! exports ([`zip`]).

pub mod store;
#[cfg(feature = "zip")]
pub mod zip;

use mixtape_core::artifacts::SiteConfig;
use mixtape_core::artifacts::config::{RawConfig, strip_jsonc};
use serde_json::{Map, Value, json};

pub use store::FsArtifactStore;

/// The most config text a site may carry.
pub const MAX_CONFIG_BYTES: usize = 64 * 1024;

/// Reads `mixtape-artifact.json` or `sf.jsonc` text. Text that isn't JSON gives the
/// default config and a warning: a site with a broken config still publishes.
#[must_use]
pub fn parse_config(text: &str) -> (SiteConfig, Vec<String>) {
    if text.len() > MAX_CONFIG_BYTES {
        return (
            SiteConfig::default(),
            vec!["The config is over 64 KB, so it was ignored.".to_owned()],
        );
    }
    match serde_json::from_str::<RawConfig>(&strip_jsonc(text)) {
        Ok(raw) => SiteConfig::from_raw(raw),
        Err(e) => (
            SiteConfig::default(),
            vec![format!(
                "The config isn't valid JSON ({e}), so it was ignored."
            )],
        ),
    }
}

/// A config as `mixtape-artifact.json` text that [`parse_config`] reads back the same, or
/// None for the default config.
#[must_use]
pub fn config_json(cfg: &SiteConfig) -> Option<String> {
    if *cfg == SiteConfig::default() {
        return None;
    }
    let mut m = Map::new();
    m.insert("clean_urls".into(), json!(cfg.clean_urls));
    if let Some(f) = &cfg.fallback {
        m.insert("fallback".into(), json!(f.as_str()));
    }
    if !cfg.redirects.is_empty() {
        let r: Vec<Value> = cfg
            .redirects
            .iter()
            .map(|r| json!({"from": r.from.as_str(), "to": r.to, "status": r.status}))
            .collect();
        m.insert("redirects".into(), Value::Array(r));
    }
    if !cfg.headers.is_empty() {
        let h: Vec<Value> = cfg
            .headers
            .iter()
            .map(|rule| {
                let list: Vec<Value> = rule
                    .headers
                    .iter()
                    .map(|(k, v)| json!({"key": k.name(), "value": v}))
                    .collect();
                json!({"source": rule.source.as_str(), "headers": list})
            })
            .collect();
        m.insert("headers".into(), Value::Array(h));
    }
    m.insert("listing".into(), json!(cfg.listing));
    let meta = &cfg.meta;
    if !meta.title.is_empty() || !meta.description.is_empty() || meta.favicon.is_some() {
        let mut mm = Map::new();
        mm.insert("title".into(), json!(meta.title));
        mm.insert("description".into(), json!(meta.description));
        if let Some(f) = &meta.favicon {
            mm.insert("favicon".into(), json!(f.as_str()));
        }
        m.insert("meta".into(), Value::Object(mm));
    }
    serde_json::to_string_pretty(&Value::Object(m)).ok()
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn configs_round_trip_and_bad_json_warns() {
        let (cfg, w) = parse_config(
            r#"{"cleanUrls": false, "spa": "app.html", "listing": true,
                "redirects": [{"source": "/a/*", "destination": "/b/*", "permanent": true}],
                "headers": [{"source": "/*", "headers": {"Cache-Control": "max-age=9"}}],
                "meta": {"title": "Hi", "favicon": "f.ico"}}"#,
        );
        assert_eq!(w, Vec::<String>::new());
        let text = config_json(&cfg).unwrap();
        assert_eq!(parse_config(&text), (cfg, Vec::new()));
        assert!(config_json(&SiteConfig::default()).is_none());
        let (d, w) = parse_config("{nope");
        assert_eq!(d, SiteConfig::default());
        assert_eq!(w.len(), 1);
    }
}
