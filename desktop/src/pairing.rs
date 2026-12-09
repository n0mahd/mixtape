//! What the owner pastes to pair this machine: the hub's one-line install command
//! (`curl -fsSL <hub>/install | sh -s -- <code>`, from Machines → Add a machine), or a hub
//! address and a code typed apart. Nothing here runs anything: the result only becomes
//! separate arguments to `mxtp pair`, never a shell line.

use serde::Serialize;

/// A hub address and a pairing code, both checked.
#[derive(Clone, Debug, PartialEq, Eq, Serialize)]
pub struct PairInput {
    /// The hub's origin, `https://host[:port]`, with no path.
    pub hub: String,
    /// The one-time code, as shown (`K7QF-9XMR2D`); the hub reads look-alikes loosely.
    pub code: String,
}

/// Characters that would let a pasted line do more than the hub's command does.
const SHELL_META: &[char] = &[
    ';', '&', '$', '`', '(', ')', '<', '>', '\\', '"', '{', '}', '*', '?', '!', '#', '~',
];

/// Reads the install command the hub shows, or `mxtp pair <hub> <code>` (legacy `mixtaped pair` also accepted).
///
/// # Errors
/// A plain sentence saying what is wrong with the line.
pub fn parse_command(line: &str) -> Result<PairInput, String> {
    let line = line.trim();
    if line.is_empty() {
        return Err("Paste the command from the hub's Machines page.".to_owned());
    }
    if line.contains(['\n', '\r']) {
        return Err("Paste the command as one line.".to_owned());
    }
    if let Some(c) = line
        .chars()
        .find(|c| SHELL_META.contains(c) || c.is_control())
    {
        return Err(format!("That isn't the hub's command: it contains {c:?}."));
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
            "Expected the hub's command: curl … /install | sh -s -- <code>. Copy it from Machines → Add a machine."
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

/// `https://host[:port]`, lower-cased, without a trailing slash. Hubs only serve HTTPS,
/// because passkeys need it.
///
/// # Errors
/// Anything else: another scheme, a user name, a path, a query or an odd host.
pub fn hub_origin(text: &str) -> Result<String, String> {
    let text = text.trim();
    let Some(rest) = text.strip_prefix("https://") else {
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
    if let Some(p) = port
        && !(p.len() <= 5 && p.parse::<u16>().is_ok_and(|n| n > 0))
    {
        return Err(format!("{p:?} isn't a port."));
    }
    Ok(format!("https://{}", rest.to_ascii_lowercase()))
}

/// A one-time code: letters, digits, dashes and spaces, as the hub shows or a person types
/// it. Upper-cased; the hub itself forgives look-alikes such as O for 0.
///
/// # Errors
/// Empty, too long, or holding anything else.
pub fn pairing_code(text: &str) -> Result<String, String> {
    let code = text.trim();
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
        for bad in [
            "hub.example.ts.net",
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
        for bad in ["", "abc", "K7QF_9XMR2D", "K7QF-9XMR2D;", &"A".repeat(33)] {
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
