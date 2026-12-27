#!/usr/bin/env python3
"""Unit tests for fail-closed JSON scrubbing and snapshot safety in verify_desktop_runner.py."""

from __future__ import annotations

import json
import sys
import tempfile
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
import verify_desktop_runner as vdr  # noqa: E402


class TestVerifyDesktopSnapshotSafety(unittest.TestCase):
    def test_copy_scrubbed_json_fails_closed_on_malformed_json(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            src = Path(td) / "bad.json"
            dst = Path(td) / "out" / "bad.json"
            src.write_text('{"token_hash": "real-secret", ', encoding="utf-8")
            with self.assertRaises(RuntimeError):
                vdr._copy_scrubbed_json(src, dst, "bad")
            self.assertFalse(dst.exists())

    def test_settings_and_clients_preserve_cookie_metadata_and_scrub_secrets(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            src_settings = Path(td) / "settings.json"
            dst_settings = Path(td) / "out" / "settings.json"
            src_settings.write_text(
                json.dumps({"push_after_save": True, "cookies": True, "api_token": "real-tok"}),
                encoding="utf-8",
            )
            scrubbed = vdr._copy_scrubbed_json(
                src_settings, dst_settings, "settings", allow_cookie_meta=True
            )
            self.assertTrue(scrubbed["cookies"])
            self.assertNotEqual(scrubbed["api_token"], "real-tok")

            src_clients = Path(td) / "clients.json"
            dst_clients = Path(td) / "out" / "clients.json"
            src_clients.write_text(
                json.dumps(
                    [
                        {
                            "name": "box-a",
                            "token_hash": "raw-hash-123",
                            "cookie": "raw-session-cookie-val",
                            "report": {
                                "cookies": {"role": "source", "browsers": ["chrome"]},
                                "cookie_domains_discovered": [
                                    {"domain": "example.com", "browsers": ["chrome"]}
                                ],
                            },
                        }
                    ]
                ),
                encoding="utf-8",
            )
            c_scrubbed = vdr._copy_scrubbed_json(
                src_clients, dst_clients, "clients", allow_cookie_meta=True
            )
            self.assertNotEqual(c_scrubbed[0]["token_hash"], "raw-hash-123")
            self.assertNotEqual(c_scrubbed[0]["cookie"], "raw-session-cookie-val")
            self.assertEqual(
                c_scrubbed[0]["report"]["cookies"],
                {"role": "source", "browsers": ["chrome"]},
            )
            self.assertEqual(
                c_scrubbed[0]["report"]["cookie_domains_discovered"],
                [{"domain": "example.com", "browsers": ["chrome"]}],
            )

    def test_cookies_index_strips_values_and_keeps_metadata(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            src = Path(td) / "index.json"
            dst = Path(td) / "out" / "index.json"
            src.write_text(
                json.dumps(
                    {
                        "generation": 5,
                        "domains": {
                            "example.com": {
                                "cookies": [
                                    {
                                        "domain": "example.com",
                                        "name": "sid",
                                        "path": "/",
                                        "value": "SUPER-SECRET-COOKIE-VALUE",
                                        "raw_value": "ALSO-SECRET",
                                    }
                                ]
                            }
                        },
                        "seen": {"example.com": {"domain": "example.com", "cookies": 3}},
                    }
                ),
                encoding="utf-8",
            )
            scrubbed = vdr._copy_scrubbed_json(
                src, dst, "cookies.index", strip_cookie_values=True
            )
            entry = scrubbed["domains"]["example.com"]["cookies"][0]
            self.assertEqual(entry["name"], "sid")
            self.assertNotIn("value", entry)
            self.assertNotIn("raw_value", entry)
            self.assertEqual(scrubbed["seen"]["example.com"]["cookies"], 3)
            self.assertNotIn("SUPER-SECRET", dst.read_text(encoding="utf-8"))

    def test_assert_snapshot_safe_rejects_vault_age_keystore_and_keys(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            hub_home = Path(td)
            state = hub_home / ".local" / "state" / "mixtape-hub"
            (state / "cookies").mkdir(parents=True)
            (state / "cookies" / "index.json").write_text("{}\n", encoding="utf-8")
            vdr.assert_snapshot_safe(hub_home)

            for bad_rel in (
                ".local/state/mixtape-hub/cookies/vault/example.age",
                ".local/state/mixtape-hub/keystore/identity.age",
                ".local/state/mixtape-hub/artifacts/grant.key",
                ".local/state/mixtape-hub/passkeys.json",
            ):
                bad_p = hub_home / bad_rel
                bad_p.parent.mkdir(parents=True, exist_ok=True)
                bad_p.write_text("x", encoding="utf-8")
                with self.assertRaises(RuntimeError):
                    vdr.assert_snapshot_safe(hub_home)
                bad_p.unlink()
                # Clean empty forbidden dirs so subsequent iterations isolate each failure.
                for d in ("cookies/vault", "keystore"):
                    dp = state / d
                    if dp.exists():
                        dp.rmdir()


if __name__ == "__main__":
    unittest.main()
