//! Inline SVG QR code renderer (Error Correction Level M, versions 1–10) for pairing an iPhone
//! from `/machines`, backed by the `qrcode` crate.

use std::fmt::Write as _;

use qrcode::{Color, EcLevel, QrCode, Version};

const QUIET_ZONE: usize = 4;
const MAX_VERSION: i16 = 10;
/// ISO/IEC 18004 Version 10 Level M upper bound (numeric mode), rejecting huge inputs up front.
const MAX_PAYLOAD_BYTES: usize = 513;

/// Encodes `payload` into a single-path QR code SVG with a 4-module white quiet zone.
/// Returns `None` if `payload` does not fit within version 10 at Error Correction Level M.
#[must_use]
pub(crate) fn svg(payload: &str) -> Option<String> {
    if payload.len() > MAX_PAYLOAD_BYTES {
        return None;
    }
    let code = QrCode::with_error_correction_level(payload.as_bytes(), EcLevel::M).ok()?;
    if !matches!(code.version(), Version::Normal(1..=MAX_VERSION)) {
        return None;
    }
    let size = code.width();
    let total = size + QUIET_ZONE * 2;
    let mut out = String::with_capacity(size * size * 4);
    let _ = write!(
        out,
        "<svg class=\"pair-qr\" viewBox=\"0 0 {total} {total}\" role=\"img\" aria-label=\"QR code to pair an iPhone\" shape-rendering=\"crispEdges\"><rect width=\"{total}\" height=\"{total}\" fill=\"#fff\"/><path fill=\"#111\" d=\""
    );
    for y in 0..size {
        let mut x = 0;
        while x < size {
            if code[(x, y)] == Color::Dark {
                let start = x;
                while x < size && code[(x, y)] == Color::Dark {
                    x += 1;
                }
                let run = x - start;
                let _ = write!(
                    out,
                    "M{} {}h{run}v1h-{run}z",
                    start + QUIET_ZONE,
                    y + QUIET_ZONE
                );
            } else {
                x += 1;
            }
        }
    }
    out.push_str("\"/></svg>");
    Some(out)
}

/// Builds the `mixtape://pair?hub=...&code=...` deep-link payload for a pairing QR code.
#[must_use]
pub(crate) fn pair_uri(origin: &str, code: &str) -> String {
    let encoded: String = form_urlencoded::Serializer::new(String::new())
        .append_pair("hub", origin)
        .append_pair("code", code)
        .finish();
    format!("mixtape://pair?{encoded}")
}

#[cfg(test)]
mod tests {
    use super::*;

    /// Parses `M{x} {y}h{run}v1h-{run}z` commands from the SVG path back into a boolean grid.
    fn rasterize_svg_path(svg: &str, total: usize) -> Vec<Vec<bool>> {
        let d = svg
            .split("d=\"")
            .nth(1)
            .and_then(|rest| rest.split('"').next())
            .expect("path d attribute");
        let mut grid = vec![vec![false; total]; total];
        for seg in d.split('z').filter(|s| !s.is_empty()) {
            let (coords, rest) = seg.strip_prefix('M').unwrap().split_once('h').unwrap();
            let (xs, ys) = coords.split_once(' ').unwrap();
            let (run_s, _) = rest.split_once("v1h-").unwrap();
            let (x, y, run): (usize, usize, usize) = (
                xs.parse().unwrap(),
                ys.parse().unwrap(),
                run_s.parse().unwrap(),
            );
            for dx in 0..run {
                grid[y][x + dx] = true;
            }
        }
        grid
    }

    #[test]
    fn pair_uri_encodes_origin_and_code() {
        let uri = pair_uri("https://hub.tailnet.ts.net:7443", "AB12CD");
        assert_eq!(
            uri,
            "mixtape://pair?hub=https%3A%2F%2Fhub.tailnet.ts.net%3A7443&code=AB12CD"
        );
        let out = svg(&uri).expect("fits easily within version 10");
        assert!(out.starts_with("<svg class=\"pair-qr\" viewBox=\"0 0 "));
        assert!(out.contains("role=\"img\" aria-label=\"QR code to pair an iPhone\""));
        assert!(out.contains("shape-rendering=\"crispEdges\""));
        assert!(out.contains("<rect width=\""));
        assert!(out.contains("fill=\"#fff\"/>"));
        assert!(out.contains("path fill=\"#111\" d=\"M"));
        assert!(out.ends_with("\"/></svg>"));
    }

    #[test]
    fn svg_matches_module_matrix_quiet_zone_and_finders() {
        let payload = "01234567";
        let code = QrCode::with_error_correction_level(payload.as_bytes(), EcLevel::M).unwrap();
        assert_eq!(code.version(), Version::Normal(1));
        assert_eq!(code.error_correction_level(), EcLevel::M);
        assert_eq!(code.width(), 21);

        let out = svg(payload).expect("version 1 fits");
        let total = 21 + QUIET_ZONE * 2;
        assert!(out.contains(&format!("viewBox=\"0 0 {total} {total}\"")));

        let grid = rasterize_svg_path(&out, total);
        let symbol = QUIET_ZONE..QUIET_ZONE + 21;
        for (y, row) in grid.iter().enumerate() {
            for (x, &painted) in row.iter().enumerate() {
                let in_symbol = symbol.contains(&x) && symbol.contains(&y);
                let expected = in_symbol && code[(x - QUIET_ZONE, y - QUIET_ZONE)] == Color::Dark;
                assert_eq!(painted, expected, "mismatch at ({x}, {y})");
            }
        }
        // Top-left, top-right, and bottom-left 7x7 finder corners must be dark.
        for (fx, fy) in [(0, 0), (14, 0), (0, 14)] {
            assert!(grid[QUIET_ZONE + fy][QUIET_ZONE + fx]);
            assert!(grid[QUIET_ZONE + fy + 3][QUIET_ZONE + fx + 3]);
        }
    }

    #[test]
    fn svg_never_interpolates_raw_payload_text() {
        let hostile = "mixtape://pair?hub=https://x.test/<script>&code=\"><svg>";
        let out = svg(hostile).expect("short payload encodes");
        assert!(!out.contains("<script"));
        assert!(!out.contains("x.test"));
        assert_eq!(out.matches("<svg").count(), 1);
    }

    #[test]
    fn rejects_payload_past_version_10_capacity() {
        let max_v10_bytes = "a".repeat(213);
        let max_svg = svg(&max_v10_bytes).expect("213 bytes fits in version 10 Level M");
        assert!(max_svg.contains("viewBox=\"0 0 65 65\""));

        assert!(svg(&"a".repeat(214)).is_none());
        assert!(svg(&"a".repeat(250)).is_none());
        assert!(svg(&"0".repeat(600)).is_none());
    }
}
