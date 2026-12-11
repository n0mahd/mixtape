//! Machine-only overrides (`~/.config/mixtape/overrides.toml`): things the person turned off
//! on this machine in Local Mixtape. Never in git and never sent anywhere but the report.
//! They can only take something out of what an update installs here, so nothing runs that
//! didn't arrive signed.

use std::path::Path;

use mixtape_core::distribution::Overrides;

use crate::desired::Desired;
use crate::fsx;

/// The overrides; none when the file is missing.
///
/// # Errors
/// The file exists but can't be read or isn't valid.
pub fn load(path: &Path) -> Result<Overrides, String> {
    match std::fs::read_to_string(path) {
        Ok(text) => {
            toml::from_str(&text).map_err(|e| format!("{} isn't valid: {e}", path.display()))
        }
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(Overrides::default()),
        Err(e) => Err(format!("can't read {}: {e}", path.display())),
    }
}

/// Writes the overrides (0600), or removes the file when there are none.
///
/// # Errors
/// The file couldn't be written or removed.
pub fn save(path: &Path, overrides: &Overrides) -> Result<(), String> {
    if overrides.is_empty() {
        return match std::fs::remove_file(path) {
            Ok(()) => Ok(()),
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => Ok(()),
            Err(e) => Err(format!("can't remove {}: {e}", path.display())),
        };
    }
    let mut text =
        "# Turned off on this machine only, in Local Mixtape. Mixtape never adds to this file.\n"
            .to_owned();
    text.push_str(&toml::to_string(overrides).map_err(|e| e.to_string())?);
    fsx::write_private(path, text.as_bytes())
        .map_err(|e| format!("can't write {}: {e}", path.display()))
}

/// Takes what is off on this machine out of what an update installs here.
pub fn apply(overrides: &Overrides, desired: &mut Desired) {
    let excluded = &mut desired.excluded_skills;
    desired.skills.retain(|name, _| {
        if overrides.skills_off.iter().any(|o| o == name) {
            excluded.insert(name.clone());
            false
        } else {
            true
        }
    });
    desired.hooks.retain(|h| {
        !overrides
            .hooks_off
            .iter()
            .any(|o| o == h.hook.name.as_str())
    });
}
