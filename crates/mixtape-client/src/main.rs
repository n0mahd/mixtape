fn main() -> std::process::ExitCode {
    mixtape_client::entry::run_cli("mixtaped", std::env::args().skip(1).collect())
}
