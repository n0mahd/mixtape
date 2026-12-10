//! Pure calendar and UTC formatting math (no clock or OS I/O).

use std::time::Duration;

/// Converts days since the Unix epoch (`1970-01-01`) into proleptic Gregorian
/// `(year, month, day)` using Howard Hinnant's `civil_from_days` algorithm.
#[must_use]
pub const fn civil_from_days(days: i64) -> (i64, u32, u32) {
    let z = days.saturating_add(719_468);
    let era = z.div_euclid(146_097);
    let doe = z.rem_euclid(146_097);
    let yoe = (doe - doe / 1460 + doe / 36_524 - doe / 146_096) / 365;
    let doy = doe - (365 * yoe + yoe / 4 - yoe / 100);
    let mp = (5 * doy + 2) / 153;
    let d = doy - (153 * mp + 2) / 5 + 1;
    let m = if mp < 10 { mp + 3 } else { mp - 9 };
    let y = yoe + era * 400 + if m <= 2 { 1 } else { 0 };
    #[allow(
        clippy::cast_possible_truncation,
        clippy::cast_sign_loss,
        reason = "m is in 1..=12 and d is in 1..=31 by construction"
    )]
    (y, m as u32, d as u32)
}

/// Formats `secs` since the Unix epoch as `YYYY-MM-DD` (UTC).
#[must_use]
pub fn format_utc_date(secs: u64) -> String {
    let days = i64::try_from(secs / 86_400).unwrap_or(i64::MAX / 2);
    let (y, m, d) = civil_from_days(days);
    format!("{y:04}-{m:02}-{d:02}")
}

/// Formats `dur` since the Unix epoch as RFC-3339 / ISO-8601 UTC with milliseconds:
/// `YYYY-MM-DDTHH:MM:SS.sssZ`.
#[must_use]
pub fn format_utc_millis(dur: Duration) -> String {
    let total_secs = dur.as_secs();
    let millis = dur.subsec_millis();
    let days = i64::try_from(total_secs / 86_400).unwrap_or(i64::MAX / 2);
    let rem = total_secs % 86_400;
    let hour = rem / 3_600;
    let min = (rem % 3_600) / 60;
    let sec = rem % 60;
    let (year, month, day) = civil_from_days(days);
    format!("{year:04}-{month:02}-{day:02}T{hour:02}:{min:02}:{sec:02}.{millis:03}Z")
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn civil_dates_match_known_epochs_and_leap_days() {
        assert_eq!(civil_from_days(0), (1970, 1, 1));
        assert_eq!(civil_from_days(-1), (1969, 12, 31));
        // 2000-02-29 (century leap year)
        assert_eq!(civil_from_days(11_016), (2000, 2, 29));
        // 2024-02-29 (leap year)
        assert_eq!(civil_from_days(19_782), (2024, 2, 29));
        assert_eq!(format_utc_date(0), "1970-01-01");
        assert_eq!(
            format_utc_millis(Duration::ZERO),
            "1970-01-01T00:00:00.000Z"
        );
        assert_eq!(
            format_utc_millis(Duration::from_millis(1_735_689_599_999)),
            "2024-12-31T23:59:59.999Z"
        );
        assert_eq!(
            format_utc_millis(Duration::new(1_709_210_096, 789_000_000)),
            "2024-02-29T12:34:56.789Z"
        );
    }
}
