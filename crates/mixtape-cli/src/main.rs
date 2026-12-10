//! `mxtp`: the single Mixtape binary.
//!
//! Runs client commands on every supported OS (`mxtp status`, `mxtp skills`, `mxtp ui`, …)
//! and hub/relay commands on Linux and macOS (`mxtp hub [serve|init|setup|pair-local|pair-code|token|keystore]`,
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
const PAIR_LOCAL_USAGE: &str = "usage: mxtp hub pair-local [--config <path>] [--force]

Pair this machine with its own running Mixtape hub over HTTP.
Requires at least one enrolled owner passkey on the hub.
Re-running is idempotent unless --force is passed.";

#[cfg(unix)]
#[derive(Debug, PartialEq, Eq)]
enum PairLocalArgs {
    Help,
    Run {
        config: Option<std::path::PathBuf>,
        force: bool,
    },
}

#[cfg(unix)]
fn parse_pair_local_args(args: &[String]) -> Result<PairLocalArgs, String> {
    let mut config = None;
    let mut force = false;
    let mut i = 0;
    while i < args.len() {
        match args[i].as_str() {
            "-h" | "--help" | "help" => return Ok(PairLocalArgs::Help),
            "--force" => force = true,
            "--config" => {
                let Some(val) = args.get(i + 1) else {
                    return Err(format!("--config requires a path\n\n{PAIR_LOCAL_USAGE}"));
                };
                config = Some(std::path::PathBuf::from(val));
                i += 1;
            }
            arg if arg.starts_with("--config=") => {
                let val = arg.trim_start_matches("--config=");
                if val.is_empty() {
                    return Err(format!("--config requires a path\n\n{PAIR_LOCAL_USAGE}"));
                }
                config = Some(std::path::PathBuf::from(val));
            }
            other => {
                return Err(format!("unknown argument {other:?}\n\n{PAIR_LOCAL_USAGE}"));
            }
        }
        i += 1;
    }
    Ok(PairLocalArgs::Run { config, force })
}

#[cfg(unix)]
fn run_pair_local(args: &[String]) -> ExitCode {
    let parsed = match parse_pair_local_args(args) {
        Ok(PairLocalArgs::Help) => {
            println!("{PAIR_LOCAL_USAGE}");
            return ExitCode::SUCCESS;
        }
        Ok(PairLocalArgs::Run { config, force }) => (config, force),
        Err(e) => {
            eprintln!("mxtp hub pair-local: {e}");
            return ExitCode::FAILURE;
        }
    };
    let (config_override, force) = parsed;
    let Some(home) = std::env::var_os("HOME")
        .map(std::path::PathBuf::from)
        .filter(|h| h.is_absolute())
    else {
        eprintln!("mxtp hub pair-local: HOME isn't set to an absolute path");
        return ExitCode::FAILURE;
    };
    let ctx = match mixtape_hub::load_local_pair_context(&home, config_override.as_deref()) {
        Ok(c) => c,
        Err(e) => {
            eprintln!("mxtp hub pair-local: {e}");
            return ExitCode::FAILURE;
        }
    };
    if !ctx.has_owner_keys {
        eprintln!("Enroll your first passkey on the hub before pairing this machine.");
        return ExitCode::FAILURE;
    }
    let (normalized_origin, _) = match mixtape_client::release::origin_and_rp(&ctx.origin) {
        Ok(parsed) => parsed,
        Err(e) => {
            eprintln!("mxtp hub pair-local: {e}");
            return ExitCode::FAILURE;
        }
    };
    if !force
        && let Some(existing) = mixtape_client::entry::existing_pairing(&home)
        && existing.origin == normalized_origin
        && existing.has_state
        && existing.has_gateway_token
        && mixtape_hub::client_is_active(&ctx.state_dir, &existing.client_id)
    {
        println!(
            "Already paired to {} as {}.",
            normalized_origin, existing.machine
        );
        return ExitCode::SUCCESS;
    }
    let code = match mixtape_hub::issue_local_pairing_code(&ctx.state_dir) {
        Ok(c) => c,
        Err(e) => {
            eprintln!("mxtp hub pair-local: {e}");
            return ExitCode::FAILURE;
        }
    };
    match mixtape_client::entry::pair_to_local_hub(&home, &normalized_origin, &code, &ctx.hub_name)
    {
        Ok(code) => code,
        Err(e) => {
            eprintln!("mxtp hub pair-local: {e}");
            ExitCode::FAILURE
        }
    }
}

#[cfg(unix)]
fn run_hub(args: &[String]) -> ExitCode {
    if args.first().map(String::as_str) == Some("pair-local") {
        return run_pair_local(&args[1..]);
    }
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
