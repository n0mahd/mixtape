import Foundation
import SafariServices

/// Native message handler for the Mixtape Safari Web Extension.
/// Holds the hub client token strictly inside native Swift via the shared iOS Keychain Access Group;
/// neither the token nor raw cookie values are ever returned to JavaScript or logged.
final class SafariWebExtensionHandler: NSObject, NSExtensionRequestHandling {
    private let keychain: KeychainStore
    private let client: HubClient

    override init() {
        self.keychain = .shared
        self.client = .shared
        super.init()
    }

    func beginRequest(with context: NSExtensionContext) {
        let request = context.inputItems.first as? NSExtensionItem
        let rawMessage: Any?
        if #available(iOS 15.0, macOS 11.0, *) {
            rawMessage = request?.userInfo?[SFExtensionMessageKey]
        } else {
            rawMessage = request?.userInfo?["message"]
        }

        let payload = (rawMessage as? [String: Any]) ?? [:]
        let action = (payload["action"] as? String) ?? "status"

        Task {
            let reply = await handle(action: action, payload: payload)
            let response = NSExtensionItem()
            if #available(iOS 15.0, macOS 11.0, *) {
                response.userInfo = [SFExtensionMessageKey: reply]
            } else {
                response.userInfo = ["message": reply]
            }
            context.completeRequest(returningItems: [response], completionHandler: nil)
        }
    }

    private func handle(action: String, payload: [String: Any]) async -> [String: Any] {
        guard let paired = keychain.load() else {
            return [
                "ok": true,
                "paired": false,
                "error": "Open the Mixtape app to pair this iPhone with your hub first.",
            ]
        }

        switch action {
        case "status":
            return await handleStatus(paired: paired, host: payload["host"] as? String)
        case "reportSeen":
            return await handleReportSeen(
                paired: paired,
                host: payload["host"] as? String ?? "",
                cookieCount: payload["cookieCount"] as? Int ?? 0
            )
        case "sync":
            return await handleSync(
                paired: paired,
                host: payload["host"] as? String ?? "",
                rawCookies: payload["cookies"] as? [[String: Any]] ?? []
            )
        default:
            return [
                "ok": false,
                "paired": true,
                "error": "Unknown extension action.",
            ]
        }
    }

    private func handleStatus(paired: PairedHub, host: String?) async -> [String: Any] {
        do {
            let policy = try await client.fetchPolicy(paired: paired)
            var out: [String: Any] = [
                "ok": true,
                "paired": true,
                "hub": paired.hub,
                "machine": paired.machine,
                "cookiesUrl": paired.cookiesPageURL?.absoluteString ?? paired.hub,
                "settingsUrl": paired.settingsPageURL?.absoluteString ?? paired.hub,
                "enabled": policy.enabled,
                "role": policy.role.rawValue,
                "isSource": policy.role.isSource,
            ]

            if let host, !host.isEmpty {
                if let siteDomain = CookieFilter.normalizeDomain(host) {
                    let hardHosts = CookieFilter.effectiveHardBlockHosts(
                        pairedHubHost: paired.hubHost,
                        policy: policy
                    )
                    let status = policy.policy.domainStatus(
                        domain: siteDomain,
                        hardBlockHosts: hardHosts
                    )
                    out["siteDomain"] = siteDomain
                    out["domainStatus"] = status.rawValue
                } else {
                    out["domainStatus"] = "invalid"
                }
            }
            return out
        } catch {
            return [
                "ok": false,
                "paired": true,
                "hub": paired.hub,
                "machine": paired.machine,
                "cookiesUrl": paired.cookiesPageURL?.absoluteString ?? paired.hub,
                "settingsUrl": paired.settingsPageURL?.absoluteString ?? paired.hub,
                "error": error.localizedDescription,
            ]
        }
    }

    private func handleReportSeen(paired: PairedHub, host: String, cookieCount: Int) async -> [String: Any] {
        guard let siteDomain = CookieFilter.normalizeDomain(host) else {
            return ["ok": false, "paired": true, "error": "This page cannot have synced cookies."]
        }

        do {
            let policy = try await client.fetchPolicy(paired: paired)
            let hardHosts = CookieFilter.effectiveHardBlockHosts(pairedHubHost: paired.hubHost, policy: policy)
            if policy.policy.domainStatus(domain: siteDomain, hardBlockHosts: hardHosts) == .hardBlocked {
                return ["ok": false, "paired": true, "error": "This site is protected and cannot be synced."]
            }
            guard CookieFilter.shouldReportSeen(
                domain: siteDomain,
                pairedHubHost: paired.hubHost,
                policy: policy
            ) else {
                return [
                    "ok": true,
                    "paired": true,
                    "domain": siteDomain,
                    "cookiesUrl": paired.cookiesPageURL?.absoluteString ?? paired.hub,
                ]
            }
            let count = max(0, min(cookieCount, 5000))
            _ = try await client.reportSeen(paired: paired, domain: siteDomain, cookieCount: count)
            return [
                "ok": true,
                "paired": true,
                "domain": siteDomain,
                "cookiesUrl": paired.cookiesPageURL?.absoluteString ?? paired.hub,
            ]
        } catch {
            return [
                "ok": false,
                "paired": true,
                "error": error.localizedDescription,
            ]
        }
    }

    private func handleSync(
        paired: PairedHub,
        host: String,
        rawCookies: [[String: Any]]
    ) async -> [String: Any] {
        do {
            let policy = try await client.fetchPolicy(paired: paired)
            let cookiesURL = paired.cookiesPageURL?.absoluteString ?? paired.hub
            let settingsURL = paired.settingsPageURL?.absoluteString ?? paired.hub

            guard policy.enabled else {
                return [
                    "ok": false,
                    "paired": true,
                    "reason": "disabled",
                    "settingsUrl": settingsURL,
                    "error": "Cookie sync is off on your hub. Turn it on in Settings.",
                ]
            }

            guard policy.role.isSource else {
                return [
                    "ok": false,
                    "paired": true,
                    "reason": "notSource",
                    "cookiesUrl": cookiesURL,
                    "error": "Allow this iPhone as a Source on your hub's Cookies page first.",
                ]
            }

            let parsedCookies = parseBrowserCookies(rawCookies)
            guard let prepared = CookieFilter.prepareSiteSync(
                pageHost: host,
                cookies: parsedCookies,
                pairedHubHost: paired.hubHost,
                policy: policy
            ) else {
                return [
                    "ok": false,
                    "paired": true,
                    "reason": "invalidDomain",
                    "error": "Local addresses and IP literals cannot sync cookies.",
                ]
            }

            if prepared.status == .hardBlocked {
                return [
                    "ok": false,
                    "paired": true,
                    "reason": "hardBlocked",
                    "error": "Your hub's own cookies are always protected and never leave Safari.",
                ]
            }

            if prepared.keptCookies.isEmpty && prepared.status != .kept {
                // Report metadata-only count only when the policy allows observing this domain
                // (never for non-allowlisted domains in Allowlist mode).
                if prepared.totalValidCookies > 0
                    && CookieFilter.shouldReportSeen(
                        domain: prepared.siteDomain,
                        pairedHubHost: paired.hubHost,
                        policy: policy
                    )
                {
                    _ = try? await client.reportSeen(
                        paired: paired,
                        domain: prepared.siteDomain,
                        cookieCount: prepared.totalValidCookies
                    )
                }
                return [
                    "ok": false,
                    "paired": true,
                    "reason": prepared.status == .revoked ? "revoked" : "notKept",
                    "domain": prepared.siteDomain,
                    "cookiesUrl": cookiesURL,
                    "error": prepared.status == .revoked
                        ? "\(prepared.siteDomain) is revoked on your hub. Allow it on the Cookies page to sync."
                        : "\(prepared.siteDomain) isn't kept on your hub yet. Tap Open Cookies to add it, then tap Sync again.",
                ]
            }

            if prepared.keptCookies.isEmpty {
                return [
                    "ok": true,
                    "paired": true,
                    "domain": prepared.siteDomain,
                    "accepted": 0,
                    "dropped": 0,
                    "message": "No active cookies found for \(prepared.siteDomain) in Safari.",
                ]
            }

            guard CookieFilter.shouldReportSeen(
                domain: prepared.siteDomain,
                pairedHubHost: paired.hubHost,
                policy: policy
            ) else {
                return [
                    "ok": false,
                    "paired": true,
                    "reason": prepared.status == .revoked ? "revoked" : "notKept",
                    "domain": prepared.siteDomain,
                    "cookiesUrl": cookiesURL,
                    "error": "\(prepared.siteDomain) isn't kept on your hub yet. Tap Open Cookies to add it, then tap Sync again.",
                ]
            }

            let answer = try await client.pushSite(
                paired: paired,
                domain: prepared.siteDomain,
                totalValidCookies: prepared.totalValidCookies,
                cookies: prepared.keptCookies
            )

            return [
                "ok": true,
                "paired": true,
                "domain": prepared.siteDomain,
                "accepted": answer.accepted,
                "dropped": answer.dropped,
                "cookiesUrl": cookiesURL,
            ]
        } catch {
            return [
                "ok": false,
                "paired": true,
                "error": error.localizedDescription,
            ]
        }
    }

    private func parseBrowserCookies(_ items: [[String: Any]]) -> [BrowserCookie] {
        items.compactMap { dict in
            guard let domain = dict["domain"] as? String,
                  let name = dict["name"] as? String,
                  let value = dict["value"] as? String
            else {
                return nil
            }
            let path = (dict["path"] as? String) ?? "/"
            let hostOnly = (dict["hostOnly"] as? Bool) ?? false
            let secure = (dict["secure"] as? Bool) ?? false
            let httpOnly = (dict["httpOnly"] as? Bool) ?? false
            let sameSite = dict["sameSite"] as? String
            let expirationDate: Double?
            if let d = dict["expirationDate"] as? Double {
                expirationDate = d
            } else if let n = dict["expirationDate"] as? NSNumber {
                expirationDate = n.doubleValue
            } else {
                expirationDate = nil
            }
            return BrowserCookie(
                domain: domain,
                name: name,
                value: value,
                path: path,
                hostOnly: hostOnly,
                secure: secure,
                httpOnly: httpOnly,
                sameSite: sameSite,
                expirationDate: expirationDate
            )
        }
    }
}
