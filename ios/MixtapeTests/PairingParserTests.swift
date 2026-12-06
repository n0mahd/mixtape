import XCTest
@testable import Mixtape

final class PairingParserTests: XCTestCase {
    func testParsesFullMixtapedPairCommand() {
        let result = PairingParser.parseCommand("  mixtaped pair https://hub.example.ts.net:7443/ ab12cd \n")
        XCTAssertEqual(
            result,
            .success(PairingInput(hubURL: "https://hub.example.ts.net:7443", code: "AB12CD"))
        )
    }

    func testParsesQuotedCommandAndStripsPath() {
        let result = PairingParser.parseCommand("mixtaped pair 'https://HUB.Example.ts.net:7443/machines' \"xy-99-za\"")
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
        let result = PairingParser.parseCommand("mixtaped pair https://hub.example.ts.net:7443")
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
}
