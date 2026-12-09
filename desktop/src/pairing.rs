//! What the owner pastes to pair this machine: a `mixtape://pair?hub=...&code=...` deep
//! link, the hub's one-line install command (`curl -fsSL <hub>/install | sh -s -- <code>`),
//! `mxtp pair <hub> <code>`, or a hub address and a code typed apart. Nothing here runs
//! anything: the result only becomes separate arguments to `mxtp pair`, never a shell line.

use serde::Serialize;
use tauri::Url;

/// A hub address and a pairing code, both checked.
#[derive(Clone, Debug, PartialEq, Eq, Serialize)]
pub struct PairInput {
    /// The hub's origin, `https://host[:port]` (or `http://localhost[:port]` /
    /// `http://127.0.0.1[:port]` for local hubs), with no path.
    pub hub: String,
    /// The one-time code, as shown (`K7QF-9XMR2D`); the hub reads look-alikes loosely.
    pub code: String,
}

/// Characters that would let a pasted shell line do more than the hub's command does.
const SHELL_META: &[char] = &[
    ';', '&', '$', '`', '(', ')', '<', '>', '\\', '"', '{', '}', '*', '?', '!', '#', '~',
];

/// Parses a `mixtape://pair?hub=<url>&code=<code>` deep link.
///
/// # Errors
/// A plain sentence saying what is wrong with the link.
pub fn parse_pair_uri(raw: &str) -> Result<PairInput, String> {
    let raw = raw.trim();
    if raw.is_empty() || raw.len() > 512 {
        return Err("Paste a mixtape://pair link, hub address, or install command.".to_owned());
    }
    if raw.chars().any(|c| c.is_control() || c.is_whitespace()) {
        return Err("That pairing link contains invalid spaces or control characters.".to_owned());
    }
    let parsed =
        Url::parse(raw).map_err(|_| "That doesn't look like a valid mixtape://pair link.")?;
    if parsed.scheme() != "mixtape" || parsed.host_str() != Some("pair") {
        return Err("Pairing links must start with mixtape://pair?hub=...&code=...".to_owned());
    }
    if !matches!(parsed.path(), "" | "/")
        || !parsed.username().is_empty()
        || parsed.password().is_some()
        || parsed.fragment().is_some()
        || parsed.port().is_some()
    {
        return Err("That mixtape://pair link has unexpected path or fragment data.".to_owned());
    }
    let mut hub: Option<String> = None;
    let mut code: Option<String> = None;
    for (k, v) in parsed.query_pairs() {
        if k == "hub" {
            if hub.replace(v.into_owned()).is_some() {
                return Err("The pairing link listed more than one hub address.".to_owned());
            }
        } else if k == "code" && code.replace(v.into_owned()).is_some() {
            return Err("The pairing link listed more than one pairing code.".to_owned());
        }
    }
    let hub = hub.ok_or_else(|| "The pairing link is missing the hub address.".to_owned())?;
    let code = code.ok_or_else(|| "The pairing link is missing the pairing code.".to_owned())?;
    pair_input(&hub, &code)
}

/// Reads a `mixtape://pair?hub=...&code=...` deep link, the install command the hub shows,
/// or `mxtp pair <hub> <code>` (legacy `mixtaped pair` also accepted).
///
/// # Errors
/// A plain sentence saying what is wrong with the line.
pub fn parse_command(line: &str) -> Result<PairInput, String> {
    let line = line.trim();
    if line.is_empty() {
        return Err("Paste a mixtape://pair link or command from your hub.".to_owned());
    }
    if line.contains(['\n', '\r']) {
        return Err("Paste the link or command as one line.".to_owned());
    }
    if line.len() >= 10 && line[..10].eq_ignore_ascii_case("mixtape://") {
        return parse_pair_uri(line);
    }
    if let Some(c) = line
        .chars()
        .find(|c| SHELL_META.contains(c) || c.is_control())
    {
        return Err(format!(
            "That isn't a valid pairing link or command: it contains {c:?}."
        ));
    }
    let tokens: Vec<&str> = line.split_whitespace().collect();
    if matches!(tokens.first(), Some(&"mxtp" | &"mixtaped")) {
        return match tokens.as_slice() {
            ["mxtp" | "mixtaped", "pair", hub, code] => pair_input(hub, code),
            _ => Err("Expected `mxtp pair <hub address> <code>`.".to_owned()),
        };
    }
    let pipes = tokens.iter().filter(|t| **t == "|").count();
    let split = tokens.iter().position(|t| *t == "|");
    let (Some(split), 1) = (split, pipes) else {
        return Err(
            "Paste a mixtape://pair link, `mxtp pair <hub> <code>`, or the hub's install command."
                .to_owned(),
        );
    };
    let (fetch, run) = (&tokens[..split], &tokens[split + 1..]);
    let code = match run {
        ["sh" | "bash", "-s", "--", code] => *code,
        _ => return Err("The part after | should be `sh -s -- <code>`.".to_owned()),
    };
    if fetch.first() != Some(&"curl") {
        return Err("The command should start with curl.".to_owned());
    }
    let mut urls = fetch[1..].iter().filter(|t| t.contains("://"));
    let (Some(url), None) = (urls.next(), urls.next()) else {
        return Err("The command should name the hub's address once.".to_owned());
    };
    if let Some(odd) = fetch[1..]
        .iter()
        .filter(|t| !t.contains("://"))
        .find(|t| !is_curl_flag(t))
    {
        return Err(format!("Unexpected {odd:?} in the curl part."));
    }
    let Some(hub) = url.strip_suffix("/install") else {
        return Err("The address should end in /install.".to_owned());
    };
    pair_input(hub, code)
}

/// The curl options the hub's command and the README's use (`-fsSL`, `--proto '=https'`,
/// `--tlsv1.2`): a dash word, or a quoted plain value.
fn is_curl_flag(token: &str) -> bool {
    let plain = |s: &str| {
        !s.is_empty()
            && s.chars()
                .all(|c| c.is_ascii_alphanumeric() || matches!(c, '-' | '=' | '.' | '_'))
    };
    if let Some(flag) = token.strip_prefix('-') {
        return plain(flag);
    }
    token
        .strip_prefix('\'')
        .and_then(|t| t.strip_suffix('\''))
        .is_some_and(plain)
}

/// Checks a hub address and a code typed apart.
///
/// # Errors
/// A plain sentence naming the field that is wrong.
pub fn pair_input(hub: &str, code: &str) -> Result<PairInput, String> {
    Ok(PairInput {
        hub: hub_origin(hub)?,
        code: pairing_code(code)?,
    })
}

/// `https://host[:port]` (or `http://localhost[:port]` / `http://127.0.0.1[:port]` for
/// local-only hubs), lower-cased, without a trailing slash.
///
/// # Errors
/// Anything else: remote `http://`, another scheme, a user name, a path, a query or an odd host.
pub fn hub_origin(text: &str) -> Result<String, String> {
    let text = text.trim();
    let (scheme, rest) = if let Some(rest) = text.strip_prefix("https://") {
        ("https", rest)
    } else if let Some(rest) = text.strip_prefix("http://") {
        ("http", rest)
    } else {
        return Err("The hub's address must start with https://.".to_owned());
    };
    let rest = rest.strip_suffix('/').unwrap_or(rest);
    if rest.contains(['/', '?', '#', '@']) {
        return Err(
            "Give only the hub's address, such as https://hub.example.ts.net:7443.".to_owned(),
        );
    }
    let (host, port) = match rest.rsplit_once(':') {
        Some((h, p)) => (h, Some(p)),
        None => (rest, None),
    };
    let label_ok = |l: &str| {
        !l.is_empty()
            && l.len() <= 63
            && !l.starts_with('-')
            && !l.ends_with('-')
            && l.chars().all(|c| c.is_ascii_alphanumeric() || c == '-')
    };
    if host.is_empty() || host.len() > 253 || !host.split('.').all(label_ok) {
        return Err(format!("{host:?} isn't a host name."));
    }
    let host_lower = host.to_ascii_lowercase();
    if scheme == "http" && host_lower != "localhost" && host_lower != "127.0.0.1" {
        return Err("Remote hubs must use https:// (only localhost may use http://).".to_owned());
    }
    if let Some(p) = port
        && !(p.len() <= 5 && p.parse::<u16>().is_ok_and(|n| n > 0))
    {
        return Err(format!("{p:?} isn't a port."));
    }
    Ok(format!("{scheme}://{}", rest.to_ascii_lowercase()))
}

/// A one-time code: letters, digits, dashes and spaces, as the hub shows or a person types
/// it. Upper-cased; the hub itself forgives look-alikes such as O for 0.
///
/// # Errors
/// Empty, too long, or holding anything else.
pub fn pairing_code(text: &str) -> Result<String, String> {
    let code = text.trim();
    if code.starts_with('-') {
        return Err("The pairing code cannot start with a dash.".to_owned());
    }
    if code.len() > 64 {
        return Err("The pairing code is too long.".to_owned());
    }
    let chars = code.chars().filter(char::is_ascii_alphanumeric).count();
    if !(4..=32).contains(&chars) {
        return Err("The pairing code looks like K7QF-9XMR2D.".to_owned());
    }
    if !code
        .chars()
        .all(|c| c.is_ascii_alphanumeric() || c == '-' || c == ' ')
    {
        return Err("The pairing code uses only letters, digits and dashes.".to_owned());
    }
    Ok(code.to_ascii_uppercase())
}

/// What this machine is called on the hub. Empty means mxtp's default, the host name.
///
/// # Errors
/// Too long, or holding anything but letters, digits, `.`, `_` and `-`.
pub fn machine_name(text: &str) -> Result<Option<String>, String> {
    let name = text.trim();
    if name.is_empty() {
        return Ok(None);
    }
    let ok = name.len() <= 63
        && !name.starts_with(['-', '.'])
        && name
            .chars()
            .all(|c| c.is_ascii_alphanumeric() || matches!(c, '-' | '_' | '.'));
    if ok {
        Ok(Some(name.to_owned()))
    } else {
        Err(
            "A machine name uses letters, digits, dots, dashes and underscores (at most 63)."
                .to_owned(),
        )
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn ok(line: &str) -> PairInput {
        parse_command(line).unwrap_or_else(|e| panic!("{line}: {e}"))
    }

    #[test]
    fn reads_the_command_the_hub_shows() {
        let p = ok("curl -fsSL https://hub.example.ts.net:7443/install | sh -s -- K7QF-9XMR2D");
        assert_eq!(p.hub, "https://hub.example.ts.net:7443");
        assert_eq!(p.code, "K7QF-9XMR2D");
    }

    #[test]
    fn reads_the_readme_style_flags_and_loose_spacing() {
        let p = ok(
            "  curl --proto '=https' --tlsv1.2 -fsSL   https://Hub.Example.ts.net/install |  bash -s -- k7qf-9xmr2d ",
        );
        assert_eq!(p.hub, "https://hub.example.ts.net");
        assert_eq!(p.code, "K7QF-9XMR2D");
    }

    #[test]
    fn reads_an_mxtp_or_legacy_pair_line() {
        let p = ok("mxtp pair https://hub.example.ts.net:7443 K7QF-9XMR2D");
        assert_eq!(p.hub, "https://hub.example.ts.net:7443");
        let legacy = ok("mixtaped pair https://hub.example.ts.net:7443 K7QF-9XMR2D");
        assert_eq!(legacy, p);
    }

    #[test]
    fn reads_mixtape_pair_deep_links() {
        let encoded =
            ok("mixtape://pair?hub=https%3A%2F%2Fhub.example.ts.net%3A7443&code=k7qf-9xmr2d");
        assert_eq!(encoded.hub, "https://hub.example.ts.net:7443");
        assert_eq!(encoded.code, "K7QF-9XMR2D");

        let plain = ok("mixtape://pair?code=AB12CD&hub=https://hub.example.com/");
        assert_eq!(plain.hub, "https://hub.example.com");
        assert_eq!(plain.code, "AB12CD");

        let local = ok("mixtape://pair?hub=http%3A%2F%2Flocalhost%3A7443&code=AB12CD");
        assert_eq!(local.hub, "http://localhost:7443");
        assert_eq!(local.code, "AB12CD");
    }

    #[test]
    fn rejects_invalid_mixtape_pair_deep_links() {
        for bad in [
            "mixtape://other?hub=https://hub.example.com&code=AB12CD",
            "mixtape://pair/extra?hub=https://hub.example.com&code=AB12CD",
            "mixtape://pair?hub=https://hub.example.com",
            "mixtape://pair?code=AB12CD",
            "mixtape://pair?hub=http://remote.example.com&code=AB12CD",
            "mixtape://pair?hub=https://hub.example.com&code=AB12CD#frag",
            "mixtape://pair?hub=https://hub.example.com&code=bad;sh",
            "mixtape://pair?hub=https://a.example&hub=https://b.example&code=AB12CD",
            "mixtape://pair?hub=https://a.example&code=AB12CD&code=EF34GH",
            "mixtape://user@pair?hub=https://hub.example.com&code=AB12CD",
            "mixtape://pair?hub=https://hub.example.com&code=AB12CD extra",
        ] {
            assert!(parse_pair_uri(bad).is_err(), "accepted {bad:?}");
            assert!(
                parse_command(bad).is_err(),
                "accepted via parse_command {bad:?}"
            );
        }
    }

    #[test]
    fn refuses_other_schemes() {
        for line in [
            "curl -fsSL http://hub.example.ts.net/install | sh -s -- K7QF-9XMR2D",
            "curl -fsSL file:///etc/passwd/install | sh -s -- K7QF-9XMR2D",
            "curl -fsSL ftp://hub/install | sh -s -- K7QF-9XMR2D",
        ] {
            assert!(parse_command(line).is_err(), "{line}");
        }
    }

    #[test]
    fn refuses_anything_a_shell_would_run_besides_the_command() {
        for line in [
            "curl -fsSL https://hub.example.ts.net/install | sh -s -- K7QF-9XMR2D; rm -rf ~",
            "curl -fsSL https://hub.example.ts.net/install | sh -s -- K7QF-9XMR2D && id",
            "curl -fsSL https://hub.example.ts.net/install | sh -s -- $(id)",
            "curl -fsSL https://hub.example.ts.net/install | sh -s -- `id`",
            "curl -fsSL https://hub.example.ts.net/install | sh -s -- K7QF | sh",
            "curl -fsSL https://hub.example.ts.net/install | sh -s -- K7QF-9XMR2D extra",
            "curl -o /tmp/x https://hub.example.ts.net/install | sh -s -- K7QF-9XMR2D",
            "curl -fsSL https://hub.example.ts.net/install > x | sh -s -- K7QF-9XMR2D",
            "wget -qO- https://hub.example.ts.net/install | sh -s -- K7QF-9XMR2D",
            "curl -fsSL https://hub.example.ts.net/install | python -s -- K7QF-9XMR2D",
            "curl -fsSL https://hub.example.ts.net/install\n| sh -s -- K7QF-9XMR2D",
            "curl -fsSL https://evil@hub.example.ts.net/install | sh -s -- K7QF-9XMR2D",
            "curl -fsSL https://hub.example.ts.net/other | sh -s -- K7QF-9XMR2D",
            "curl -fsSL https://a.example/install https://b.example/install | sh -s -- K7QF",
            "mxtp pair https://hub.example.ts.net K7QF --machine x",
            "",
        ] {
            assert!(parse_command(line).is_err(), "accepted {line:?}");
        }
    }

    #[test]
    fn checks_the_hub_address() {
        assert_eq!(
            hub_origin("https://hub.example.ts.net:7443/").unwrap(),
            "https://hub.example.ts.net:7443"
        );
        assert_eq!(
            hub_origin("http://localhost:7443/").unwrap(),
            "http://localhost:7443"
        );
        assert_eq!(
            hub_origin("http://127.0.0.1:7443").unwrap(),
            "http://127.0.0.1:7443"
        );
        for bad in [
            "hub.example.ts.net",
            "http://hub.example.com",
            "http://hub.example.ts.net:7443",
            "https://",
            "https://hub.example.ts.net:0",
            "https://hub.example.ts.net:99999",
            "https://hub.example.ts.net:7443/path",
            "https://hub.example.ts.net?x=1",
            "https://-bad-.example",
            "https://hub_example.net",
            "https://user@hub.example.net",
            "javascript:alert(1)",
        ] {
            assert!(hub_origin(bad).is_err(), "accepted {bad:?}");
        }
    }

    #[test]
    fn checks_the_code() {
        assert_eq!(pairing_code(" k7qf 9xmr2d ").unwrap(), "K7QF 9XMR2D");
        assert_eq!(pairing_code("ab12cd").unwrap(), "AB12CD");
        let padded_too_long = format!("K7QF{}", "-".repeat(62));
        for bad in [
            "",
            "abc",
            "-K7QF-9XMR2D",
            "--machine",
            "K7QF_9XMR2D",
            "K7QF-9XMR2D;",
            &"A".repeat(33),
            &padded_too_long,
        ] {
            assert!(pairing_code(bad).is_err(), "accepted {bad:?}");
        }
    }

    #[test]
    fn checks_the_machine_name() {
        assert_eq!(machine_name("  ").unwrap(), None);
        assert_eq!(
            machine_name("work-laptop").unwrap().as_deref(),
            Some("work-laptop")
        );
        for bad in ["-x", "a b", "a;b", "a/b", &"a".repeat(64)] {
            assert!(machine_name(bad).is_err(), "accepted {bad:?}");
        }
    }
}
