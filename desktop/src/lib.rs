//! Mixtape for the desktop: a tray icon, the hub itself in the main window once this
//! machine is paired (decision "The desktop app shows the hub itself and signs in through the browser"), and a small "This machine" window that pairs it and
//! shows how it syncs. It holds no Mixtape logic of its own: it runs the real `mixtaped` for
//! everything that changes something here, and reads mixtaped's files (never its token) for
//! what it shows. Passkeys run in the system browser, never in a window of this app
//! (`documents/local-mixtape.md`).

pub mod agents;
pub mod app;
pub mod biometric;
pub mod browser;
pub mod hub_window;
pub mod pairing;
pub mod passkey;
pub mod passkey_bridge;
pub mod process;
pub mod services;
pub mod setup;
pub mod status;
