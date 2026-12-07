//! `mxtp`: the single Mixtape binary.
//!
//! Runs client commands on every supported OS (`mxtp status`, `mxtp skills`, `mxtp ui`, …)
//! and hub commands on Linux (`mxtp hub [serve|setup|pair-code|token|keystore]`).

use std::process::ExitCode;

#[derive(Debug, PartialEq, Eq)]
enum Route {
    Hub(Vec<String>),
    Client(Vec<String>),
}

fn dispatch(args: Vec<String>) -> Route {
    if args.first().map(String::as_str) == Some("hub") {
        Route::Hub(args.into_iter().skip(1).collect())
    } else {
        Route::Client(args)
    }
}

#[cfg(target_os = "linux")]
fn run_hub(args: &[String]) -> ExitCode {
    mixtape_hub::run(args);
    ExitCode::SUCCESS
}

#[cfg(not(target_os = "linux"))]
fn run_hub(_args: &[String]) -> ExitCode {
    eprintln!(
        "The Mixtape hub runs on Linux only. Run `mxtp hub` commands on your Linux hub machine, or manage it remotely with `mxtp`."
    );
    ExitCode::FAILURE
}

fn main() -> ExitCode {
    let args: Vec<String> = std::env::args().skip(1).collect();
    match dispatch(args) {
        Route::Hub(hub_args) => run_hub(&hub_args),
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
    fn routes_hub_and_client_commands() {
        assert_eq!(dispatch(vec(&["status"])), Route::Client(vec(&["status"])));
        assert_eq!(
            dispatch(vec(&["hub", "setup"])),
            Route::Hub(vec(&["setup"]))
        );
        assert_eq!(dispatch(vec(&["hub"])), Route::Hub(Vec::new()));
    }
}
