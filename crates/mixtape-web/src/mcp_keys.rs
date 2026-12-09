//! Keys on the MCP page: set, replace or remove a key in the hub's keystore.
//!
//! Each action needs a passkey session, its CSRF token and a fresh tap for that action
//! (decision 0038): `set_key` to set or replace one, `drop_key:<name>` to remove one. The
//! key travels once, from the form's write-only field to [`mixtape_keystore::Keystore::set`],
//! and is a `Secret` from the moment it is taken out of the form. The page never shows it
//! again: the field has no value attribute, the answer is a redirect, and refusals and log
//! lines name the key, never its value.

use axum::Form;
use axum::extract::{Path, State};
use axum::http::HeaderMap;
use axum::response::{IntoResponse, Redirect, Response};
use mixtape_keystore::Secret;

use crate::change::Owner;
use crate::{AppError, AppState};

/// The confirmation action for setting or replacing a key.
pub(crate) const CONFIRM_SET_KEY: &str = "set_key";

/// The confirmation action for removing key `name`.
pub(crate) fn confirm_drop_key(name: &str) -> String {
    format!("drop_key:{name}")
}

/// Whether `action` is one of this page's, for `/auth/confirm/start`.
pub(crate) fn known_action(s: &AppState, action: &str) -> bool {
    action == CONFIRM_SET_KEY
        || action == crate::mcp_bring_key::CONFIRM_BRING_IN_KEY
        || action
            .strip_prefix("drop_key:")
            .is_some_and(|name| s.gateway.as_ref().is_some_and(|gw| gw.keystore().has(name)))
}

fn field<'a>(form: &'a [(String, String)], key: &str) -> &'a str {
    form.iter()
        .find(|(k, _)| k == key)
        .map_or("", |(_, v)| v.as_str())
}

/// Takes the key out of the form, leaving an empty string in its place.
fn take_value(form: &mut [(String, String)]) -> Secret<String> {
    let value = form
        .iter_mut()
        .find(|(k, _)| k == "value")
        .map_or_else(String::new, |(_, v)| std::mem::take(v));
    Secret::new(value)
}

fn back(flash: &str) -> Response {
    Redirect::to(&format!("/mcp?key={flash}#keys")).into_response()
}

/// `POST /mcp/keys`: sets or replaces a key.
pub(crate) async fn set(
    State(s): State<AppState>,
    headers: HeaderMap,
    Owner {
        w,
        body: Form(mut form),
        ..
    }: Owner<Form<Vec<(String, String)>>>,
) -> Result<Response, AppError> {
    let value = take_value(&mut form);
    let Some(session) = w.auth.session_key(&headers) else {
        return Ok(crate::edit::forbidden("Sign in again to set a secret.\n"));
    };
    let name = field(&form, "name").trim().to_owned();
    if !w
        .auth
        .use_grant(field(&form, "grant"), &session, CONFIRM_SET_KEY)
    {
        return Ok(back("unconfirmed"));
    }
    let Some(gw) = &s.gateway else {
        return Err(AppError::NotFound);
    };
    if !mixtape_keystore::valid_name(&name) {
        return Ok(back("bad_name"));
    }
    let replaced = gw.keystore().has(&name);
    match gw.keystore().set(&name, &value) {
        Ok(()) => {
            gw.key_changed(&name);
            s.ui_events.bump();
            tracing::warn!(
                "MCP key {name} {}",
                if replaced { "replaced" } else { "set" }
            );
            Ok(Redirect::to(&format!(
                "/mcp?key={}&name={name}#keys",
                if replaced { "replaced" } else { "set" }
            ))
            .into_response())
        }
        Err(mixtape_keystore::KeystoreError::BadValue) => Ok(back("bad_value")),
        Err(mixtape_keystore::KeystoreError::NameLooksLikeKey) => Ok(back("name_like_key")),
        Err(e) => {
            tracing::warn!("MCP key {name} not saved: {e}");
            Ok(back("failed"))
        }
    }
}

/// `POST /mcp/keys/{name}/remove`: removes a key.
pub(crate) async fn remove(
    State(s): State<AppState>,
    headers: HeaderMap,
    Path(name): Path<String>,
    Owner {
        w,
        body: Form(form),
        ..
    }: Owner<Form<Vec<(String, String)>>>,
) -> Result<Response, AppError> {
    let Some(session) = w.auth.session_key(&headers) else {
        return Ok(crate::edit::forbidden(
            "Sign in again to remove a secret.\n",
        ));
    };
    if !w
        .auth
        .use_grant(field(&form, "grant"), &session, &confirm_drop_key(&name))
    {
        return Ok(back("unconfirmed"));
    }
    let Some(gw) = &s.gateway else {
        return Err(AppError::NotFound);
    };
    match gw.keystore().remove(&name) {
        Ok(_) => {
            gw.key_changed(&name);
            s.ui_events.bump();
            tracing::warn!("MCP key {name} removed");
            Ok(back("removed"))
        }
        Err(e) => {
            tracing::warn!("MCP key {name} not removed: {e}");
            Ok(back("failed"))
        }
    }
}

/// The line at the top of the page after a key action.
pub(crate) fn flash(key: &str, name: &str) -> String {
    let name = if mixtape_keystore::valid_name(name) {
        name
    } else {
        ""
    };
    match key {
        "set" => format!("Secret {name} saved. It is never shown again."),
        "replaced" => format!("Secret {name} replaced. It is never shown again."),
        "removed" => "Secret removed.".to_owned(),
        "unconfirmed" => "Confirm with your passkey to do that.".to_owned(),
        "bad_name" => "Name the secret with lowercase letters, digits, `.`, `-` or `_`.".to_owned(),
        "bad_value" => "A secret is one line of text, up to 16 KiB.".to_owned(),
        "name_like_key" => {
            "That name looks like a key itself. Name the secret after what it is for.".to_owned()
        }
        "failed" => "The secret couldn't be saved. Try again.".to_owned(),
        _ => String::new(),
    }
}

#[cfg(test)]
mod tests {
    use axum::body::Body;
    use axum::http::{Request, StatusCode, header};

    use crate::distribute::tests::{LOGIN, ORIGIN, SendHub, call, git};

    const KEY: &str = "test-key-not-real-0001";
    const OTHER: &str = "test-key-not-real-0002";

    fn form(hub: &SendHub, path: &str, body: &str) -> Request<Body> {
        Request::post(path)
            .header("tailscale-user-login", LOGIN)
            .header(header::ORIGIN, ORIGIN)
            .header(header::CONTENT_TYPE, "application/x-www-form-urlencoded")
            .header(
                header::COOKIE,
                format!("{}={}", crate::auth::COOKIE, hub.cookie),
            )
            .body(Body::from(body.to_owned()))
            .unwrap()
    }

    fn grant(hub: &SendHub, action: &str) -> String {
        let mut h = axum::http::HeaderMap::new();
        h.insert(
            header::COOKIE,
            format!("{}={}", crate::auth::COOKIE, hub.cookie)
                .parse()
                .unwrap(),
        );
        let w = hub.writer();
        w.auth.grant(&w.auth.session_key(&h).unwrap(), action)
    }

    fn stored(hub: &SendHub, name: &str) -> Option<String> {
        let gw = hub.state.gateway.as_ref().unwrap();
        gw.keystore().get(name).unwrap().map(|k| k.expose().clone())
    }

    /// Every file under `dir`, git objects included, holding `needle`.
    pub(crate) fn files_with(dir: &std::path::Path, needle: &str) -> Vec<String> {
        let mut out = Vec::new();
        let mut todo = vec![dir.to_path_buf()];
        while let Some(p) = todo.pop() {
            if p.is_dir() {
                todo.extend(std::fs::read_dir(&p).unwrap().map(|e| e.unwrap().path()));
            } else if std::fs::read(&p)
                .is_ok_and(|b| b.windows(needle.len()).any(|w| w == needle.as_bytes()))
            {
                out.push(p.display().to_string());
            }
        }
        out
    }

    #[tokio::test]
    async fn a_key_is_set_replaced_and_removed_behind_a_tap_and_never_shown() {
        let hub = SendHub::new();
        let csrf = hub.csrf.clone();
        let set = |grant: &str, name: &str, value: &str| {
            format!("csrf={csrf}&grant={grant}&name={name}&value={value}")
        };

        // No tap, no key.
        let (status, body) = call(
            &hub.app,
            form(&hub, "/mcp/keys", &set("made-up", "search", KEY)),
        )
        .await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        assert!(!body.contains(KEY));
        assert_eq!(stored(&hub, "search"), None);
        // A grant for another action doesn't do either.
        let wrong = grant(&hub, "create_token");
        call(
            &hub.app,
            form(&hub, "/mcp/keys", &set(&wrong, "search", KEY)),
        )
        .await;
        assert_eq!(stored(&hub, "search"), None);

        let g = grant(&hub, super::CONFIRM_SET_KEY);
        let (status, body) = call(&hub.app, form(&hub, "/mcp/keys", &set(&g, "search", KEY))).await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        assert!(!body.contains(KEY));
        assert_eq!(stored(&hub, "search").as_deref(), Some(KEY));
        // A grant works once.
        call(&hub.app, form(&hub, "/mcp/keys", &set(&g, "search", OTHER))).await;
        assert_eq!(stored(&hub, "search").as_deref(), Some(KEY));

        let (_, page) = call(&hub.app, hub.get("/mcp?key=set&name=search")).await;
        assert!(page.contains("Secret search saved. It is never shown again."));
        assert!(page.contains("id=\"key-search\""));
        assert!(!page.contains(KEY), "the key is never on the page");
        for input in page.split("<input").skip(1) {
            let tag = input.split('>').next().unwrap();
            if tag.contains("name=\"value\"") {
                assert!(
                    tag.contains("type=\"password\"") && !tag.contains("value=\""),
                    "{tag}"
                );
            }
        }

        let g = grant(&hub, super::CONFIRM_SET_KEY);
        call(&hub.app, form(&hub, "/mcp/keys", &set(&g, "search", OTHER))).await;
        assert_eq!(stored(&hub, "search").as_deref(), Some(OTHER));

        // Nothing the hub keeps or commits holds a key in plain text.
        for needle in [KEY, OTHER] {
            assert_eq!(
                files_with(&hub.writer().state_dir, needle),
                Vec::<String>::new()
            );
            assert_eq!(files_with(&hub.knowledge, needle), Vec::<String>::new());
        }
        assert_eq!(git(&hub.knowledge, &["status", "--porcelain"]), "");

        let (status, _) = call(
            &hub.app,
            form(
                &hub,
                "/mcp/keys/search/remove",
                &format!("csrf={csrf}&grant=x"),
            ),
        )
        .await;
        assert_eq!(status, StatusCode::SEE_OTHER);
        assert!(
            stored(&hub, "search").is_some(),
            "removing needs its own tap"
        );
        let g = grant(&hub, &super::confirm_drop_key("search"));
        call(
            &hub.app,
            form(
                &hub,
                "/mcp/keys/search/remove",
                &format!("csrf={csrf}&grant={g}"),
            ),
        )
        .await;
        assert_eq!(stored(&hub, "search"), None);

        // Without a session nothing happens at all.
        let mut no_session = form(
            &hub,
            "/mcp/keys",
            &set(&grant(&hub, super::CONFIRM_SET_KEY), "x", KEY),
        );
        no_session.headers_mut().remove(header::COOKIE);
        let (status, body) = call(&hub.app, no_session).await;
        assert_eq!(status, StatusCode::FORBIDDEN);
        assert!(!body.contains(KEY));
        assert_eq!(stored(&hub, "x"), None);
    }
}
