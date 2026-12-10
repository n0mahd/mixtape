//! `mxtp`: the single Mixtape binary.
//!
//! Runs client commands on every supported OS (`mxtp status`, `mxtp skills`, `mxtp ui`, …)
//! and hub/relay commands on Linux and macOS (`mxtp hub [serve|init|setup|pair-code|token|keystore]`,
//! `mxtp relay`).

use std::process::ExitCode;

#[derive(Debug, PartialEq, Eq)]
enum Route {
    Hub(Vec<String>),
    Relay(Vec<String>),
    Client(Vec<String>),
}

fn dispatch(args: Vec<String>) -> Route {
    match args.first().map(String::as_str) {
        Some("hub") => Route::Hub(args.into_iter().skip(1).collect()),
        Some("relay") => Route::Relay(args.into_iter().skip(1).collect()),
        _ => Route::Client(args),
    }
}

#[cfg(unix)]
fn run_hub(args: &[String]) -> ExitCode {
    mixtape_hub::run(args);
    ExitCode::SUCCESS
}

#[cfg(not(unix))]
fn run_hub(_args: &[String]) -> ExitCode {
    eprintln!(
        "The Mixtape hub runs on Linux and macOS only. Run `mxtp hub` commands on your Linux or macOS hub machine, or manage it remotely with `mxtp`."
    );
    ExitCode::FAILURE
}

#[cfg(unix)]
fn run_relay(args: &[String]) -> ExitCode {
    mixtape_hub::run_relay(args);
    ExitCode::SUCCESS
}

#[cfg(not(unix))]
fn run_relay(_args: &[String]) -> ExitCode {
    eprintln!(
        "The Mixtape relay server runs on Linux and macOS only. Run `mxtp relay` on your Linux or macOS relay host."
    );
    ExitCode::FAILURE
}

fn main() -> ExitCode {
    let args: Vec<String> = std::env::args().skip(1).collect();
    match dispatch(args) {
        Route::Hub(hub_args) => run_hub(&hub_args),
        Route::Relay(relay_args) => run_relay(&relay_args),
        Route::Client(client_args) => mixtape_client::entry::run_cli(&client_args),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn vec(items: &[&str]) -> Vec<String> {
        items.iter().map(|s| (*s).to_owned()).collect()
    }

    #[test]
    fn routes_hub_relay_and_client_commands() {
        assert_eq!(dispatch(vec(&["status"])), Route::Client(vec(&["status"])));
        assert_eq!(
            dispatch(vec(&["status", "--json"])),
            Route::Client(vec(&["status", "--json"]))
        );
        assert_eq!(
            dispatch(vec(&["hub", "setup"])),
            Route::Hub(vec(&["setup"]))
        );
        assert_eq!(
            dispatch(vec(&["hub", "init", "--local"])),
            Route::Hub(vec(&["init", "--local"]))
        );
        assert_eq!(dispatch(vec(&["hub"])), Route::Hub(Vec::new()));
        assert_eq!(
            dispatch(vec(&["relay", "--domain", "hub.example.com"])),
            Route::Relay(vec(&["--domain", "hub.example.com"]))
        );
    }
}
