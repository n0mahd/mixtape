//! Zero-dependency ISO/IEC 18004 QR Code encoder (Byte mode, Error Correction Level M,
//! versions 1–10) that renders a single-path inline SVG for pairing an iPhone from `/machines`.

use std::fmt::Write as _;

/// Error Correction Level M specification for versions 1–10.
struct VersionSpec {
    version: usize,
    ec_per_block: usize,
    /// `(block_count, data_codewords_per_block)` for group 1 and optional group 2.
    groups: &'static [(usize, usize)],
    /// Alignment pattern center coordinates (empty for version 1).
    alignment: &'static [usize],
}

const VERSIONS: &[VersionSpec] = &[
    VersionSpec {
        version: 1,
        ec_per_block: 10,
        groups: &[(1, 16)],
        alignment: &[],
    },
    VersionSpec {
        version: 2,
        ec_per_block: 16,
        groups: &[(1, 28)],
        alignment: &[6, 18],
    },
    VersionSpec {
        version: 3,
        ec_per_block: 26,
        groups: &[(1, 44)],
        alignment: &[6, 22],
    },
    VersionSpec {
        version: 4,
        ec_per_block: 18,
        groups: &[(2, 32)],
        alignment: &[6, 26],
    },
    VersionSpec {
        version: 5,
        ec_per_block: 24,
        groups: &[(2, 43)],
        alignment: &[6, 30],
    },
    VersionSpec {
        version: 6,
        ec_per_block: 16,
        groups: &[(4, 27)],
        alignment: &[6, 34],
    },
    VersionSpec {
        version: 7,
        ec_per_block: 18,
        groups: &[(4, 31)],
        alignment: &[6, 22, 38],
    },
    VersionSpec {
        version: 8,
        ec_per_block: 22,
        groups: &[(2, 38), (2, 39)],
        alignment: &[6, 24, 42],
    },
    VersionSpec {
        version: 9,
        ec_per_block: 22,
        groups: &[(3, 36), (2, 37)],
        alignment: &[6, 26, 46],
    },
    VersionSpec {
        version: 10,
        ec_per_block: 26,
        groups: &[(4, 43), (1, 44)],
        alignment: &[6, 28, 50],
    },
];

/// Encodes `payload` into a QR code SVG with a 4-module white quiet zone.
/// Returns `None` if `payload` exceeds version 10 Level M byte capacity (213 bytes).
#[must_use]
pub(crate) fn svg(payload: &str) -> Option<String> {
    let grid = encode(payload.as_bytes())?;
    let size = grid.size;
    let quiet = 4;
    let total = size + quiet * 2;
    let mut out = String::with_capacity(size * size * 4);
    let _ = write!(
        out,
        "<svg class=\"pair-qr\" viewBox=\"0 0 {total} {total}\" role=\"img\" aria-label=\"QR code to pair an iPhone\" shape-rendering=\"crispEdges\"><rect width=\"{total}\" height=\"{total}\" fill=\"#fff\"/><path fill=\"#111\" d=\""
    );
    for y in 0..size {
        let mut x = 0;
        while x < size {
            if grid.get(x, y) {
                let start = x;
                while x < size && grid.get(x, y) {
                    x += 1;
                }
                let run = x - start;
                let _ = write!(out, "M{} {}h{run}v1h-{run}z", start + quiet, y + quiet);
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

struct Grid {
    size: usize,
    modules: Vec<bool>,
    reserved: Vec<bool>,
}

impl Grid {
    fn new(size: usize) -> Self {
        Self {
            size,
            modules: vec![false; size * size],
            reserved: vec![false; size * size],
        }
    }

    fn get(&self, x: usize, y: usize) -> bool {
        self.modules[y * self.size + x]
    }

    fn set_function(&mut self, x: usize, y: usize, dark: bool) {
        let i = y * self.size + x;
        self.modules[i] = dark;
        self.reserved[i] = true;
    }

    fn is_reserved(&self, x: usize, y: usize) -> bool {
        self.reserved[y * self.size + x]
    }
}

fn encode(data: &[u8]) -> Option<Grid> {
    let spec = VERSIONS.iter().find(|v| {
        let cap_bytes: usize = v.groups.iter().map(|&(n, d)| n * d).sum();
        let len_bits = if v.version <= 9 { 8 } else { 16 };
        let needed_bits = 4 + len_bits + data.len() * 8;
        needed_bits <= cap_bytes * 8
    })?;

    let codewords = make_codewords(data, spec);
    let size = spec.version * 4 + 17;
    let mut base = Grid::new(size);
    draw_function_patterns(&mut base, spec);
    place_codewords(&mut base, &codewords);

    let mut best_grid = None;
    let mut best_penalty = u32::MAX;
    for mask in 0u8..8 {
        let mut candidate = Grid {
            size: base.size,
            modules: base.modules.clone(),
            reserved: base.reserved.clone(),
        };
        apply_mask(&mut candidate, mask);
        draw_format_info(&mut candidate, mask);
        let penalty = penalty_score(&candidate);
        if penalty < best_penalty {
            best_penalty = penalty;
            best_grid = Some(candidate);
        }
    }
    best_grid
}

fn make_codewords(data: &[u8], spec: &VersionSpec) -> Vec<u8> {
    let data_cap: usize = spec.groups.iter().map(|&(n, d)| n * d).sum();
    let mut bits = Vec::with_capacity(data_cap * 8);
    // Byte mode indicator: 0100.
    push_bits(&mut bits, 0b0100, 4);
    let len_bits = if spec.version <= 9 { 8 } else { 16 };
    push_bits(&mut bits, u32::try_from(data.len()).unwrap_or(0), len_bits);
    for &b in data {
        push_bits(&mut bits, u32::from(b), 8);
    }
    // Terminator: up to 4 zero bits.
    let term = (data_cap * 8 - bits.len()).min(4);
    push_bits(&mut bits, 0, term);
    // Pad to byte boundary.
    while !bits.len().is_multiple_of(8) {
        bits.push(false);
    }
    let mut bytes = Vec::with_capacity(data_cap);
    for chunk in bits.as_chunks::<8>().0 {
        let mut v = 0u8;
        for &bit in chunk {
            v = (v << 1) | u8::from(bit);
        }
        bytes.push(v);
    }
    // Alternate pad bytes 0xEC and 0x11.
    let mut pad_toggle = false;
    while bytes.len() < data_cap {
        bytes.push(if pad_toggle { 0x11 } else { 0xEC });
        pad_toggle = !pad_toggle;
    }

    // Split into RS blocks and compute EC bytes.
    let mut data_blocks: Vec<&[u8]> = Vec::new();
    let mut ec_blocks: Vec<Vec<u8>> = Vec::new();
    let poly = rs_generator(spec.ec_per_block);
    let mut offset = 0;
    for &(count, block_len) in spec.groups {
        for _ in 0..count {
            let block = &bytes[offset..offset + block_len];
            offset += block_len;
            data_blocks.push(block);
            ec_blocks.push(rs_remainder(block, &poly));
        }
    }

    // Interleave data codewords, then EC codewords.
    let max_data = data_blocks.iter().map(|b| b.len()).max().unwrap_or(0);
    let mut out = Vec::with_capacity(data_cap + data_blocks.len() * spec.ec_per_block);
    for i in 0..max_data {
        for block in &data_blocks {
            if let Some(&b) = block.get(i) {
                out.push(b);
            }
        }
    }
    for i in 0..spec.ec_per_block {
        for ec in &ec_blocks {
            out.push(ec[i]);
        }
    }
    out
}

fn push_bits(out: &mut Vec<bool>, val: u32, count: usize) {
    for i in (0..count).rev() {
        out.push(((val >> i) & 1) != 0);
    }
}

/// GF(256) multiplication modulo `x^8 + x^4 + x^3 + x^2 + 1` (`0x11D`).
fn gf_mul(mut a: u8, mut b: u8) -> u8 {
    let mut p = 0u8;
    for _ in 0..8 {
        if (b & 1) != 0 {
            p ^= a;
        }
        let hi = (a & 0x80) != 0;
        a <<= 1;
        if hi {
            a ^= 0x1D;
        }
        b >>= 1;
    }
    p
}

/// Generator polynomial coefficients (excluding the leading `1`) for `degree` EC codewords.
fn rs_generator(degree: usize) -> Vec<u8> {
    let mut poly = vec![0u8; degree];
    poly[degree - 1] = 1;
    let mut root = 1u8;
    for _ in 0..degree {
        for j in 0..degree {
            poly[j] = gf_mul(poly[j], root);
            if j + 1 < degree {
                poly[j] ^= poly[j + 1];
            }
        }
        root = gf_mul(root, 2);
    }
    poly
}

fn rs_remainder(data: &[u8], poly: &[u8]) -> Vec<u8> {
    let mut rem = vec![0u8; poly.len()];
    for &b in data {
        let factor = b ^ rem[0];
        rem.rotate_left(1);
        *rem.last_mut().unwrap() = 0;
        for (r, &g) in rem.iter_mut().zip(poly.iter()) {
            *r ^= gf_mul(g, factor);
        }
    }
    rem
}

fn draw_function_patterns(grid: &mut Grid, spec: &VersionSpec) {
    let size = grid.size;
    // Timing patterns (row 6 and column 6).
    for i in 0..size {
        let dark = i % 2 == 0;
        grid.set_function(i, 6, dark);
        grid.set_function(6, i, dark);
    }

    // Three finder patterns + white separators.
    draw_finder(grid, 3, 3);
    draw_finder(grid, size - 4, 3);
    draw_finder(grid, 3, size - 4);

    // Alignment patterns (skipping corners overlapping finder patterns).
    for &cy in spec.alignment {
        for &cx in spec.alignment {
            let overlaps_finder = matches!((cx, cy), (6, 6))
                || (cx == 6 && cy == size - 7)
                || (cx == size - 7 && cy == 6);
            if !overlaps_finder {
                draw_alignment(grid, cx, cy);
            }
        }
    }

    // Reserve format information areas (filled per mask later) + always-dark module.
    for i in 0..=8 {
        if i != 6 {
            grid.set_function(8, i, false);
            grid.set_function(i, 8, false);
        }
    }
    for i in 0..8 {
        grid.set_function(size - 1 - i, 8, false);
    }
    for i in 0..7 {
        grid.set_function(8, size - 1 - i, false);
    }
    grid.set_function(8, size - 8, true);

    // Version information (versions 7+).
    if spec.version >= 7 {
        let bits = version_info_bits(spec.version);
        for i in 0..18 {
            let dark = ((bits >> i) & 1) != 0;
            let a = size - 11 + (i % 3);
            let b = i / 3;
            grid.set_function(a, b, dark);
            grid.set_function(b, a, dark);
        }
    }
}

fn draw_finder(grid: &mut Grid, cx: usize, cy: usize) {
    let size = grid.size;
    for dy in -4isize..=4 {
        for dx in -4isize..=4 {
            let Some(x) = cx.checked_add_signed(dx) else {
                continue;
            };
            let Some(y) = cy.checked_add_signed(dy) else {
                continue;
            };
            if x < size && y < size {
                let dist = dx.abs().max(dy.abs());
                let dark = dist != 2 && dist != 4;
                grid.set_function(x, y, dark);
            }
        }
    }
}

fn draw_alignment(grid: &mut Grid, cx: usize, cy: usize) {
    for dy in -2isize..=2 {
        for dx in -2isize..=2 {
            let dist = dx.abs().max(dy.abs());
            let dark = dist != 1;
            let x = cx.wrapping_add_signed(dx);
            let y = cy.wrapping_add_signed(dy);
            grid.set_function(x, y, dark);
        }
    }
}

fn place_codewords(grid: &mut Grid, codewords: &[u8]) {
    let size = grid.size;
    let total_bits = codewords.len() * 8;
    let mut bit_idx = 0usize;
    let mut right = size - 1;
    let mut upward = true;

    loop {
        for step in 0..size {
            let y = if upward { size - 1 - step } else { step };
            for dx in 0..2 {
                let x = right - dx;
                if !grid.is_reserved(x, y) {
                    let dark = if bit_idx < total_bits {
                        ((codewords[bit_idx / 8] >> (7 - (bit_idx % 8))) & 1) != 0
                    } else {
                        false
                    };
                    grid.modules[y * size + x] = dark;
                    bit_idx += 1;
                }
            }
        }
        upward = !upward;
        if right < 2 {
            break;
        }
        right -= 2;
        if right == 6 {
            right = 5;
        }
    }
}

fn apply_mask(grid: &mut Grid, mask: u8) {
    let size = grid.size;
    for y in 0..size {
        for x in 0..size {
            if grid.is_reserved(x, y) {
                continue;
            }
            let invert = match mask {
                0 => (x + y).is_multiple_of(2),
                1 => y.is_multiple_of(2),
                2 => x.is_multiple_of(3),
                3 => (x + y).is_multiple_of(3),
                4 => (x / 3 + y / 2).is_multiple_of(2),
                5 => (x * y) % 2 + (x * y) % 3 == 0,
                6 => ((x * y) % 2 + (x * y) % 3).is_multiple_of(2),
                7 => ((x + y) % 2 + (x * y) % 3).is_multiple_of(2),
                _ => false,
            };
            if invert {
                grid.modules[y * size + x] = !grid.modules[y * size + x];
            }
        }
    }
}

fn format_info_bits(mask: u8) -> u32 {
    // Error Correction Level M indicator is `00`.
    let data = u32::from(mask & 7);
    let mut rem = data;
    for _ in 0..10 {
        rem = (rem << 1) ^ ((rem >> 9) * 0x537);
    }
    ((data << 10) | rem) ^ 0x5412
}

fn version_info_bits(version: usize) -> u32 {
    let data = u32::try_from(version).unwrap_or(0);
    let mut rem = data;
    for _ in 0..12 {
        rem = (rem << 1) ^ ((rem >> 11) * 0x1F25);
    }
    (data << 12) | rem
}

fn draw_format_info(grid: &mut Grid, mask: u8) {
    let size = grid.size;
    let bits = format_info_bits(mask);

    // First copy: around top-left finder.
    for i in 0..6 {
        grid.set_function(8, i, ((bits >> i) & 1) != 0);
    }
    grid.set_function(8, 7, ((bits >> 6) & 1) != 0);
    grid.set_function(8, 8, ((bits >> 7) & 1) != 0);
    grid.set_function(7, 8, ((bits >> 8) & 1) != 0);
    for i in 9..15 {
        grid.set_function(14 - i, 8, ((bits >> i) & 1) != 0);
    }

    // Second copy: top-right and bottom-left.
    for i in 0..8 {
        grid.set_function(size - 1 - i, 8, ((bits >> i) & 1) != 0);
    }
    for i in 8..15 {
        grid.set_function(8, size - 15 + i, ((bits >> i) & 1) != 0);
    }
    grid.set_function(8, size - 8, true);
}

const FINDER_LIKE_A: [bool; 11] = [
    true, false, true, true, true, false, true, false, false, false, false,
];
const FINDER_LIKE_B: [bool; 11] = [
    false, false, false, false, true, false, true, true, true, false, true,
];

fn penalty_score(grid: &Grid) -> u32 {
    let size = grid.size;
    let mut score = 0u32;

    // Rule 1: adjacent modules in row/column in same color.
    for y in 0..size {
        let mut run_color = grid.get(0, y);
        let mut run_len = 1u32;
        for x in 1..size {
            if grid.get(x, y) == run_color {
                run_len += 1;
                if run_len == 5 {
                    score += 3;
                } else if run_len > 5 {
                    score += 1;
                }
            } else {
                run_color = !run_color;
                run_len = 1;
            }
        }
    }
    for x in 0..size {
        let mut run_color = grid.get(x, 0);
        let mut run_len = 1u32;
        for y in 1..size {
            if grid.get(x, y) == run_color {
                run_len += 1;
                if run_len == 5 {
                    score += 3;
                } else if run_len > 5 {
                    score += 1;
                }
            } else {
                run_color = !run_color;
                run_len = 1;
            }
        }
    }

    // Rule 2: 2x2 blocks of same color.
    for y in 0..size - 1 {
        for x in 0..size - 1 {
            let c = grid.get(x, y);
            if c == grid.get(x + 1, y) && c == grid.get(x, y + 1) && c == grid.get(x + 1, y + 1) {
                score += 3;
            }
        }
    }

    // Rule 3: finder-like 1:1:3:1:1 patterns preceded or followed by 4 light modules.
    if size >= 11 {
        for y in 0..size {
            for x in 0..=size - 11 {
                let mut m1 = true;
                let mut m2 = true;
                for k in 0..11 {
                    let c = grid.get(x + k, y);
                    m1 &= c == FINDER_LIKE_A[k];
                    m2 &= c == FINDER_LIKE_B[k];
                }
                if m1 || m2 {
                    score += 40;
                }
            }
        }
        for x in 0..size {
            for y in 0..=size - 11 {
                let mut m1 = true;
                let mut m2 = true;
                for k in 0..11 {
                    let c = grid.get(x, y + k);
                    m1 &= c == FINDER_LIKE_A[k];
                    m2 &= c == FINDER_LIKE_B[k];
                }
                if m1 || m2 {
                    score += 40;
                }
            }
        }
    }

    // Rule 4: balance of dark vs light modules.
    let dark = grid.modules.iter().filter(|&&m| m).count();
    let total = size * size;
    let diff = dark.abs_diff(total - dark);
    let k = (diff * 10) / total;
    score + u32::try_from(k).unwrap_or(0) * 10
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn format_and_version_bch_match_iso_spec() {
        // ISO/IEC 18004 Annex C: Level M (00) + mask 0..8.
        assert_eq!(format_info_bits(0), 0x5412);
        assert_eq!(format_info_bits(1), 0x5125);
        assert_eq!(format_info_bits(2), 0x5E7C);
        assert_eq!(format_info_bits(3), 0x5B4B);
        assert_eq!(format_info_bits(4), 0x45F9);
        assert_eq!(format_info_bits(5), 0x40CE);
        assert_eq!(format_info_bits(6), 0x4F97);
        assert_eq!(format_info_bits(7), 0x4AA0);
        // ISO/IEC 18004 Annex D: versions 7–10.
        assert_eq!(version_info_bits(7), 0x07C94);
        assert_eq!(version_info_bits(8), 0x085BC);
        assert_eq!(version_info_bits(9), 0x09A99);
        assert_eq!(version_info_bits(10), 0x0A4D3);
    }

    #[test]
    fn pair_uri_encodes_origin_and_code() {
        let uri = pair_uri("https://hub.tailnet.ts.net:7443", "AB12CD");
        assert_eq!(
            uri,
            "mixtape://pair?hub=https%3A%2F%2Fhub.tailnet.ts.net%3A7443&code=AB12CD"
        );
        let out = svg(&uri).expect("fits easily in version 4/5");
        assert!(out.starts_with("<svg class=\"pair-qr\" viewBox=\"0 0 "));
        assert!(out.ends_with("</svg>"));
        assert!(out.contains("path fill=\"#111\" d=\"M"));
    }

    #[test]
    fn rejects_payload_past_version_10_capacity() {
        let huge = "a".repeat(250);
        assert!(svg(&huge).is_none());
    }
}
