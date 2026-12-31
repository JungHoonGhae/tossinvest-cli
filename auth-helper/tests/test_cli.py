import sys
import types
import unittest
from pathlib import Path
from unittest.mock import Mock, patch


sys.path.insert(0, str(Path(__file__).resolve().parents[1]))


from tossctl_auth_helper import cli


class PrivatePermissionTests(unittest.TestCase):
    def test_set_private_permissions_uses_chmod_when_fchmod_is_missing(self):
        fake_os = types.SimpleNamespace(chmod=Mock())

        with patch.object(cli, "os", fake_os):
            cli._set_private_permissions(123)

        fake_os.chmod.assert_called_once_with(123, 0o600)

    def test_set_private_permissions_prefers_fchmod_when_available(self):
        fake_os = types.SimpleNamespace(fchmod=Mock(), chmod=Mock())

        with patch.object(cli, "os", fake_os):
            cli._set_private_permissions(456)

        fake_os.fchmod.assert_called_once_with(456, 0o600)
        fake_os.chmod.assert_not_called()

    def test_set_private_permissions_swallows_chmod_errors(self):
        # Windows: os.chmod 가 fd 인자를 거부할 때 (TypeError) 또는
        # 핸들 변환에 실패할 때 (OSError) 호출자가 깨지지 않아야 한다.
        # 권한 설정은 best-effort, 파일 저장은 반드시 진행.
        for exc in (TypeError("fd not supported"), OSError("invalid handle")):
            with self.subTest(exc=type(exc).__name__):
                fake_os = types.SimpleNamespace(chmod=Mock(side_effect=exc))
                with patch.object(cli, "os", fake_os):
                    cli._set_private_permissions(789)  # must not raise


class LoginGuidanceTests(unittest.TestCase):
    def test_qr_state_describes_link_compatible_confirmation(self):
        state = cli.QRState(None)

        with patch.object(cli, "log") as log:
            state.handle_api_payload({"answerLetter": "뻐"})

        log.assert_called_once_with(
            "Answer letter: '뻐' — select this on your phone after opening the login request."
        )


def qr(name):
    return {"qrCode": f"data:image/png;base64,{name}"}


class LoginLinkRefreshTests(unittest.TestCase):
    """The page is faked by answering decode_qr_url; no browser, no network."""

    def setUp(self):
        self.lines = []
        patcher = patch.object(cli, "log", side_effect=self.lines.append)
        patcher.start()
        self.addCleanup(patcher.stop)

    def links(self):
        return [line for line in self.lines if line.startswith("QR URL:")]

    def test_refreshed_link_is_retried_and_the_old_one_is_called_expired(self):
        state = cli.QRState(None)
        with patch.object(cli, "decode_qr_url", side_effect=["old", None, "new"]) as decode:
            state.handle_api_payload(qr("OLD"))
            state.flush_decode(None)
            state.handle_api_payload(qr("NEW"))
            # Said at once, not after the new link is found.
            self.assertIn("previous login link has expired", self.lines[-1])
            self.assertIsNone(state.url)
            for _ in range(4):  # login loop ticks
                state.flush_decode(None)

        self.assertEqual(self.links(), ["QR URL: old", "QR URL: new"])
        # Once the new link is printed, decoding stops.
        self.assertEqual(decode.call_count, 3)

    def test_link_is_read_from_the_issued_qr_not_from_the_page_image(self):
        page = Mock()
        cli.decode_qr_url(page, "data:image/png;base64,NEW")
        script, argument = page.evaluate.call_args.args
        self.assertEqual(argument, "data:image/png;base64,NEW")
        self.assertNotIn("querySelector", script)

    def test_refresh_during_a_read_discards_the_expired_link(self):
        state = cli.QRState(None)

        def refresh_while_reading(_page, code):
            if code.endswith("B"):
                state.handle_api_payload(qr("C"))
            return f"link-{code[-1]}"

        with patch.object(cli, "decode_qr_url", side_effect=refresh_while_reading):
            state.handle_api_payload(qr("B"))
            state.flush_decode(None)
            state.flush_decode(None)

        self.assertEqual(self.links(), ["QR URL: link-C"])

    def test_unreadable_link_stops_after_the_attempt_limit_with_guidance(self):
        state = cli.QRState(None)
        with patch.object(cli, "decode_qr_url", return_value=None) as decode:
            state.handle_api_payload(qr("BAD"))
            for _ in range(cli.LINK_READ_MAX_ATTEMPTS + 5):
                state.flush_decode(None)
            self.assertEqual(decode.call_count, cli.LINK_READ_MAX_ATTEMPTS)
            self.assertEqual(len(self.lines), 1)
            self.assertIn("tossctl auth login --link", self.lines[0])
            # A later refresh gets its own attempts.
            state.handle_api_payload(qr("BAD2"))
            state.flush_decode(None)
            self.assertEqual(decode.call_count, cli.LINK_READ_MAX_ATTEMPTS + 1)

    def test_unreadable_link_stops_after_the_time_limit(self):
        state = cli.QRState(None)
        with (
            patch.object(cli, "decode_qr_url", return_value=None) as decode,
            patch.object(cli.time, "monotonic", side_effect=[100, 100 + cli.LINK_READ_MAX_SECONDS]),
        ):
            state.handle_api_payload(qr("BAD"))
            state.flush_decode(None)
            state.flush_decode(None)
        self.assertEqual(decode.call_count, 1)
        self.assertIn("Could not read the login link", self.lines[-1])

    def test_guidance_only_offers_a_qr_the_user_can_actually_see(self):
        self.assertIn("browser window", cli.QRState(None, headless=False).link_unreadable_help())
        state = cli.QRState(Path("/tmp/unused-qr.png"))
        with patch.object(cli, "save_qr_png", return_value=True):
            state.handle_api_payload(qr("GOOD"))
        self.assertIn("/tmp/unused-qr.png", state.link_unreadable_help())
        with patch.object(cli, "save_qr_png", return_value=False):
            state.handle_api_payload(qr("BAD"))
        self.assertIn("--phone", state.link_unreadable_help())


if __name__ == "__main__":
    unittest.main()


class PhoneLoginInputTests(unittest.TestCase):
    """Dummy identity only."""

    def env(self, name="홍길동", birth="900101", phone="010-0000-0000"):
        return {"TOSSCTL_LOGIN_NAME": name, "TOSSCTL_LOGIN_BIRTH": birth, "TOSSCTL_LOGIN_PHONE": phone}

    def test_inputs_come_from_env_and_phone_is_normalized(self):
        with patch.dict(cli.os.environ, self.env(), clear=False):
            self.assertEqual(cli.phone_login_inputs(), ("홍길동", "900101", "01000000000"))

    def test_invalid_inputs_are_rejected_before_any_browser_work(self):
        for bad in (self.env(name=""), self.env(birth="9001"), self.env(phone="02-123-4567")):
            with self.subTest(bad=bad), patch.dict(cli.os.environ, bad, clear=False):
                with self.assertRaises(ValueError):
                    cli.phone_login_inputs()

    def test_phone_flag_does_not_take_personal_data_as_arguments(self):
        args = cli.build_parser().parse_args(["login", "--storage-state", "s.json", "--phone"])
        self.assertTrue(args.phone)
        for attr in ("name", "birth", "phone_number"):
            self.assertFalse(hasattr(args, attr), "personal data must not be argv flags")
