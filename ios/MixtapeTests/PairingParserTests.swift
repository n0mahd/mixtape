import XCTest
@testable import Mixtape

final class PairingParserTests: XCTestCase {
    func testParsesFullMxtpPairCommand() {
        let result = PairingParser.parseCommand("  mxtp pair https://hub.example.ts.net:7443/ ab12cd \n")
        XCTAssertEqual(
            result,
            .success(PairingInput(hubURL: "https://hub.example.ts.net:7443", code: "AB12CD"))
        )
    }

    func testParsesLegacyMixtapedPairCommand() {
        let result = PairingParser.parseCommand("  mixtaped pair https://hub.example.ts.net:7443/ ab12cd \n")
        XCTAssertEqual(
            result,
            .success(PairingInput(hubURL: "https://hub.example.ts.net:7443", code: "AB12CD"))
        )
    }

    func testParsesQuotedCommandAndStripsPath() {
        let result = PairingParser.parseCommand("mxtp pair 'https://HUB.Example.ts.net:7443/machines' \"xy-99-za\"")
        XCTAssertEqual(
            result,
            .success(PairingInput(hubURL: "https://hub.example.ts.net:7443", code: "XY99ZA"))
        )
    }

    func testParsesManualInputsWithoutScheme() {
        let result = PairingParser.parse(hubURL: "hub.example.ts.net:7443", code: "cd 34 ef")
        XCTAssertEqual(
            result,
            .success(PairingInput(hubURL: "https://hub.example.ts.net:7443", code: "CD34EF"))
        )
    }

    func testStripsDefaultHttpsPort() {
        let result = PairingParser.normalizeHubOrigin("https://hub.example.com:443/")
        XCTAssertEqual(result, .success("https://hub.example.com"))
    }

    func testRejectsMissingCode() {
        let result = PairingParser.parseCommand("mxtp pair https://hub.example.ts.net:7443")
        XCTAssertEqual(result, .failure(.missingCode))
    }

    func testRejectsUnsupportedScheme() {
        let result = PairingParser.normalizeHubOrigin("ftp://hub.example.com")
        XCTAssertEqual(result, .failure(.insecureScheme))
    }

    func testRejectsInvalidCodeCharacters() {
        let result = PairingParser.parse(hubURL: "https://hub.example.ts.net:7443", code: "AB!@#")
        XCTAssertEqual(result, .failure(.invalidCode))
    }

    func testParsesMixtapeDeepLinkURL() {
        let url = URL(string: "mixtape://pair?hub=https%3A%2F%2Fhub.example.ts.net%3A7443&code=ab12cd")!
        XCTAssertEqual(
            PairingParser.parseURL(url),
            .success(PairingInput(hubURL: "https://hub.example.ts.net:7443", code: "AB12CD"))
        )
    }

    func testParsesMixtapeDeepLinkViaParseCommand() {
        let result = PairingParser.parseCommand("mixtape://pair?hub=https%3A%2F%2Fhub.example.ts.net%3A7443&code=xy99za")
        XCTAssertEqual(
            result,
            .success(PairingInput(hubURL: "https://hub.example.ts.net:7443", code: "XY99ZA"))
        )
    }

    func testRejectsNonPairMixtapeURL() {
        let url = URL(string: "mixtape://settings?hub=https%3A%2F%2Fhub.example.ts.net%3A7443&code=AB12CD")!
        XCTAssertEqual(PairingParser.parseURL(url), .failure(.invalidHubURL))
    }
}
