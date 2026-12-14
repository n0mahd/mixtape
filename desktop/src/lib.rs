//! Mixtape for the desktop: a tray icon, the hub itself in the main window once this
//! machine is paired, a native pure-Rust WebAuthn passkey authenticator exposed solely to
//! the paired hub window over scoped Tauri v2 IPC (`desktop/capabilities/hub-passkey.json`),
//! and a small "This machine" window that pairs it and shows how it syncs.
//!
//! For machine sync it holds no Mixtape logic of its own: it runs the real `mxtp` binary
//! for everything that changes this machine, and reads mxtp's files (never its token)
//! for what it shows.

pub mod agents;
pub mod app;
pub mod browser;
pub mod control_socket;
pub(crate) mod fs_util;
pub mod hub_window;
pub mod install;
pub mod linux_helper;
pub mod pairing;
pub mod passkey;
pub mod passkey_prompt;
pub mod process;
pub mod services;
pub mod setup;
pub mod status;
pub mod updater;
