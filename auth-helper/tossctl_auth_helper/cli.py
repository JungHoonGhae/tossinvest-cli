from __future__ import annotations

import argparse
import base64
import json
import os
import re
import sys
import time
from pathlib import Path
from urllib.parse import urlparse


DEFAULT_URL = "https://www.tossinvest.com/account"
REQUIRED_COOKIE_NAMES = {
    "SESSION",
    "XSRF-TOKEN",
    "UTK",
    "LTK",
    "FTK",
    "browserSessionId",
}
# DEVICE_INFO is no longer guaranteed after QR login — see auth-notes.md.
REQUIRED_LOCAL_STORAGE_KEYS = {
    "WTS-DEVICE-ID",
    "login-method",
}

# When the user confirms "이 기기 로그인 유지" on their phone after QR auth,
# Toss calls POST /api/v1/wts-login-device/check-with-login, whose response
# re-issues the SESSION cookie with Max-Age=31536000 (1 year). If we save
# storage state before that second confirmation, the SESSION is only
# session-scoped (expires=-1) and the server invalidates it after ≈1h idle.
# We wait for the persistent cookie before saving so the CLI inherits the
# long-lived session.
PERSISTENT_SESSION_MIN_TTL_SECONDS = 7 * 24 * 3600  # > 1 week out = definitely persistent

QR_TAB_SEGMENT_SELECTOR = (
    '[data-tossinvest-log="SegmentedControlButton"][data-parent-name="TossCert"]'
)
QR_TAB_LABEL_EXACT = "QR코드로 로그인"
QR_TAB_LABEL_PATTERN = re.compile(r"QR", re.IGNORECASE)

QR_API_PATHS = (
    "/api/v2/login/wts/toss/qr",
    "/api/v2/login/wts/toss/status",
)
QR_API_HOST = "wts-api.tossinvest.com"

# The signin page renders the QR as the only inline base64 PNG, so this
# selector works regardless of the Korean alt attribute ("큐알코드").
QR_IMG_SELECTOR = 'img[src^="data:image/png;base64"]'

# A QR that cannot be read is retried once per login-loop tick, within both
# bounds, before the user is told what to do instead.
LINK_READ_MAX_ATTEMPTS = 10
LINK_READ_MAX_SECONDS = 15

PHONE_TAB_LABEL = "휴대폰 번호로 로그인"
PHONE_AGREE_ALL_LABEL = "필수 약관에 모두 동의"
# Personal data for phone login arrives through the environment only: argv is
# visible to every local user via ps.
PHONE_ENV = ("TOSSCTL_LOGIN_NAME", "TOSSCTL_LOGIN_BIRTH", "TOSSCTL_LOGIN_PHONE")
LOGIN_API_PREFIX = "/api/v2/login/wts/toss"


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        prog="python -m tossctl_auth_helper",
        description="Browser-assisted login helper for tossctl.",
    )
    subparsers = parser.add_subparsers(dest="command", required=True)

    login_parser = subparsers.add_parser(
        "login",
        help="Open a real browser and capture Toss Securities storage state.",
    )
    login_parser.add_argument(
        "--storage-state",
        required=True,
        help="Path where Playwright storage state JSON will be written.",
    )
    login_parser.add_argument(
        "--url",
        default=DEFAULT_URL,
        help=f"Login entry URL. Defaults to {DEFAULT_URL}.",
    )
    login_parser.add_argument(
        "--timeout-seconds",
        type=int,
        default=300,
        help="How long to wait for the user to complete login.",
    )
    login_parser.add_argument(
        "--headless",
        action="store_true",
        help="Run Chrome headless (required for remote/CLI-only login).",
    )
    login_parser.add_argument(
        "--phone",
        action="store_true",
        help=(
            "Log in with name, birth date and phone number (read from "
            "TOSSCTL_LOGIN_NAME / TOSSCTL_LOGIN_BIRTH / TOSSCTL_LOGIN_PHONE); "
            "Toss sends an approval push to the phone. Agrees to the required "
            "Toss certificate login terms on the user's behalf."
        ),
    )
    login_parser.add_argument(
        "--qr-output",
        default=None,
        help="Path to write the current QR PNG (forward to phone via messenger).",
    )

    return parser


def emit(payload: dict) -> int:
    json.dump(payload, sys.stdout, indent=2)
    sys.stdout.write("\n")
    sys.stdout.flush()
    return 0


def log(message: str) -> None:
    sys.stderr.write(message + "\n")
    sys.stderr.flush()


def local_storage_keys(storage_state: dict) -> set[str]:
    for origin in storage_state.get("origins", []):
        if origin.get("origin") != "https://www.tossinvest.com":
            continue
        return {item["name"] for item in origin.get("localStorage", [])}
    return set()


def has_persistent_session_cookie(storage_state: dict) -> bool:
    threshold = time.time() + PERSISTENT_SESSION_MIN_TTL_SECONDS
    for cookie in storage_state.get("cookies", []):
        if cookie.get("name") != "SESSION":
            continue
        expires = cookie.get("expires")
        if isinstance(expires, (int, float)) and expires >= threshold:
            return True
    return False


def phone_login_inputs() -> tuple[str, str, str]:
    name, birth, phone = (os.environ.get(key, "").strip() for key in PHONE_ENV)
    phone = re.sub(r"[^0-9]", "", phone)
    if not name:
        raise ValueError("name is required (TOSSCTL_LOGIN_NAME)")
    if not re.fullmatch(r"[0-9]{6}", birth):
        raise ValueError("birth date must be 6 digits, YYMMDD (TOSSCTL_LOGIN_BIRTH)")
    if not re.fullmatch(r"01[0-9]{8,9}", phone):
        raise ValueError("phone must be a Korean mobile number like 010XXXXXXXX (TOSSCTL_LOGIN_PHONE)")
    return name, birth, phone


def submit_phone_login(page, name: str, birth: str, phone: str) -> None:
    # Visible text over minified class names (see capture-workflow.md).
    page.get_by_role("button", name=PHONE_TAB_LABEL).first.click()
    page.locator('input[name="name"]').fill(name)
    page.locator('input[name="ssnHead"]').fill(birth)
    page.locator('input[name="phoneNumber"]').fill(phone)
    page.get_by_text(PHONE_AGREE_ALL_LABEL, exact=True).click()
    submit = page.get_by_role("button", name="로그인", exact=True)
    deadline = time.monotonic() + 10
    while not submit.is_enabled():
        if time.monotonic() > deadline:
            raise RuntimeError("login button stayed disabled; the form or required terms may have changed")
        page.wait_for_timeout(200)
    submit.click()
    log("Sent the approval request. Open the Toss app notification on your phone and approve it.")


def activate_qr_tab(page, qr_state=None) -> bool:
    # Ordered from most to least locale-independent:
    #   1. data-* attributes that Toss uses for analytics (stable across UI copy)
    #   2. Korean label match (current fallback)
    #   3. Generic "QR" regex (last resort)
    candidates = [
        ("segment[data-parent=TossCert]#1", lambda: page.locator(QR_TAB_SEGMENT_SELECTOR).nth(1)),
        ("label-exact", lambda: page.get_by_role("button", name=QR_TAB_LABEL_EXACT).first),
        ("label-regex", lambda: page.get_by_role("button", name=QR_TAB_LABEL_PATTERN).first),
    ]
    for name, factory in candidates:
        try:
            locator = factory()
            locator.wait_for(state="visible", timeout=3000)
            locator.click(timeout=2000)
        except Exception:
            continue

        # Verify the click actually activated QR: the base64 QR image should
        # render, or the API handler should have stashed a qrCode.
        try:
            page.locator(QR_IMG_SELECTOR).first.wait_for(state="visible", timeout=3000)
            log(f"Activated QR login tab via {name}.")
            return True
        except Exception:
            if qr_state is not None and qr_state.qr_code is not None:
                log(f"Activated QR login tab via {name} (confirmed by API).")
                return True
            continue

    log("Could not confirm QR tab activation — falling through.")
    return False


def decode_qr_url(page, qr_code: str) -> str | None:
    # Decode the QR the API just issued, not the page's <img>: right after a
    # refresh the page can still show the previous, already expired QR.
    # The race bounds a decode that never settles; evaluate() has no timeout.
    try:
        return page.evaluate(
            """
            (src) => Promise.race([
              (async () => {
                if (typeof BarcodeDetector === 'undefined') return null;
                const img = new Image();
                img.src = src;
                await img.decode();
                const detector = new BarcodeDetector({formats: ['qr_code']});
                const codes = await detector.detect(await createImageBitmap(img));
                return codes.length ? codes[0].rawValue : null;
              })(),
              new Promise((resolve) => setTimeout(resolve, 2000, null)),
            ])
            """,
            qr_code,
        )
    except Exception:
        return None


def _set_private_permissions(fd: int, mode: int = 0o600) -> None:
    # Windows: fchmod 미지원, chmod 의 fd 지원도 platform-dependent.
    # 권한 설정 실패해도 파일 저장은 진행되어야 하므로 best-effort.
    fchmod = getattr(os, "fchmod", None)
    if callable(fchmod):
        fchmod(fd, mode)
        return

    chmod = getattr(os, "chmod", None)
    if callable(chmod):
        try:
            chmod(fd, mode)
        except (OSError, TypeError):
            pass


def save_qr_png(data_uri: str, output_path: Path) -> bool:
    # Write with 0600 permissions so other local users cannot read the QR and
    # complete login before the intended phone holder does. Overwrite on each
    # refresh (QR rotates during the login window). fchmod after open tightens
    # the mode even when the path already exists at a looser permission.
    try:
        _, _, b64 = data_uri.partition(",")
        if not b64:
            return False
        payload = base64.b64decode(b64)
        fd = os.open(
            output_path,
            os.O_CREAT | os.O_WRONLY | os.O_TRUNC,
            0o600,
        )
        try:
            _set_private_permissions(fd, 0o600)
            os.write(fd, payload)
        finally:
            os.close(fd)
        return True
    except Exception as exc:
        log(f"Failed to save QR PNG: {exc}")
        return False


class QRState:
    def __init__(self, qr_output: Path | None, headless: bool = True):
        self.qr_output = qr_output
        self.headless = headless
        self.qr_saved = False
        self.qr_code: str | None = None
        self.answer_letter: str | None = None
        self.url: str | None = None
        self.qr_status: str | None = None
        self.user_status: str | None = None
        self.pending_decode = False
        self.decode_attempts = 0
        self.decode_deadline = 0.0

    def handle_api_payload(self, result: dict) -> None:
        new_qr = result.get("qrCode")
        new_letter = result.get("answerLetter")
        new_qr_status = result.get("qrStatus")
        new_user_status = result.get("userStatus")

        if isinstance(new_qr, str) and new_qr != self.qr_code:
            self.qr_code = new_qr
            if self.url is not None:
                self.url = None
                log("The QR was refreshed, so the previous login link has expired. Do not use it; wait for the new one.")
            self.qr_saved = self.qr_output is not None and save_qr_png(new_qr, self.qr_output)
            if self.qr_saved:
                log(f"QR code saved to {self.qr_output}")
            self.pending_decode = True
            self.decode_attempts = 0
            self.decode_deadline = time.monotonic() + LINK_READ_MAX_SECONDS

        if isinstance(new_letter, str) and new_letter != self.answer_letter:
            self.answer_letter = new_letter
            log(
                f"Answer letter: '{new_letter}' — select this on your phone after opening the login request."
            )

        status_key = (new_qr_status, new_user_status)
        if status_key != (self.qr_status, self.user_status) and any(status_key):
            self.qr_status = new_qr_status
            self.user_status = new_user_status
            log(f"Login status: qr={new_qr_status} user={new_user_status}")

    def flush_decode(self, page) -> None:
        # Playwright sync API forbids evaluate() inside response callbacks —
        # defer the decode to the main loop.
        if not self.pending_decode:
            return
        qr_code = self.qr_code
        self.decode_attempts += 1
        decoded = decode_qr_url(page, qr_code)
        # evaluate() dispatches response events while it waits, so the QR may
        # have been refreshed meanwhile. The next loop tick reads the new one.
        if self.qr_code != qr_code:
            return
        if decoded:
            self.pending_decode = False
            self.url = decoded
            log(f"QR URL: {decoded}")
            log("Open this URL on your phone to launch Toss without scanning the QR.")
            return
        if self.decode_attempts >= LINK_READ_MAX_ATTEMPTS or time.monotonic() >= self.decode_deadline:
            self.pending_decode = False
            log(f"Could not read the login link from the current QR. {self.link_unreadable_help()}")

    def link_unreadable_help(self) -> str:
        if self.qr_saved:
            return f"Scan the QR image at {self.qr_output} with your phone instead."
        if not self.headless:
            return "Scan the QR in the browser window with your phone instead."
        return (
            "Press Ctrl+C and run `tossctl auth login --link` again. If it keeps failing, "
            "use `tossctl auth login --phone`, or add `--qr-output <path>` and scan the saved QR image."
        )


def command_login(args: argparse.Namespace) -> int:
    try:
        from playwright.sync_api import Error as PlaywrightError
        from playwright.sync_api import sync_playwright
    except ImportError:
        return emit(
            {
                "status": "error",
                "message": "python package 'playwright' is required. Install it with 'pip install playwright'. Google Chrome must also be installed on your system.",
            }
        )

    storage_state_path = Path(args.storage_state).expanduser().resolve()
    storage_state_path.parent.mkdir(parents=True, exist_ok=True)

    qr_output_path: Path | None = None
    if args.qr_output:
        qr_output_path = Path(args.qr_output).expanduser().resolve()
        qr_output_path.parent.mkdir(parents=True, exist_ok=True)

    qr_state = QRState(qr_output_path, headless=args.headless)

    phone_inputs = None
    if args.phone:
        try:
            phone_inputs = phone_login_inputs()
        except ValueError as exc:
            return emit({"status": "error", "message": str(exc)})

    try:
        with sync_playwright() as playwright:
            browser = playwright.chromium.launch(
                headless=args.headless,
                channel="chrome",
            )
            context = browser.new_context()
            page = context.new_page()

            def on_response(response):
                # Gate on both host and path to avoid parsing payloads from
                # unrelated origins that happen to share a suffix.
                try:
                    parsed = urlparse(response.url)
                except Exception:
                    return
                if parsed.hostname != QR_API_HOST:
                    return
                # Surface server rejections of the phone flow (e.g. details
                # that do not match a Toss account) instead of a silent timeout.
                if phone_inputs is not None and parsed.path.startswith(LOGIN_API_PREFIX) and response.status >= 400:
                    try:
                        detail = response.json().get("error", {}).get("message", "")
                    except Exception:
                        detail = ""
                    # Server text: no control characters or extra lines on the terminal.
                    detail = "".join(c if c.isprintable() else " " for c in str(detail))[:120]
                    log(f"Toss rejected the login request ({response.status}) {detail}".rstrip())
                if not any(parsed.path.endswith(p) for p in QR_API_PATHS):
                    return
                try:
                    payload = response.json()
                except Exception:
                    return
                if not isinstance(payload, dict):
                    return
                result = payload.get("result")
                if isinstance(result, dict):
                    qr_state.handle_api_payload(result)

            page.on("response", on_response)

            log("Opened browser for Toss Securities login.")
            page.goto(args.url, wait_until="domcontentloaded")

            qr_mode = args.headless or qr_output_path is not None
            if phone_inputs is not None:
                try:
                    submit_phone_login(page, *phone_inputs)
                except (PlaywrightError, RuntimeError) as exc:
                    browser.close()
                    return emit({"status": "error", "message": f"phone login form failed: {exc}"})
            elif qr_mode:
                activate_qr_tab(page, qr_state)
                page.wait_for_timeout(500)
            else:
                log("Complete QR login in the browser window. The helper will continue after account cookies appear.")

            deadline = time.monotonic() + args.timeout_seconds
            initial_auth_notified = False
            while time.monotonic() < deadline:
                storage_state = context.storage_state()
                cookies = {cookie["name"]: cookie["value"] for cookie in storage_state.get("cookies", [])}
                storage_keys = local_storage_keys(storage_state)
                current_url = page.url

                initial_auth_done = (
                    REQUIRED_COOKIE_NAMES.issubset(cookies.keys())
                    and REQUIRED_LOCAL_STORAGE_KEYS.issubset(storage_keys)
                    and "signin" not in current_url
                )

                if initial_auth_done and not initial_auth_notified:
                    log(
                        "First-step login captured. "
                        "Now confirm '이 기기 로그인 유지' on your phone "
                        "to obtain the persistent (long-lived) session."
                    )
                    initial_auth_notified = True

                if initial_auth_done and has_persistent_session_cookie(storage_state):
                    page.wait_for_timeout(1500)
                    storage_state = context.storage_state()
                    final_cookie_count = len(storage_state.get("cookies", []))
                    # Write with 0o600 so the intermediate storage-state file
                    # (full SESSION cookie + other auth tokens) is never
                    # world-readable on a shared host, even before the Go CLI
                    # copies it into the protected session-file path. fchmod
                    # after open handles the case where the file already
                    # exists with looser permissions — O_TRUNC alone would
                    # keep the old mode.
                    payload = json.dumps(storage_state, indent=2).encode("utf-8")
                    fd = os.open(
                        storage_state_path,
                        os.O_CREAT | os.O_WRONLY | os.O_TRUNC,
                        0o600,
                    )
                    try:
                        _set_private_permissions(fd, 0o600)
                        os.write(fd, payload)
                    finally:
                        os.close(fd)
                    # Capture the browser's real User-Agent so the CLI sends a
                    # UA coherent with the session it just established. Toss's
                    # WTS API rejects fingerprint-incoherent requests (e.g. a
                    # Windows login replayed with a hardcoded macOS UA → 403).
                    try:
                        user_agent = page.evaluate("() => navigator.userAgent")
                    except Exception:
                        user_agent = ""
                    browser.close()
                    return emit(
                        {
                            "status": "ok",
                            "message": (
                                "Captured authenticated Toss Securities storage state "
                                "with persistent SESSION cookie."
                            ),
                            "storage_state_path": str(storage_state_path),
                            "cookie_count": final_cookie_count,
                            "origin_count": len(storage_state.get("origins", [])),
                            "user_agent": user_agent or "",
                        }
                    )

                qr_state.flush_decode(page)
                page.wait_for_timeout(1000)

            browser.close()
            if not initial_auth_notified and phone_inputs is not None:
                timeout_message = (
                    f"Timed out after {args.timeout_seconds} seconds. "
                    "The Toss app approval was not completed — approve the notification on your phone."
                )
            elif not initial_auth_notified and qr_state.qr_code is not None and qr_state.url is None:
                timeout_message = (
                    f"Timed out after {args.timeout_seconds} seconds without a readable login link. "
                    "Run `tossctl auth login --link` again, or use `tossctl auth login --phone`."
                )
            elif not initial_auth_notified:
                timeout_message = (
                    f"Timed out after {args.timeout_seconds} seconds. "
                    "Login was not completed — open the printed URL on your phone or scan the QR code first."
                )
            else:
                timeout_message = (
                    f"Timed out after {args.timeout_seconds} seconds. "
                    "QR scan completed but no persistent SESSION was captured. "
                    "Make sure you confirmed '이 기기 로그인 유지' on your phone."
                )
            return emit({"status": "error", "message": timeout_message})
    except PlaywrightError as exc:
        message = str(exc)
        if "Executable doesn't exist" in message:
            message = (
                "Google Chrome is not installed or could not be found. "
                "Install Chrome from https://www.google.com/chrome/ and try again."
            )
        return emit({"status": "error", "message": message})


def main() -> int:
    parser = build_parser()
    args = parser.parse_args()

    if args.command == "login":
        result = command_login(args)
        if result != 0:
            return result
        return 0

    return emit(
        {
            "status": "error",
            "message": f"Unsupported command: {args.command}",
        }
    )
