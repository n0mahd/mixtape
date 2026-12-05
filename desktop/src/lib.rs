//! Mixtape for the desktop: a tray icon and one small window that pair this machine with
//! a hub and show how it syncs. It holds no Mixtape logic of its own: it runs the real
//! `mixtaped` for everything that changes something, and reads mixtaped's files (never its
//! token) for what it shows. Passkeys and the hub's pages always open in the system
//! browser, never in this window (`documents/local-mixtape.md`).

pub mod agents;
pub mod app;
pub mod browser;
pub mod pairing;
pub mod process;
pub mod services;
pub mod setup;
pub mod status;
