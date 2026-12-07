//! `mxtp`: the single Mixtape binary.
//!
//! Runs client commands on every supported OS (`mxtp status`, `mxtp skills`, `mxtp ui`, …)
//! and hub commands on Linux (`mxtp hub [serve|setup|pair-code|token|keystore]`).
//!
//! Invoked via a symlink named `mixtape-hub`, it dispatches straight to the hub so existing
//! systemd units keep working unchanged; invoked as `mixtaped`, it reports `mixtaped` in
//! `--version` so existing self-updating clients accept it seamlessly.

use std::path::Path;
use std::process::ExitCode;

#[derive(Debug, PartialEq, Eq)]
enum Route {
    Hub(Vec<String>),
    Client {
        prog: &'static str,
        args: Vec<String>,
    },
}

fn dispatch(argv0: Option<&str>, args: Vec<String>) -> Route {
    let base = argv0
        .and_then(|s| Path::new(s).file_name())
        .and_then(|s| s.to_str())
        .unwrap_or("mxtp");
    if base == "mixtape-hub" {
        return Route::Hub(args);
    }
    if base != "mixtaped" && args.first().map(String::as_str) == Some("hub") {
        return Route::Hub(args.into_iter().skip(1).collect());
    }
    let prog = if base == "mixtaped" {
        "mixtaped"
    } else {
        "mxtp"
    };
    Route::Client { prog, args }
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
    let mut raw = std::env::args();
    let argv0 = raw.next();
    let args: Vec<String> = raw.collect();
    match dispatch(argv0.as_deref(), args) {
        Route::Hub(hub_args) => run_hub(&hub_args),
        Route::Client { prog, args } => mixtape_client::entry::run_cli(prog, &args),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn vec(items: &[&str]) -> Vec<String> {
        items.iter().map(|s| (*s).to_owned()).collect()
    }

    #[test]
    fn routes_mxtp_hub_and_legacy_symlinks() {
        assert_eq!(
            dispatch(Some("/usr/local/bin/mxtp"), vec(&["status"])),
            Route::Client {
                prog: "mxtp",
                args: vec(&["status"]),
            }
        );
        assert_eq!(
            dispatch(Some("mxtp"), vec(&["hub", "setup"])),
            Route::Hub(vec(&["setup"]))
        );
        assert_eq!(
            dispatch(Some("mxtp"), vec(&["hub"])),
            Route::Hub(Vec::new())
        );
        assert_eq!(
            dispatch(Some("/home/u/.local/bin/mixtape-hub"), vec(&["pair-code"])),
            Route::Hub(vec(&["pair-code"]))
        );
        assert_eq!(
            dispatch(Some("/home/u/.local/bin/mixtaped"), vec(&["--version"])),
            Route::Client {
                prog: "mixtaped",
                args: vec(&["--version"]),
            }
        );
    }
}
