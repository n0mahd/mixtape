fn main() -> std::process::ExitCode {
    let args: Vec<String> = std::env::args().skip(1).collect();
    mixtape_client::entry::run_cli("mixtaped", &args)
}
