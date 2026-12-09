import Foundation

/// Parsed hub origin and one-time pairing code from either a pasted `mxtp pair ...`
/// command or manual form inputs.
public struct PairingInput: Equatable, Sendable {
    public let hubURL: String
    public let code: String

    public init(hubURL: String, code: String) {
        self.hubURL = hubURL
        self.code = code
    }
}

public enum PairingParseError: LocalizedError, Equatable {
    case emptyInput
    case invalidHubURL
    case insecureScheme
    case missingCode
    case invalidCode

    public var errorDescription: String? {
        switch self {
        case .emptyInput:
            return "Paste your hub's pairing command or enter the hub address and code."
        case .invalidHubURL:
            return "Enter a valid hub address (for example, https://hub.tailnet.ts.net:7443)."
        case .insecureScheme:
            return "Hub address must start with https:// (or http:// for local testing)."
        case .missingCode:
            return "Include the 6-character pairing code from your hub's Machines page."
        case .invalidCode:
            return "Pairing codes are 6 letters or numbers (for example, AB12CD)."
        }
    }
}

public enum PairingParser {
    /// Parses a `mixtape://pair?hub=<url>&code=<code>` deep-link URL (from a QR code).
    public static func parseURL(_ url: URL) -> Result<PairingInput, PairingParseError> {
        guard let components = URLComponents(url: url, resolvingAgainstBaseURL: false),
              components.scheme?.lowercased() == "mixtape"
        else {
            return .failure(.invalidHubURL)
        }
        let host = components.host?.lowercased() ?? ""
        let path = components.path.lowercased()
        guard host == "pair" || path == "/pair" || path == "pair" else {
            return .failure(.invalidHubURL)
        }
        let items = components.queryItems ?? []
        let hub = items.first(where: { $0.name == "hub" })?.value ?? ""
        let code = items.first(where: { $0.name == "code" })?.value ?? ""
        return parse(hubURL: hub, code: code)
    }

    /// Parses a pasted `mxtp pair <url> <code>` (or legacy `mixtaped pair`) command, `<url> <code>`, or `mixtape://pair?...` URI.
    public static func parseCommand(_ raw: String) -> Result<PairingInput, PairingParseError> {
        let cleaned = raw.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !cleaned.isEmpty else {
            return .failure(.emptyInput)
        }

        if cleaned.lowercased().hasPrefix("mixtape://"), let url = URL(string: cleaned) {
            return parseURL(url)
        }

        let tokens = cleaned
            .split(whereSeparator: { $0.isWhitespace })
            .map { stripQuotes(String($0)) }
            .filter { !$0.isEmpty }

        guard !tokens.isEmpty else {
            return .failure(.emptyInput)
        }

        // Find the first token that looks like a URL or host[:port].
        var urlIndex: Int?
        for (idx, token) in tokens.enumerated() {
            if token.hasPrefix("https://") || token.hasPrefix("http://") {
                urlIndex = idx
                break
            }
        }

        if urlIndex == nil {
            // Accept `mxtp pair hub.example.ts.net:7443 ABC123` (or legacy `mixtaped pair`) without explicit scheme.
            var start = 0
            if tokens[start].lowercased() == "mxtp" || tokens[start].lowercased() == "mixtaped" { start += 1 }
            if start < tokens.count && tokens[start].lowercased() == "pair" { start += 1 }
            while start < tokens.count && tokens[start].hasPrefix("-") {
                start += 1
            }
            if start < tokens.count {
                urlIndex = start
            }
        }

        guard let uIdx = urlIndex else {
            return .failure(.invalidHubURL)
        }

        let rawURL = tokens[uIdx]
        let remaining = tokens.dropFirst(uIdx + 1).filter { !$0.hasPrefix("-") }
        guard let rawCode = remaining.first else {
            return .failure(.missingCode)
        }

        return parse(hubURL: rawURL, code: rawCode)
    }

    /// Normalizes a manual hub address + pairing code pair.
    public static func parse(hubURL rawURL: String, code rawCode: String) -> Result<PairingInput, PairingParseError> {
        let normalizedURL: String
        switch normalizeHubOrigin(rawURL) {
        case .success(let origin):
            normalizedURL = origin
        case .failure(let err):
            return .failure(err)
        }

        let cleanCode = rawCode
            .trimmingCharacters(in: .whitespacesAndNewlines)
            .replacingOccurrences(of: "-", with: "")
            .replacingOccurrences(of: " ", with: "")
            .uppercased()

        guard !cleanCode.isEmpty else {
            return .failure(.missingCode)
        }
        guard cleanCode.count >= 4, cleanCode.count <= 32,
              cleanCode.unicodeScalars.allSatisfy({ CharacterSet.alphanumerics.contains($0) })
        else {
            return .failure(.invalidCode)
        }

        return .success(PairingInput(hubURL: normalizedURL, code: cleanCode))
    }

    /// Normalizes a hub address into its origin (`scheme://host[:port]`), stripping paths/trailing slashes.
    public static func normalizeHubOrigin(_ raw: String) -> Result<String, PairingParseError> {
        var trimmed = stripQuotes(raw.trimmingCharacters(in: .whitespacesAndNewlines))
        guard !trimmed.isEmpty else {
            return .failure(.invalidHubURL)
        }

        if !trimmed.contains("://") {
            trimmed = "https://" + trimmed
        }

        guard let components = URLComponents(string: trimmed),
              let scheme = components.scheme?.lowercased(),
              let host = components.host, !host.isEmpty
        else {
            return .failure(.invalidHubURL)
        }

        guard scheme == "https" || scheme == "http" else {
            return .failure(.insecureScheme)
        }

        let formattedHost = host.contains(":") ? "[\(host)]" : host.lowercased()
        if let port = components.port {
            let isDefault = (scheme == "https" && port == 443) || (scheme == "http" && port == 80)
            if isDefault {
                return .success("\(scheme)://\(formattedHost)")
            }
            return .success("\(scheme)://\(formattedHost):\(port)")
        }
        return .success("\(scheme)://\(formattedHost)")
    }

    private static func stripQuotes(_ s: String) -> String {
        if (s.hasPrefix("\"") && s.hasSuffix("\"")) || (s.hasPrefix("'") && s.hasSuffix("'")) {
            return String(s.dropFirst().dropLast())
        }
        return s
    }
}
