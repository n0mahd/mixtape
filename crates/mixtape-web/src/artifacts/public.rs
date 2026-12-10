//! The public listener (`artifact_bind` in `hub.toml`): a router of its own that holds
//! none of the hub's routes, never reads a cookie and never sets one. It serves:
//!
//! - a **public** artifact on an exact domain attached to it, or every public artifact by
//!   path (`/<slug>/…`) on an exact domain attached to all of them;
//! - `<slug>[--v<n>].<base>` on an active wildcard domain `*.<base>` (public only, never
//!   a merely shared one);
//! - share links, `/s/<token>[/~<grant>]/…`, on the share host (`artifact_public_url`),
//!   with a password page and `POST /s/<token>/__unlock` that answers with a signed path
//!   grant rather than a cookie;
//! - `/.well-known/mixtape-artifacts/<challenge>` for the domain check, and
//!   `/.well-known/mixtape-artifacts/ask?domain=…` for Caddy's on-demand TLS;
//!
//! and a plain 404 for everything else, on every host. With Artifacts off it is 404 for
//! everything.

use std::sync::Arc;

use axum::Router;
use axum::body::Body;
use axum::extract::{Request, State};
use axum::http::{HeaderMap, HeaderValue, Method, StatusCode, header};
use axum::response::{IntoResponse, Response};
use mixtape_core::artifacts::port::ArtifactStore;
use mixtape_core::artifacts::{
    Artifact, Domain, DomainName, DomainTarget, ShareLink, SiteRef, SiteSlug, VersionNo, Visibility,
};

use super::gate::{ArtifactResponse, Surface};
use super::serve::{self, Site};
use super::{blocking, share};
use crate::AppState;
use crate::clients::now;

/// The public listener's router. It shares nothing with [`crate::router`] but the state.
pub fn public_router(state: AppState) -> Router {
    Router::new()
        .fallback(handle)
        .with_state(state)
        .layer(axum::middleware::map_response(no_cookies))
}

/// Belt and braces: nothing here sets a cookie.
async fn no_cookies(mut res: Response) -> Response {
    res.headers_mut().remove(header::SET_COOKIE);
    res
}

fn not_found() -> Response {
    let mut res = (StatusCode::NOT_FOUND, "Not found.\n").into_response();
    res.headers_mut().insert(
        header::X_CONTENT_TYPE_OPTIONS,
        HeaderValue::from_static("nosniff"),
    );
    res.headers_mut()
        .insert(header::CACHE_CONTROL, HeaderValue::from_static("no-store"));
    res.extensions_mut().insert(ArtifactResponse);
    res
}

fn redirect(status: StatusCode, to: &str) -> Response {
    match HeaderValue::from_str(to) {
        Ok(v) => {
            let mut r = status.into_response();
            r.headers_mut().insert(header::LOCATION, v);
            r.headers_mut()
                .insert(header::CACHE_CONTROL, HeaderValue::from_static("no-store"));
            r.headers_mut().insert(
                header::REFERRER_POLICY,
                HeaderValue::from_static("no-referrer"),
            );
            r
        }
        Err(_) => not_found(),
    }
}

/// The request's host, lowercased, without its port.
fn host_of(headers: &HeaderMap) -> String {
    let h = headers
        .get(header::HOST)
        .and_then(|v| v.to_str().ok())
        .unwrap_or("");
    let h = if h.starts_with('[') {
        h.split(']').next().map_or(h, |x| x.trim_start_matches('['))
    } else {
        h.split(':').next().unwrap_or(h)
    };
    h.trim_end_matches('.').to_ascii_lowercase()
}

async fn handle(State(s): State<AppState>, req: Request) -> Response {
    let Some(store) = super::active(&s) else {
        return not_found();
    };
    let host = host_of(req.headers());
    let path = req.uri().path().to_owned();
    let query = req.uri().query().map(str::to_owned);
    let share_host = s.artifact_rt.public_host();
    if let Some(rest) = path.strip_prefix("/.well-known/mixtape-artifacts/") {
        if req.method() != Method::GET {
            return not_found();
        }
        return well_known(&s, store, rest, query.as_deref(), &host).await;
    }
    let on_share_host = share_host.as_deref() == Some(host.as_str());
    if req.method() == Method::POST {
        if on_share_host
            && let Some(token) = path
                .strip_prefix("/s/")
                .and_then(|r| r.strip_suffix("/__unlock"))
        {
            let token = token.to_owned();
            return unlock(&s, store, &token, req.into_body()).await;
        }
        return not_found();
    }
    if req.method() != Method::GET && req.method() != Method::HEAD {
        return not_found();
    }
    let headers = req.headers().clone();
    if on_share_host {
        return shared(&s, store, &path, query.as_deref(), &headers).await;
    }
    on_domain(&s, store, &host, &path, query.as_deref(), &headers).await
}

/// An artifact anyone may see, and the version a request names (its live one by
/// default). A numbered version is served only while it is one the owner made live on
/// the public artifact ([`Artifact::serves_publicly`]): never an agent's preview, never
/// one rolled back.
async fn public_site(
    s: &AppState,
    store: &Arc<dyn ArtifactStore>,
    r: &SiteRef,
) -> Option<(Artifact, VersionNo)> {
    let st = Arc::clone(store);
    let slug = r.slug().clone();
    let a = blocking(move || st.get(&slug)).await.ok()??;
    if a.visibility != Visibility::Public || a.deleted_at.is_some() {
        return None;
    }
    let v = match r.version() {
        Some(v) if a.serves_publicly(v) => v,
        Some(_) => return None,
        None => a.live?,
    };
    let _ = s;
    Some((a, v))
}

#[allow(clippy::too_many_arguments)] // one version, where and how it is served
async fn serve_version(
    s: &AppState,
    store: Arc<dyn ArtifactStore>,
    slug: &SiteSlug,
    v: VersionNo,
    prefix: String,
    surface: Surface,
    immutable: bool,
    rest: &str,
    query: Option<&str>,
    headers: &HeaderMap,
) -> Response {
    let st = Arc::clone(&store);
    let rt = Arc::clone(&s.artifact_rt);
    let slug2 = slug.clone();
    let Ok(Some(manifest)) = blocking(move || rt.manifests.get(st.as_ref(), &slug2, v)).await
    else {
        return not_found();
    };
    let site = Site {
        manifest,
        prefix,
        surface,
        immutable,
    };
    serve::respond(store, site, rest, query, headers).await
}

/// A custom domain's request.
async fn on_domain(
    s: &AppState,
    store: Arc<dyn ArtifactStore>,
    host: &str,
    path: &str,
    query: Option<&str>,
    headers: &HeaderMap,
) -> Response {
    let st = Arc::clone(&store);
    let Ok(domains) = blocking(move || st.domains()).await else {
        return not_found();
    };
    let exact = domains
        .iter()
        .find(|d| d.name == DomainName::Exact(host.to_owned()) && d.status.serves());
    if let Some(d) = exact {
        return match &d.target {
            DomainTarget::Artifact(slug) => {
                let r = SiteRef::Live(slug.clone());
                match public_site(s, &store, &r).await {
                    Some((a, v)) => {
                        serve_version(
                            s,
                            store,
                            &a.slug,
                            v,
                            String::new(),
                            Surface::Dedicated,
                            false,
                            path,
                            query,
                            headers,
                        )
                        .await
                    }
                    None => not_found(),
                }
            }
            DomainTarget::AllPublic => {
                let rest = path.trim_start_matches('/');
                let (seg, tail) = rest
                    .split_once('/')
                    .map_or((rest, None), |(a, b)| (a, Some(b)));
                let Ok(r) = SiteRef::parse(seg) else {
                    return not_found();
                };
                let Some((a, v)) = public_site(s, &store, &r).await else {
                    return not_found();
                };
                let Some(tail) = tail else {
                    return redirect(StatusCode::PERMANENT_REDIRECT, &format!("/{seg}/"));
                };
                serve_version(
                    s,
                    store,
                    &a.slug,
                    v,
                    format!("/{seg}"),
                    Surface::Dedicated,
                    r.version().is_some(),
                    &format!("/{tail}"),
                    query,
                    headers,
                )
                .await
            }
        };
    }
    if let Some((label, base)) = host.split_once('.')
        && wildcard_serves(&domains, base)
        && let Ok(r) = SiteRef::parse(label)
        && let Some((a, v)) = public_site(s, &store, &r).await
    {
        return serve_version(
            s,
            store,
            &a.slug,
            v,
            String::new(),
            Surface::Dedicated,
            r.version().is_some(),
            path,
            query,
            headers,
        )
        .await;
    }
    not_found()
}

fn wildcard_serves(domains: &[Domain], base: &str) -> bool {
    domains
        .iter()
        .any(|d| d.name == DomainName::Wildcard(base.to_owned()) && d.status.serves())
}

/// The live share link for a token, with its artifact.
async fn link_for(
    store: &Arc<dyn ArtifactStore>,
    token: &str,
) -> Option<(SiteSlug, ShareLink, Artifact)> {
    if !share::token_shape(token) {
        return None;
    }
    let hash = share::token_hash(token);
    let st = Arc::clone(store);
    let (slug, link) = blocking(move || st.find_share(&hash)).await.ok()??;
    let st = Arc::clone(store);
    let s2 = slug.clone();
    let a = blocking(move || st.get(&s2)).await.ok()??;
    if a.deleted_at.is_some() || !link.live(now()) {
        return None;
    }
    Some((slug, link, a))
}

/// `/s/<token>[/~<grant>]/…` on the share host.
async fn shared(
    s: &AppState,
    store: Arc<dyn ArtifactStore>,
    path: &str,
    query: Option<&str>,
    headers: &HeaderMap,
) -> Response {
    let Some(rest) = path.strip_prefix("/s/") else {
        return not_found();
    };
    let (token, after) = rest
        .split_once('/')
        .map_or((rest, None), |(t, a)| (t, Some(a)));
    let Some((slug, link, a)) = link_for(&store, token).await else {
        return not_found();
    };
    let Some(after) = after else {
        return redirect(StatusCode::PERMANENT_REDIRECT, &format!("/s/{token}/"));
    };
    let key = store.grant_key();
    let (prefix, sub) = if link.password.is_some() {
        let grant_and_rest = after.strip_prefix('~').and_then(|g| {
            let (grant, sub) = g.split_once('/').map_or((g, ""), |(a, b)| (a, b));
            share::check_grant(&key, &link, grant, now()).then(|| (grant.to_owned(), sub))
        });
        match grant_and_rest {
            Some((grant, sub)) => (format!("/s/{token}/~{grant}"), format!("/{sub}")),
            None if after.is_empty() => return unlock_page(token, StatusCode::OK, ""),
            None => return redirect(StatusCode::SEE_OTHER, &format!("/s/{token}/")),
        }
    } else {
        (format!("/s/{token}"), format!("/{after}"))
    };
    let Some(v) = link.version.or(a.live) else {
        return not_found();
    };
    let mut res = serve_version(
        s,
        store,
        &slug,
        v,
        prefix,
        Surface::SharedPath,
        link.version.is_some(),
        &sub,
        query,
        headers,
    )
    .await;
    // The token in the path is the capability: the shared page's own files load into its
    // opaque origin.
    super::gate::open_to_sandbox(headers, res.headers_mut());
    res
}

/// `POST /s/<token>/__unlock`: a password for a signed grant, never a cookie.
async fn unlock(s: &AppState, store: Arc<dyn ArtifactStore>, token: &str, body: Body) -> Response {
    let Some((_, link, _)) = link_for(&store, token).await else {
        return not_found();
    };
    let Some(hash) = link.password.clone() else {
        return redirect(StatusCode::SEE_OTHER, &format!("/s/{token}/"));
    };
    let Ok(bytes) = axum::body::to_bytes(body, 4096).await else {
        return unlock_page(token, StatusCode::BAD_REQUEST, "That form was too long.");
    };
    let password = form_urlencoded::parse(&bytes)
        .find(|(k, _)| k == "password")
        .map_or_default(|(_, v)| v.into_owned());
    if !s.artifact_rt.attempts.allow(&link.id) {
        return unlock_page(
            token,
            StatusCode::TOO_MANY_REQUESTS,
            "Too many tries. Wait 15 minutes, then try again.",
        );
    }
    let Ok(_permit) = s.artifact_rt.unlock.acquire().await else {
        return not_found();
    };
    let ok = tokio::task::spawn_blocking(move || share::verify_password(&password, &hash))
        .await
        .unwrap_or(false);
    if !ok {
        return unlock_page(token, StatusCode::FORBIDDEN, "That password isn't right.");
    }
    let grant = share::make_grant(&store.grant_key(), &link, now());
    redirect(StatusCode::SEE_OTHER, &format!("/s/{token}/~{grant}/"))
}

fn unlock_page(token: &str, status: StatusCode, error: &str) -> Response {
    let error = if error.is_empty() {
        String::new()
    } else {
        format!(
            "<p role=\"alert\"><strong>{}</strong></p>",
            serve::esc(error)
        )
    };
    let html = format!(
        "<!doctype html>\n<html lang=\"en\"><head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width, initial-scale=1\"><meta name=\"robots\" content=\"noindex\"><title>Password needed</title></head><body><main><h1>Password needed</h1><p>This shared page is protected. Enter the password you were given.</p>{error}<form method=\"post\" action=\"/s/{}/__unlock\"><label>Password <input type=\"password\" name=\"password\" required autocomplete=\"current-password\" autofocus></label> <button type=\"submit\">Open</button></form></main></body></html>\n",
        serve::esc(token)
    );
    let mut res = (
        status,
        [(header::CONTENT_TYPE, "text/html; charset=utf-8")],
        html,
    )
        .into_response();
    let h = res.headers_mut();
    h.insert(
        header::CONTENT_SECURITY_POLICY,
        HeaderValue::from_static(
            "default-src 'none'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'",
        ),
    );
    h.insert(header::X_FRAME_OPTIONS, HeaderValue::from_static("DENY"));
    h.insert(
        header::REFERRER_POLICY,
        HeaderValue::from_static("no-referrer"),
    );
    h.insert(
        "x-robots-tag",
        HeaderValue::from_static("noindex, nofollow"),
    );
    h.insert(
        header::X_CONTENT_TYPE_OPTIONS,
        HeaderValue::from_static("nosniff"),
    );
    h.insert(header::CACHE_CONTROL, HeaderValue::from_static("no-store"));
    res.extensions_mut().insert(ArtifactResponse);
    res
}

/// The domain check's challenge, and Caddy's on-demand TLS question.
async fn well_known(
    s: &AppState,
    store: Arc<dyn ArtifactStore>,
    rest: &str,
    query: Option<&str>,
    host: &str,
) -> Response {
    let st = Arc::clone(&store);
    let Ok(domains) = blocking(move || st.domains()).await else {
        return not_found();
    };
    if rest == "ask" {
        let asked = query.map_or_default(|q| {
            form_urlencoded::parse(q.as_bytes())
                .find(|(k, _)| k == "domain")
                .map_or_default(|(_, v)| v.trim_end_matches('.').to_ascii_lowercase())
        });
        if may_issue(s, &store, &domains, &asked).await {
            return (StatusCode::OK, "ok\n").into_response();
        }
        return not_found();
    }
    let known = domains.iter().find(|d| {
        d.challenge == rest
            && match &d.name {
                DomainName::Exact(n) => n == host,
                DomainName::Wildcard(base) => host
                    .strip_suffix(base.as_str())
                    .is_some_and(|l| l.ends_with('.') && !l[..l.len() - 1].contains('.')),
            }
    });
    match known {
        Some(d) => {
            let mut res = (
                StatusCode::OK,
                [(header::CONTENT_TYPE, "text/plain; charset=utf-8")],
                d.challenge.clone(),
            )
                .into_response();
            res.headers_mut()
                .insert(header::CACHE_CONTROL, HeaderValue::from_static("no-store"));
            res
        }
        None => not_found(),
    }
}

/// Whether Caddy may get a certificate for `asked`: the share host, an attached exact
/// domain, or a public artifact's name under an active wildcard.
async fn may_issue(
    s: &AppState,
    store: &Arc<dyn ArtifactStore>,
    domains: &[Domain],
    asked: &str,
) -> bool {
    if asked.is_empty() {
        return false;
    }
    if s.artifact_rt.public_host().as_deref() == Some(asked) {
        return true;
    }
    if domains
        .iter()
        .any(|d| d.name == DomainName::Exact(asked.to_owned()) && d.status.serves())
    {
        return true;
    }
    if let Some((label, base)) = asked.split_once('.')
        && wildcard_serves(domains, base)
        && let Ok(r) = SiteRef::parse(label)
    {
        return public_site(s, store, &r).await.is_some();
    }
    false
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn hosts_lose_their_ports() {
        let h = |v: &'static str| {
            let mut m = HeaderMap::new();
            m.insert(header::HOST, HeaderValue::from_static(v));
            host_of(&m)
        };
        assert_eq!(h("Docs.Example.org:8443"), "docs.example.org");
        assert_eq!(h("docs.example.org."), "docs.example.org");
        assert_eq!(h("[::1]:80"), "::1");
        assert_eq!(host_of(&HeaderMap::new()), "");
    }
}
