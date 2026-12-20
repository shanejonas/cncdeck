#!/usr/bin/env python3
"""Unified offline Playwright E2E test suite for CNCdeck.

Runs exclusively against locally spawned CNCdeck simulator daemons on random
loopback ports with isolated temporary SQLite databases. Never connects to
physical hardware or external network services.

Usage:
    uv run --with playwright python3 tests/e2e_suite.py
    uv run --with playwright python3 tests/e2e_suite.py --only simulate_cockpit
    uv run --with playwright python3 tests/e2e_suite.py --list
"""

import argparse
import contextlib
import http.server
import json
import math
import os
import re
import select
import socket
import struct
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request
import wave
import zlib
from pathlib import Path

from playwright.sync_api import expect, sync_playwright

ROOT = Path(__file__).resolve().parent.parent
BINARY = ROOT / "bin" / "cncdeck"
MAC_CHROME = Path("/Applications/Google Chrome.app/Contents/MacOS/Google Chrome")
EXPECTED_EMPTY_404 = ("/profile", "/metrology/probe-calibration")


def resolve_browser_executable() -> str | None:
    env_browser = os.environ.get("CNCDECK_TEST_BROWSER", "").strip()
    if env_browser:
        return env_browser
    if MAC_CHROME.exists():
        return str(MAC_CHROME)
    return None


def clean_env(overrides: dict[str, str] | None = None) -> dict[str, str]:
    env = dict(os.environ)
    env.pop("CNCDECK_API_TOKEN", None)
    env.pop("CNCDECK_DATA_DIR", None)
    if overrides:
        env.update(overrides)
    return env


def ensure_binary() -> Path:
    if not BINARY.exists():
        subprocess.run(
            ["go", "build", "-o", str(BINARY), "./cmd/cncdeck"],
            cwd=ROOT,
            check=True,
        )
    return BINARY


def free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def http_request(
    url: str,
    method: str = "GET",
    headers: dict[str, str] | None = None,
    body: bytes | str | None = None,
    timeout: float = 10.0,
) -> tuple[int, bytes]:
    data = body.encode("utf-8") if isinstance(body, str) else body
    req = urllib.request.Request(url, data=data, headers=headers or {}, method=method)
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            return resp.status, resp.read()
    except urllib.error.HTTPError as err:
        return err.code, err.read()


def mcp_call(base: str, method: str, params=None, req_id: int = 1) -> dict:
    payload = {"jsonrpc": "2.0", "id": req_id, "method": method}
    if params is not None:
        payload["params"] = params
    status, raw = http_request(
        f"{base}/mcp",
        method="POST",
        headers={"Content-Type": "application/json"},
        body=json.dumps(payload),
    )
    assert status == 200, f"MCP {method} failed with HTTP {status}: {raw!r}"
    return json.loads(raw)


@contextlib.contextmanager
def run_daemon(
    *,
    listen: str = "127.0.0.1:0",
    extra_args: list[str] | None = None,
    env_overrides: dict[str, str] | None = None,
    camera_url: str | None = None,
):
    binary = ensure_binary()
    with tempfile.TemporaryDirectory(prefix="cncdeck-e2e-") as tmp:
        tmp_path = Path(tmp)
        args = [
            str(binary),
            "serve",
            "--listen",
            listen,
            "--db",
            str(tmp_path / "state.db"),
            "--config-directory",
            str(tmp_path / "config"),
            "--firmware-directory",
            str(tmp_path / "firmware"),
        ]
        if camera_url:
            args.extend(["--camera-url", camera_url])
        if extra_args:
            args.extend(extra_args)

        proc = subprocess.Popen(
            args,
            cwd=tmp,
            env=clean_env(env_overrides),
            stdout=subprocess.DEVNULL,
            stderr=subprocess.PIPE,
            text=True,
        )
        try:
            deadline = time.time() + 15.0
            output = ""
            base = None
            while time.time() < deadline:
                if proc.poll() is not None:
                    rest = proc.stderr.read() if proc.stderr else ""
                    raise RuntimeError(f"cncdeck daemon exited early ({proc.returncode}): {output}{rest}")
                ready, _, _ = select.select([proc.stderr], [], [], 0.25)
                if ready:
                    line = proc.stderr.readline()
                    output += line
                    m = re.search(r"CNCdeck listening at http://(?:\[::\]|0\.0\.0\.0|127\.0\.0\.1):(\d+)", output)
                    if m:
                        base = f"http://127.0.0.1:{m.group(1)}"
                        break
            if not base:
                raise RuntimeError(f"cncdeck daemon startup timed out: {output}")

            yield base, proc, tmp_path
        finally:
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait()
            if proc.stderr:
                proc.stderr.close()


def make_tiny_png(width: int = 64, height: int = 48) -> bytes:
    def chunk(tag: bytes, data: bytes) -> bytes:
        crc = zlib.crc32(tag + data) & 0xFFFFFFFF
        return struct.pack(">I", len(data)) + tag + data + struct.pack(">I", crc)

    raw = bytearray()
    for y in range(height):
        raw.append(0)
        for x in range(width):
            raw.extend((30 + (x * 3) % 180, 90 + (y * 2) % 120, 180))
    ihdr = struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0)
    return (
        b"\x89PNG\r\n\x1a\n"
        + chunk(b"IHDR", ihdr)
        + chunk(b"IDAT", zlib.compress(bytes(raw)))
        + chunk(b"IEND", b"")
    )


@contextlib.contextmanager
def fake_camera_server():
    png = make_tiny_png()

    class Handler(http.server.BaseHTTPRequestHandler):
        def do_GET(self):
            self.send_response(200)
            self.send_header("Content-Type", "image/png")
            self.send_header("Content-Length", str(len(png)))
            self.end_headers()
            self.wfile.write(png)

        def log_message(self, *_args):
            return

    server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    port = server.server_address[1]
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        yield f"http://127.0.0.1:{port}/snapshot.png"
    finally:
        server.shutdown()
        server.server_close()


def write_chatter_wav(dest: Path, duration_sec: float = 4.0, sample_rate: int = 48000) -> Path:
    """Synthesize a 48 kHz mono WAV with 2-flute 12000 RPM harmonics + 1840 Hz chatter."""
    total_samples = int(duration_sec * sample_rate)
    frames = bytearray()
    two_pi = 2.0 * math.pi
    for i in range(total_samples):
        t = i / sample_rate
        # Tooth-passing harmonics for 2 flutes at 12000 RPM: f_t = 400 Hz, 800 Hz, 1200 Hz
        val = (
            0.05 * math.sin(two_pi * 400.0 * t)
            + 0.03 * math.sin(two_pi * 800.0 * t)
            + 0.02 * math.sin(two_pi * 1200.0 * t)
            + 0.78 * math.sin(two_pi * 1840.0 * t)
        )
        sample = max(-32767, min(32767, int(val * 32767)))
        frames.extend(struct.pack("<h", sample))

    with wave.open(str(dest), "wb") as wf:
        wf.setnchannels(1)
        wf.setsampwidth(2)
        wf.setframerate(sample_rate)
        wf.writeframes(bytes(frames))
    return dest


def attach_error_collectors(page, *, allow_statuses: set[int] | None = None, allow_paths: tuple[str, ...] = EXPECTED_EMPTY_404):
    page_errors: list[str] = []
    bad_responses: list[str] = []
    allowed_codes = allow_statuses or set()

    def on_response(resp):
        if resp.status < 400:
            return
        if resp.status in allowed_codes:
            return
        if resp.status == 404 and any(resp.url.endswith(p) for p in allow_paths):
            return
        bad_responses.append(f"{resp.status} {resp.request.method} {resp.url}")

    page.on("pageerror", lambda err: page_errors.append(str(err)))
    page.on("response", on_response)
    return page_errors, bad_responses


def assert_clean(page_errors: list[str], bad_responses: list[str], label: str) -> None:
    assert not page_errors, f"[{label}] Unexpected pageerror(s): {page_errors}"
    assert not bad_responses, f"[{label}] Unexpected HTTP >=400 response(s): {bad_responses}"


def launch_browser(pw, extra_args: list[str] | None = None):
    options: dict = {}
    executable = resolve_browser_executable()
    if executable:
        options["executable_path"] = executable
    if extra_args:
        options["args"] = extra_args
    return pw.chromium.launch(**options)


# ---------------------------------------------------------------------------
# Scenario 1: auth
# ---------------------------------------------------------------------------
def scenario_auth(pw) -> None:
    binary = ensure_binary()

    # 1. Missing-token startup rejection before opening machine or creating DB
    with tempfile.TemporaryDirectory(prefix="cncdeck-auth-missing-") as tmp:
        res = subprocess.run(
            [str(binary), "serve", "--require-api-token"],
            cwd=tmp,
            env=clean_env({"CARVERA_API_TOKEN": "former-token"}),
            capture_output=True,
            text=True,
            timeout=10,
        )
        assert res.returncode == 1, f"Expected exit 1, got {res.returncode}"
        assert "--require-api-token requires CNCDECK_API_TOKEN" in res.stderr, res.stderr
        assert list(Path(tmp).iterdir()) == [], f"Expected empty dir on failed start: {list(Path(tmp).iterdir())}"

    browser = launch_browser(pw)
    try:
        # 2. Default no-token mode, env-only without flag, and explicit --require-api-token=false
        for env_vals, args in [
            ({}, []),
            ({"CNCDECK_API_TOKEN": "unused-token"}, []),
            ({"CNCDECK_API_TOKEN": "unused-token"}, ["--require-api-token=false"]),
        ]:
            with run_daemon(listen="0.0.0.0:0", extra_args=args, env_overrides=env_vals) as (base, _proc, _tmp):
                status, body = http_request(f"{base}/ui/config")
                assert status == 200 and json.loads(body) == {"authentication_required": False}
                status, _ = http_request(f"{base}/status")
                assert status == 200

                # Same-origin check allowed, cross-site check blocked with 403
                status, _ = http_request(
                    f"{base}/gcode/inspect",
                    method="POST",
                    headers={"Origin": base, "X-CNCdeck-Client": "web", "Sec-Fetch-Site": "same-origin"},
                    body="G21 G90 G54\nG1 X1 F100",
                )
                assert status == 200, f"Same-origin inspect expected 200, got {status}"
                status, _ = http_request(
                    f"{base}/status",
                    headers={"Origin": "https://elsewhere.example", "X-CNCdeck-Client": "web", "Sec-Fetch-Site": "cross-site"},
                )
                assert status == 403, f"Cross-site status expected 403, got {status}"

                page = browser.new_page(viewport={"width": 1440, "height": 1000})
                page_errors, bad_responses = attach_error_collectors(page)
                page.goto(f"{base}/#workspace")
                page.locator(".ws-canvas canvas").wait_for()
                assert not page.locator("#login").is_visible()
                expect(page).to_have_title("CNCdeck · Setup & stock")
                assert_clean(page_errors, bad_responses, "auth-default")
                page.close()

        # 3. Token opt-in with --require-api-token + CNCDECK_API_TOKEN
        token = "e2e-secret-token"
        with run_daemon(
            listen="0.0.0.0:0",
            extra_args=["--require-api-token"],
            env_overrides={"CNCDECK_API_TOKEN": token},
        ) as (base, _proc, _tmp):
            status, body = http_request(f"{base}/ui/config")
            assert status == 200 and json.loads(body) == {"authentication_required": True}
            for bad_auth in ("", "Bearer wrong"):
                st, _ = http_request(f"{base}/status", headers={"Authorization": bad_auth})
                assert st == 401, f"Expected 401 for auth={bad_auth!r}, got {st}"
            st, _ = http_request(f"{base}/status", headers={"Authorization": f"Bearer {token}"})
            assert st == 200

            cli = subprocess.run(
                [str(binary), "status", "--url", base],
                env=clean_env({"CNCDECK_API_TOKEN": token}),
                capture_output=True,
                text=True,
                timeout=10,
            )
            assert cli.returncode == 0, cli.stderr
            assert "CNCdeck" in cli.stdout, cli.stdout

            page = browser.new_page(viewport={"width": 1440, "height": 1000})
            page_errors, bad_responses = attach_error_collectors(page, allow_statuses={401})
            page.goto(f"{base}/#workspace")
            login = page.locator("#login:not([hidden])")
            login.wait_for()
            expect(page.get_by_role("heading", name="API token required")).to_be_visible()

            # Wrong token rejected
            page.locator("#token").fill("wrong-token")
            page.locator("#login-form button[type='submit']").click()
            expect(page.locator("#error")).to_contain_text("not accepted")

            # Valid token logs in cleanly, keeps token only in memory
            page.locator("#token").fill(token)
            page.locator("#login-form button[type='submit']").click()
            page.locator(".ws-canvas canvas").wait_for()
            expect(page.locator("#connection-label")).to_have_text("Simulator connected")
            assert page.evaluate("() => localStorage.length === 0 && sessionStorage.length === 0")

            # Logout via #lock ("Forget API token") clears token back to login
            page.locator("#lock").click()
            login.wait_for()
            expect(page.get_by_role("heading", name="API token required")).to_be_visible()

            # Login again, then reload must clear in-memory token back to login
            page.locator("#token").fill(token)
            page.locator("#login-form button[type='submit']").click()
            page.locator(".ws-canvas canvas").wait_for()
            page.reload()
            login.wait_for()

            assert_clean(page_errors, bad_responses, "auth-token")
            page.close()

        # 4. API-only mode (--disable-web-ui)
        with run_daemon(listen="127.0.0.1:0", extra_args=["--disable-web-ui"]) as (base, _proc, _tmp):
            st_cfg, _ = http_request(f"{base}/ui/config")
            st_ok, _ = http_request(f"{base}/status")
            assert st_cfg == 404, f"Expected 404 for /ui/config in API-only mode, got {st_cfg}"
            assert st_ok == 200, f"Expected 200 for /status in API-only mode, got {st_ok}"
    finally:
        browser.close()


# ---------------------------------------------------------------------------
# Scenario 2: workspace_fixtures
# ---------------------------------------------------------------------------
def scenario_workspace_fixtures(pw) -> None:
    browser = launch_browser(pw)
    try:
        with run_daemon() as (base, _proc, _tmp):
            page = browser.new_page(viewport={"width": 1720, "height": 1400})
            page_errors, bad_responses = attach_error_collectors(page)
            writes: list[str] = []
            page.on("request", lambda r: writes.append(r.url) if r.method != "GET" else None)

            def get_ws(path: str = "/workspace"):
                return page.request.get(f"{base}{path}").json()

            def wait_clean():
                page.wait_for_function(
                    "() => document.querySelector('#ws-save')?.disabled === true && !document.querySelector('#ws-revision')?.textContent.includes('Unsaved')"
                )

            def wait_dirty():
                page.wait_for_function(
                    "() => document.querySelector('#ws-save')?.disabled === false && document.querySelector('#ws-revision')?.textContent.includes('Unsaved')"
                )

            def save_ws():
                page.locator("#ws-save").click()
                wait_clean()

            def next_step(heading: str):
                page.locator("#ws-next").click()
                page.get_by_role("heading", name=heading, exact=True).wait_for()

            def check_jaw_labels():
                labels = page.locator(".ws-jaw-label")
                assert labels.count() == 2
                for kind, name in (("fixed", "Fixed jaw"), ("adjustable", "Adjustable jaw")):
                    lbl = page.locator(f'.ws-jaw-label[data-jaw-kind="{kind}"]')
                    assert lbl.is_visible()
                    assert lbl.inner_text() == name
                    assert lbl.get_attribute("data-vise-id") == "vise-1"
                colors = labels.evaluate_all("nodes => nodes.map(n => getComputedStyle(n).borderColor)")
                assert colors[0] != colors[1], f"Jaw label border colors matched: {colors}"

            page.goto(f"{base}/#workspace")
            page.locator(".ws-canvas canvas").wait_for()
            expect(page).to_have_title("CNCdeck · Setup & stock")
            assert page.evaluate("() => getComputedStyle(document.documentElement).getPropertyValue('--green').trim()") == "#ff8a36"
            assert page.locator("#ws-cutsim-panel").count() == 0, "#ws-cutsim-panel must NOT appear on #workspace"
            wait_clean()
            assert get_ws()["revision"] == 0

            # Jaw labels visible and follow camera
            check_jaw_labels()
            persp_pos = page.locator(".ws-jaw-label").evaluate_all("nodes => nodes.map(n => [n.style.left, n.style.top])")
            page.locator('[data-view="top"]').click()
            check_jaw_labels()
            top_pos = page.locator(".ws-jaw-label").evaluate_all("nodes => nodes.map(n => [n.style.left, n.style.top])")
            assert top_pos != persp_pos, "Jaw labels did not update on camera view change"
            page.locator('[data-view="perspective"]').click()

            # Pre-mount 90° rotation leaves setup unsaved and balanced, then rotate full circle back to 0°
            original = get_ws()
            for expected_yaw in (90, 180, 270, 0):
                with page.expect_response(
                    lambda r: r.url == f"{base}/workspace/jaws/preview" and (r.request.post_data_json or {}).get("action") == "rotate-setup"
                ) as resp_info:
                    page.locator("[data-rotate-setup]").click()
                rot_payload = resp_info.value.json()
                page.wait_for_function("() => !document.querySelector('[data-rotate-setup]').disabled")
                assert rot_payload["setup"]["vises"][0]["jaws"]["fixed"]["pose"]["yaw_degrees"] == expected_yaw
                assert rot_payload["setup"]["vises"][0]["jaws"]["adjustable"]["pose"]["yaw_degrees"] == expected_yaw
                assert rot_payload["setup"]["stock"]["pose"]["yaw_degrees"] == 0
                assert rot_payload["setup"]["vises"][0]["jaws"]["fixed"]["mounted"] is False
                check_jaw_labels()
            assert get_ws() == original, "Rotation preview must not auto-save"

            # Invalid hole disables next & save
            page.locator("[data-jaw-anchor]").select_option("M6-X053-Y011")
            page.wait_for_function("() => document.querySelector('.ws-mount-state')?.textContent.includes('does not fit')")
            assert page.locator("#ws-next").is_disabled()
            assert page.locator("#ws-save").is_disabled()

            # Mount valid fixed-jaw hole -> dirty -> test save failure & retry -> clean
            page.locator("[data-jaw-anchor]").select_option("M6-X073-Y171")
            wait_dirty()

            def fail_put(route):
                if route.request.method == "PUT":
                    route.fulfill(status=500, json={"error": "Test save failure"})
                else:
                    route.continue_()

            page.route(f"{base}/workspace", fail_put)
            page.locator("#ws-save").click()
            page.wait_for_function("() => document.querySelector('.ws-error')?.textContent.includes('Test save failure')")
            wait_dirty()
            assert get_ws()["revision"] == 0
            page.unroute(f"{base}/workspace", fail_put)
            # Clear the intentional 500 from bad_responses before continuing
            bad_responses[:] = [b for b in bad_responses if not b.startswith("500 PUT")]

            save_ws()
            saved = get_ws()
            assert saved["revision"] == 1
            assert len(get_ws("/workspace/history")) == 1

            # Repeated unchanged PUT preserves revision and history
            idem_resp = page.request.put(
                f"{base}/workspace",
                data={**saved, "updated_at": "2030-01-01T00:00:00Z"},
            )
            assert idem_resp.status == 200
            assert idem_resp.json() == saved
            assert len(get_ws("/workspace/history")) == 1

            # Dirty + Discard edits (#ws-revert) restores clean state
            page.locator('#ws-steps [data-step="stock"]').click()
            page.locator('[data-path="stock.size.0"]').fill("124")
            page.locator('[data-path="stock.size.0"]').blur()
            wait_dirty()
            expect(page.locator("#ws-stock-size")).to_contain_text("124.00")
            page.locator(".ws-record-tools > summary").click()
            page.locator("#ws-revert").click()
            wait_clean()
            expect(page.locator("#ws-stock-size")).to_contain_text("120.00")

            # Fixed-jaw indication (simulated: auto-hides example stock; skewed 0.120°, then aligned 0.000°) -> Stock -> Adjustable jaw -> Check
            page.locator('#ws-steps [data-step="indicate"]').click()
            page.locator("[data-face-sim]").click()
            page.wait_for_function("() => document.querySelector('.ws-reference-result')?.textContent.includes('0.120')")
            page.get_by_text("Simulation & probe settings", exact=True).click()
            page.locator("#ws-face-angle").fill("0")
            page.locator("#ws-face-offset").fill("0")
            page.locator("[data-face-sim]").click()
            page.wait_for_function("() => document.querySelector('.ws-reference-result')?.textContent.includes('0.000')")
            next_step("Stock")

            # Stock width resize & adjustable jaw search + selection
            page.locator('[data-path="stock.size.1"]').fill("60")
            page.locator('[data-path="stock.size.1"]').blur()
            next_step("Adjustable jaw")
            page.locator("[data-candidate-adjustable]").wait_for()
            page.locator("[data-search-jaws='adjustable']").click()
            page.wait_for_function("() => document.querySelector('#ws-candidates')?.getAttribute('aria-busy') === 'false'")
            assert "Aligned" in page.locator("#ws-candidate-choice option:checked").inner_text()
            page.locator("[data-candidate-adjustable]").click()
            wait_dirty()
            next_step("Check")

            # Simulate clamp on Check step; legacy #ws-measurement-panel is removed
            page.locator("#ws-sim-clamp").click()
            page.wait_for_function("() => document.querySelector('.ws-review')?.textContent.includes('simulated')")
            assert page.locator("#ws-measurement-panel").count() == 0, "Legacy #ws-measurement-panel must remain deleted"

            # Operator clamp-report lock & release
            before_clamp = get_ws()
            clamp_resp = page.request.post(
                f"{base}/workspace/jaws/clamp-report",
                data={"revision": before_clamp["revision"], "vise_id": "vise-1", "action": "report-clamped", "operator_reported": True},
            )
            assert clamp_resp.status == 200
            page.reload()
            page.locator("#ws-report-released").wait_for()
            page.locator('[data-journey="stock"]').click()
            assert page.locator('[data-path="stock.size.1"]').is_disabled()
            page.locator("#ws-report-released").click()
            page.wait_for_function("() => !document.querySelector('[data-path=\"stock.size.1\"]').disabled")

            # Grouped 90° rotation of mounted setup -> dirty -> save -> check yaw
            page.locator('[data-journey="fixture"]').click()
            page.locator("[data-rotate-setup]").click()
            wait_dirty()
            save_ws()
            rotated = get_ws()
            assert rotated["vises"][0]["jaws"]["fixed"]["pose"]["yaw_degrees"] == 90
            assert rotated["vises"][0]["jaws"]["adjustable"]["pose"]["yaw_degrees"] == 90
            assert rotated["stock"]["pose"]["yaw_degrees"] == 0
            assert rotated["stock"]["size"][0] == 60
            assert rotated["stock"]["size"][1] == 120

            # Stale revision PUT must return 409
            stale_put = page.request.put(f"{base}/workspace", data=saved)
            assert stale_put.status == 409, f"Expected 409 on stale revision, got {stale_put.status}"

            # Both-jaw planning isolation
            page.locator("[data-planning]").click()
            page.locator("#ws-search-stock-0").fill("110")
            page.locator("#ws-search-stock-1").fill("130")
            page.locator("[data-search-jaws]").click()
            page.locator("#ws-candidate-choice").wait_for()
            assert "INSTALLED SETUP UNCHANGED" in page.locator(".ws-view-label").inner_text()
            assert get_ws() == rotated
            page.locator("[data-candidate-commit]").click()
            page.get_by_text("Saved intended setup", exact=True).wait_for()
            committed = get_ws()
            assert committed["vises"] == rotated["vises"]
            assert committed["stock"] == rotated["stock"]

            # Workholding & Clamps tab: hides #ws-vise-inspector, adds & removes SMW toe clamp, persists across save
            page.locator('button[data-ws-panel="workholding"]').click()
            expect(page.locator("#ws-workholding-panel")).to_be_visible()
            expect(page.locator("#ws-vise-inspector")).to_be_hidden()

            # Select SMW toe clamp (first matching option containing "Toe Clamp" or default)
            toe_val = page.locator("#ws-wh-preset option").evaluate_all(
                "opts => (opts.find(o => /toe clamp/i.test(o.textContent)) || opts[0])?.value || ''"
            )
            assert toe_val, "No workholding preset available"
            page.locator("#ws-wh-preset").select_option(toe_val)
            page.locator("#ws-wh-add").click()
            expect(page.locator("#ws-wh-list .ws-wh-item")).to_have_count(1)
            wait_dirty()
            save_ws()

            # Reload and confirm workholding fixture persisted
            page.reload()
            page.locator(".ws-canvas canvas").wait_for()
            page.locator('button[data-ws-panel="workholding"]').click()
            expect(page.locator("#ws-workholding-panel")).to_be_visible()
            expect(page.locator("#ws-wh-list .ws-wh-item")).to_have_count(1)
            assert len(get_ws().get("fixtures", [])) == 1

            # Remove fixture, save, and verify persisted removal
            page.locator('[data-wh-remove="0"]').click()
            expect(page.locator("#ws-wh-list .ws-wh-item")).to_have_count(0)
            wait_dirty()
            save_ws()
            assert len(get_ws().get("fixtures", [])) == 0

            # Legacy #ws-preflight-section must remain deleted from #setup (canonical owner is #prepare?tab=inspect)
            assert page.locator("#ws-preflight-section").count() == 0, "Legacy #ws-preflight-section must remain deleted"

            # Local STL import & preview
            stl_bytes = (
                b"solid triangle\nfacet normal 0 0 1\nouter loop\n"
                b"vertex 0 0 0\nvertex 20 0 0\nvertex 0 30 0\n"
                b"endloop\nendfacet\nendsolid triangle\n"
            )
            page.locator("#ws-model-library > summary").click()
            page.locator("#ws-import-file").set_input_files(
                {"name": "triangle.stl", "mimeType": "application/octet-stream", "buffer": stl_bytes}
            )
            page.locator("[data-preview-model]").first.wait_for()
            page.locator("[data-preview-model]").first.click()
            page.wait_for_function("() => document.querySelector('.ws-view-label')?.textContent.includes('UNREGISTERED')")
            page.locator("#ws-fit").click()

            # View lifecycle across route switch & mobile layout
            page.locator('nav a[href="#run"]').click()
            page.locator('nav a[href="#setup"]').click()
            page.locator(".ws-canvas canvas").wait_for()
            assert page.locator(".ws-canvas canvas").count() == 1

            page.set_viewport_size({"width": 390, "height": 900})
            page.wait_for_timeout(100)
            assert page.evaluate("() => document.documentElement.scrollWidth <= innerWidth + 1"), "Mobile horizontal overflow on #workspace"

            # Verify no non-workspace writes were triggered
            unsafe = [u for u in writes if not (u == f"{base}/workspace" or u.startswith(f"{base}/workspace/"))]
            assert not unsafe, f"Unexpected non-workspace writes: {unsafe}"
            assert_clean(page_errors, bad_responses, "workspace_fixtures")
            page.close()
    finally:
        browser.close()


# ---------------------------------------------------------------------------
# Scenario 3: simulate_cockpit
# ---------------------------------------------------------------------------
def scenario_simulate_cockpit(pw) -> None:
    browser = launch_browser(pw)
    try:
        with run_daemon() as (base, _proc, _tmp):
            page = browser.new_page(viewport={"width": 1440, "height": 1000})
            page_errors, bad_responses = attach_error_collectors(page)

            # Seed T1 in the Tool Library so T1 in test_pocket.nc resolves and hides fallback cutter controls
            st_code, _ = http_request(
                f"{base}/tool-library/1",
                method="PUT",
                headers={"Content-Type": "application/json"},
                body=json.dumps({
                    "number": 1,
                    "name": "1/4 in 2F Flat Endmill",
                    "kind": "endmill",
                    "diameter_mm": 6.35,
                    "flute_length_mm": 19.0,
                    "stickout_mm": 28.0,
                    "flutes": 2,
                    "holder_diameter_mm": 16.0,
                    "holder_length_mm": 25.0,
                    "material": "carbide",
                }),
            )
            assert st_code in (200, 201), f"seed T1 failed with HTTP {st_code}"

            # 1. Dedicated #simulate cockpit: zero vise-jaw setup steps, no showcase button, no duplicate CamCraft button
            page.goto(f"{base}/#simulate")
            expect(page.locator("#ws-cutsim-run")).to_be_visible(timeout=8000)
            assert page.locator("#ws-steps").count() == 0, "vise-jaw steps (#ws-steps) must not appear on #simulate"
            assert page.locator("#ws-vise-journeys").count() == 0, "vise-setup journeys (#ws-vise-journeys) must not appear on #simulate"
            assert page.locator("#ws-cutsim-showcase").count() == 0, "legacy showcase button must not appear on #prepare"
            assert page.locator("#ws-camcraft-btn").count() == 0, "Export to CamCraft belongs only on #setup, not #prepare"

            # 2. Load real G-code (.nc) + real CAD target (.stl) together via #ws-cutsim-file -> Simulate 3D Cut
            nc_path = Path(_tmp) / "test_pocket.nc"
            nc_path.write_text(
                "(Test 6061 Pocket)\n"
                "G21 G90 G17 G54\n"
                "T1 M6\n"
                "M3 S12000\n"
                "G0 Z6.00\n"
                "G0 X18.00 Y14.00\n"
                "G1 Z-2.00 F140\n"
                "G1 X102.00 Y14.00 F480\n"
                "G1 X102.00 Y66.00 F480\n"
                "G1 X18.00 Y66.00 F480\n"
                "G1 X18.00 Y14.00 F480\n"
                "G1 Z-6.50 F140\n"
                "G1 X102.00 Y14.00 F480\n"
                "G1 X102.00 Y66.00 F480\n"
                "G1 X18.00 Y66.00 F480\n"
                "G1 X18.00 Y14.00 F480\n"
                "G0 Z6.00\n"
                "M5\n"
                "M30\n",
                encoding="utf-8",
            )
            stl_path = ROOT / "testdata" / "e2e_parts" / "smw_workstop" / "smw_workstop.stl"
            assert stl_path.is_file(), f"Missing real CAD fixture {stl_path}"
            page.locator("#ws-cutsim-file").set_input_files([str(nc_path), str(stl_path)])
            expect(page.locator("#ws-cutsim-cad-status")).to_contain_text("smw_workstop.stl", timeout=10000)
            expect(page.locator("#ws-cutsim-fallback-tool")).to_be_hidden()

            page.locator("#ws-cutsim-run").click()
            expect(page.locator("#ws-cockpit-hud")).to_be_visible(timeout=12000)
            assert page.locator("#ws-cutsim-kpis .ws-cutsim-kpi").count() == 6
            assert page.locator("#ws-cockpit-hud .ws-hud-pill").count() >= 4

            # 3. CAD Diff Heatmap mode
            hm_btn = page.locator('#ws-cockpit-hud button[data-hud-mode="heatmap"]')
            expect(hm_btn).to_be_enabled()
            hm_btn.click()
            expect(hm_btn).to_have_attribute("aria-pressed", "true")
            expect(page.locator("#ws-heatmap-legend")).to_be_visible()

            # 4. Force Trail mode
            force_btn = page.locator('#ws-cockpit-hud button[data-hud-mode="force"]')
            force_btn.click()
            expect(force_btn).to_have_attribute("aria-pressed", "true")
            expect(page.locator("#ws-force-legend")).to_be_visible()

            # 5. Peak-force corner move inspection + 1-click Restart from Line modal
            peak_idx = page.evaluate("() => window.__cncdeckCockpit.selectPeakForceMove()")
            assert isinstance(peak_idx, int) and peak_idx >= 0, f"selectPeakForceMove() failed: {peak_idx}"
            expect(page.locator("#ws-move-inspector")).to_be_visible()
            expect(page.locator("#ws-move-restart-btn")).to_be_visible()

            page.locator("#ws-move-restart-btn").click()
            expect(page.locator("#job-restart-dialog")).to_be_visible()
            # Work around step="10" min="1" default value="120" stepMismatch if present on #restart-plunge-feed
            if page.locator("#job-restart-prepare").is_hidden():
                page.locator("#restart-plunge-feed").fill("121")
                page.locator("#job-restart-plan-btn").click()
            expect(page.locator("#job-restart-prepare")).to_be_visible(timeout=8000)
            expect(page.locator("#job-restart-prepare")).to_be_enabled()
            expect(page.locator("#job-restart-error")).to_be_hidden()
            assert page.locator("#job-restart-preview").inner_text().strip() != ""
            page.locator("#job-restart-close").click()
            expect(page.locator("#job-restart-dialog")).to_be_hidden()

            # 6. OptiPath optimization from HUD -> auto-switch to OptiPath tab + strictly lower Peak Force + Before/After toggle
            page.locator("#ws-hud-optimize").click()
            expect(page.locator(".ws-optipath-card")).to_be_visible(timeout=12000)
            expect(page.locator('button[data-sim-tab="optipath"]')).to_have_attribute("aria-selected", "true")

            opti_text = page.locator(".ws-optipath-card").inner_text()
            m_force = re.search(r"Peak Cutting Force\s*([\d.]+)\s*→\s*([\d.]+)\s*N", opti_text, re.I)
            assert m_force, f"Could not parse Peak Cutting Force from OptiPath card: {opti_text}"
            orig_force, opt_force = float(m_force.group(1)), float(m_force.group(2))
            assert opt_force < orig_force, f"Expected OptiPath Peak Force to decrease: {orig_force} -> {opt_force}"

            before_btn = page.locator('button[data-opti-phase="before"]')
            after_btn = page.locator('button[data-opti-phase="after"]')
            before_btn.click()
            expect(before_btn).to_have_attribute("aria-pressed", "true")
            after_btn.click()
            expect(after_btn).to_have_attribute("aria-pressed", "true")

            # 7. Op 2 Flip tab -> Simulate Op 2 Flip -> Breakthrough Cells > 0
            page.locator('button[data-sim-tab="op2"]').click()
            page.locator("#ws-op2-fill-facing").click()
            page.locator("#ws-op2-run").click()
            expect(page.locator(".ws-op2-card")).to_be_visible(timeout=12000)
            op2_text = page.locator(".ws-op2-card").inner_text()
            m_bt = re.search(r"Breakthrough Cells\s*(\d+)", op2_text, re.I)
            assert m_bt and int(m_bt.group(1)) > 0, f"Expected Breakthrough Cells > 0: {op2_text}"

            # 8. CamCraft Export popover on its single canonical home (#setup)
            page.goto(f"{base}/#setup")
            expect(page.locator("#ws-camcraft-btn")).to_be_visible(timeout=8000)
            page.locator("#ws-camcraft-btn").click()
            pop = page.locator("#ws-camcraft-popover")
            expect(pop).to_be_visible(timeout=8000)
            expect(pop).to_contain_text("machine.mch")
            expect(pop).to_contain_text("tools.camtools")
            assert re.search(r"fixtures-rev\d+\.stl", pop.inner_text()), f"Missing fixtures-rev*.stl in popover: {pop.inner_text()}"
            page.locator("#ws-camcraft-close").click()
            expect(pop).to_be_hidden()

            # 9. #program offline inspection + "Simulate in 3D →" handoff
            page.goto(f"{base}/#program")
            page.locator("#program-text").fill("G21 G90 G54\nG1 X-2 F100\nM30")
            page.get_by_role("button", name="Inspect offline", exact=True).click()
            expect(page.get_by_text("Partial geometry", exact=True)).to_be_visible()
            with page.expect_download() as dl_info:
                page.get_by_role("button", name="Export report").click()
            report = json.loads(Path(dl_info.value.path()).read_text())
            assert report.get("program", report)["motion_blocks"] == 1

            page.locator("#program-text").fill(
                "G21 G90 G17 G54\nM3 S12000\nG0 X10 Y10 Z5\nG1 Z-1.5 F150\nG1 X45 Y25 F400\nG0 Z5\nM5\nM30\n"
            )
            page.locator('[data-action="simulate-program"]').click()
            expect(page.locator("#ws-cockpit-hud")).to_be_visible(timeout=12000)
            assert page.evaluate("() => location.hash") == "#prepare?tab=sim"

            assert_clean(page_errors, bad_responses, "simulate_cockpit")
            page.close()
    finally:
        browser.close()


# ---------------------------------------------------------------------------
# Scenario 4: machine_chatter_vision
# ---------------------------------------------------------------------------
def scenario_machine_chatter_vision(pw) -> None:
    with tempfile.TemporaryDirectory(prefix="cncdeck-chatter-wav-") as wav_dir:
        wav_path = write_chatter_wav(Path(wav_dir) / "chatter_1840hz.wav")
        browser = launch_browser(pw)
        try:
            with fake_camera_server() as cam_url, run_daemon(
                camera_url=cam_url,
                extra_args=["--audio-input", f"file:{wav_path}"],
            ) as (base, proc, _tmp):
                page = browser.new_page(viewport={"width": 1440, "height": 1100})
                page_errors, bad_responses = attach_error_collectors(page)

                # 1. Feed/spindle overrides, MDI (1-click without spindle), and EXT toggle live exclusively on #pendant
                page.goto(f"{base}/#pendant")
                expect(page.locator("#connection-label")).to_have_text("Simulator connected")
                expect(page).to_have_title("CNCdeck · Control & pendant")
                page.locator('[data-action="set-feed-override"][data-percent="75"]').click()
                expect(page.locator("#override-feed-live")).to_have_text("75%")
                page.locator('[data-action="set-spindle-override"][data-percent="125"]').click()
                expect(page.locator("#override-spindle-live")).to_have_text("125%")

                # 2. Direct 1-click MDI without spindle
                page.locator("#pendant-mdi-details > summary").click()
                page.locator("#mdi-command").fill("G90 G0 X12 Y8")
                page.locator('#mdi-form button[type="submit"]').click()
                expect(page.get_by_text("G90 G0 X12 Y8", exact=True)).to_be_visible()

                # 3. EXT SSR Vacuum toggle ON / OFF on #pendant
                vac_btn = page.locator('#pendant-cockpit [data-action="toggle-vacuum-ext"]')
                vac_btn.click()
                expect(page.locator(".pendant-ext-panel")).to_contain_text("ON", timeout=6000)
                vac_btn.click()
                expect(page.locator(".pendant-ext-panel")).to_contain_text("OFF", timeout=6000)

                # Switch to #run: verify no duplicate pendant/probe/MDI controls, test vacuum policy & monitoring
                page.goto(f"{base}/#run")
                expect(page).to_have_title("CNCdeck · Run & monitor")
                assert page.locator("#mdi-form").count() == 0, "MDI must not be duplicated on #run"
                assert page.locator("#probe-routine-form").count() == 0, "Legacy probing form must not exist on #run"
                assert page.locator("#vacuum-ext-toggle").count() == 0, "EXT toggle must not be duplicated on #run"

                vac_panel = page.locator("#machine-vacuum-panel")
                expect(vac_panel).to_be_visible()
                page.locator("#vac-auto-ext").check()
                page.locator("#vac-cooldown").fill("15")
                page.locator('#vacuum-policy-form button[type="submit"]').click()
                expect(page.locator("#notice")).to_be_visible()

                # 4. Live Telemetry & Spindle Watchdog panel
                expect(page.locator("#machine-telemetry-panel")).to_be_visible()
                expect(page.locator("#tele-charts-live")).to_be_visible()

                # 5. Visual Checkpoints capture & thumbnail <img> render
                vision_panel = page.locator("#machine-vision-panel")
                vision_panel.evaluate("el => { el.open = true; el.scrollIntoView({block:'center'}); }")
                page.locator("#vision-notes").fill("Pre-cut fixture check")
                page.locator("#vision-capture-btn").click()
                img = page.locator("#vision-filmstrip img").first
                expect(img).to_be_visible(timeout=8000)
                page.wait_for_function(
                    "() => { const i = document.querySelector('#vision-filmstrip img'); return i && i.complete && i.naturalWidth > 0; }"
                )

                # 6. Acoustic Chatter FFT Monitor: zero debug controls, daemon-streamed FFT from 1840 Hz chatter WAV
                chatter_panel = page.locator("#machine-chatter-panel")
                chatter_panel.evaluate("el => { el.open = true; el.scrollIntoView({block:'center'}); }")
                assert page.locator("#chatter-btn-demo").count() == 0, "#chatter-btn-demo must not exist"
                assert page.locator("#chatter-inject-spike").count() == 0, "#chatter-inject-spike must not exist"
                expect(page.locator("#chatter-device")).to_be_visible()
                expect(page.locator("#chatter-btn-mic")).to_have_text("Start Capture")

                page.locator("#chatter-btn-mic").click()
                expect(page.locator("#chatter-btn-mic")).to_have_text("Stop Capture", timeout=8000)
                expect(page.locator("#chatter-status-text")).to_have_text(
                    re.compile(r"capture active|FFT", re.I),
                    timeout=8000,
                )

                # Wait for live FFT frames and verify Chatter Index rises above standby (> 0)
                page.wait_for_function(
                    """() => {
                        const txt = document.querySelector('#chatter-index-badge')?.textContent?.trim() || '';
                        const m = txt.match(/(?:Chatter|Elevated|Stable)\\s+(\\d+)/i);
                        return m && Number(m[1]) > 0;
                    }""",
                    timeout=8000,
                )
                badge_text = page.locator("#chatter-index-badge").inner_text().strip()
                m_idx = re.search(r"(?:Chatter|Elevated|Stable)\s+(\d+)", badge_text, re.I)
                assert m_idx and int(m_idx.group(1)) > 0, f"Unexpected chatter index badge: {badge_text!r}"

                # Verify #chatter-canvas renders non-blank spectrum/waterfall pixels beyond idle background
                non_bg_pixels = page.evaluate(
                    """() => {
                        const c = document.getElementById('chatter-canvas');
                        const ctx = c.getContext('2d');
                        const d = ctx.getImageData(0, 0, c.width, c.height).data;
                        let lit = 0;
                        for (let i = 0; i < d.length; i += 4) {
                            if (d[i] > 40 || d[i + 1] > 40 || d[i + 2] > 40) lit++;
                        }
                        return lit;
                    }"""
                )
                assert non_bg_pixels > 500, f"Chatter canvas appears blank (only {non_bg_pixels} lit pixels)"

                # Toggle auto-nudge (updates daemon audio config via PUT /machining/audio/config)
                with page.expect_response(
                    lambda r: r.url.endswith("/machining/audio/config") and r.request.method == "PUT"
                ) as cfg_resp_info:
                    page.locator("#chatter-auto-nudge").check()
                assert cfg_resp_info.value.status == 200, (
                    f"Expected 200 on PUT /machining/audio/config, got {cfg_resp_info.value.status}"
                )

                # Stop daemon capture cleanly
                with page.expect_response(
                    lambda r: r.url.endswith("/machining/audio/stop") and r.request.method == "POST"
                ) as stop_resp_info:
                    page.locator("#chatter-btn-mic").click()
                assert stop_resp_info.value.status == 200, (
                    f"Expected 200 on POST /machining/audio/stop, got {stop_resp_info.value.status}"
                )
                expect(page.locator("#chatter-btn-mic")).to_have_text("Start Capture", timeout=8000)
                expect(page.locator("#chatter-index-badge")).to_have_text("Standby", timeout=8000)

                # 7. Stationary Configuration, Jobs, and Firmware workflows
                page.locator('nav a[href="#system"]').click()
                page.get_by_role("button", name="Take backup").click()
                page.get_by_role("button", name="Save profile", exact=True).click()
                expect(page.locator("#notice")).to_have_text("Machine profile saved.")
                with page.expect_download() as prof_dl:
                    page.get_by_role("button", name="Export connection profile").click()
                prof = json.loads(Path(prof_dl.value.path()).read_text())
                assert prof_dl.value.suggested_filename == "cncdeck-profile.json"
                assert prof["target"] == "simulator"
                assert "password" not in json.dumps(prof)
                page.get_by_role("button", name="Take backup").click()
                page.locator("#after").select_option(index=1)
                page.get_by_role("button", name="Compare backups").click()
                expect(page.get_by_text("Configuration content is unchanged.")).to_be_visible()

                # Machine preflight against the saved profile
                page.goto(f"{base}/#program")
                page.locator("#program-text").fill("G21 G90 G54\nG1 X-2 F100\nM30")
                page.get_by_role("button", name="Check against machine").click()
                expect(page.get_by_text("Geometry covered", exact=True)).to_be_visible()
                page.locator("#program-text").fill("G21 G90 G54\nG1 X-999 F100")
                page.get_by_role("button", name="Check against machine").click()
                expect(page.locator(".issues").get_by_text(re.compile("below minimum"))).to_be_visible()

                # Job upload & download in #run (simulator now has full machining job UI parity)
                page.locator('nav a[href="#run"]').click()
                page.locator("#job-program").wait_for(state="attached")
                # The initial Run view replaces the file input when its data arrives.
                # Refresh waits for that render before we pick a file.
                refresh = page.locator("#refresh")
                refresh.click()
                expect(refresh).to_be_enabled()
                payload = b"G21 G90 G17 G54\nG0 Z10\nG0 X10 Y10\nG1 Z-1 F120\nG1 X20 Y10 F300\nG0 Z10\nM5\nM30\n"
                page.locator("#job-program").set_input_files(
                    {"name": "e2e-test.nc", "mimeType": "text/plain", "buffer": payload}
                )
                expect(page.locator(".job-file-pick span")).to_have_text("e2e-test.nc")
                page.get_by_role("button", name="Upload program", exact=True).click()
                expect(page.locator(".jobs-programs table")).to_contain_text("e2e-test.nc", timeout=8000)
                with page.expect_download() as file_dl:
                    page.locator(".jobs-programs .job-download").first.click()
                assert Path(file_dl.value.path()).read_bytes() == payload

                # Firmware routes mocked locally (zero GitHub network calls)
                release = {"source": "community", "version": "2.2.0c", "bytes": 400000, "sha256": "a" * 64}
                page.route(
                    "**/firmware/updates?*",
                    lambda route: route.fulfill(
                        json={"installed_version": "2.2.0c", "latest": release, "status": "current", "pending_installations": []}
                    ),
                )
                page.route(
                    "**/firmware/downloads",
                    lambda route: route.fulfill(
                        json={"id": "a" * 64, "release": release, "publisher_digest_verified": True}
                    ),
                )
                page.goto(f"{base}/#firmware")
                page.get_by_role("button", name="Check for updates").click()
                expect(page.get_by_text("current", exact=True)).to_be_visible()
                page.get_by_role("button", name="Download this release").click()
                expect(page.get_by_text("Firmware downloaded", exact=True)).to_be_visible()
                expect(page.get_by_text("400000", exact=True)).to_be_visible()

                # Mobile viewport check on #run + connection health still visible on <=760px + disconnect observation
                page.set_viewport_size({"width": 414, "height": 896})
                page.locator('nav a[href="#run"]').click()
                expect(page.locator("#machine-telemetry-panel")).to_be_visible()
                expect(page.locator("#connection-label")).to_be_visible()
                assert page.evaluate("() => document.documentElement.scrollWidth <= innerWidth"), "Mobile overflow on #run"

                assert_clean(page_errors, bad_responses, "machine_chatter_vision")

                proc.terminate()
                expect(page.locator("#state-badge")).to_have_text("Disconnected", timeout=15000)
                page.close()
        finally:
            browser.close()


# ---------------------------------------------------------------------------
# Scenario 5: metrology_tools_sheets
# ---------------------------------------------------------------------------
def scenario_metrology_tools_sheets(pw) -> None:
    browser = launch_browser(pw)
    try:
        with run_daemon() as (base, _proc, _tmp):
            page = browser.new_page(viewport={"width": 1440, "height": 1100})
            page_errors, bad_responses = attach_error_collectors(page)

            # Save a simulator configuration backup & profile so input checks are enabled on #tools
            cfg = page.request.post(f"{base}/configuration").json()
            prof_resp = page.request.post(f"{base}/profile", data={"configuration_id": cfg["id"]})
            assert prof_resp.status == 200, f"Failed to save profile: {prof_resp.status}"

            # 1. #tools: Crib-first above the fold + Live offset check sub-tab + System input commissioning
            page.goto(f"{base}/#tools")
            expect(page.get_by_role("heading", name="Tool library (Crib)")).to_be_visible()
            expect(page.locator(".tool-library-panel table")).to_contain_text("Wired Z Probe")

            page.locator('[data-action="set-subtab"][data-tab="offsets"]').click()
            page.get_by_label("Expected tool", exact=True).fill("1")
            page.get_by_label("Expected TLO (mm, optional)").fill("0")
            page.get_by_role("button", name="Check expected setup").click()
            expect(page.get_by_text("Check passed", exact=True)).to_be_visible()

            page.locator('nav a[href="#system"]').click()
            page.locator('[data-action="set-subtab"][data-tab="inputs"]').click()
            page.get_by_role("button", name="Begin input check").click()
            for state in ("closed", "open", "closed"):
                page.get_by_role("button", name=f"Confirm {state} — take readings").click()
            expect(page.locator("#error")).to_contain_text("Input did not change")
            expect(page.get_by_role("heading", name="cover · failed")).to_be_visible()
            # Clear the intentional 400 from constant input check failure
            bad_responses[:] = [b for b in bad_responses if "/input-checks/" not in b]

            page.locator('nav a[href="#tools"]').click()
            expect(page.get_by_role("heading", name="Tool library (Crib)")).to_be_visible()

            # Create T3 flat endmill
            page.locator('[data-action="new-tool-def"]').click()
            page.locator("#tl-number").fill("3")
            page.locator("#tl-name").fill("1/8 in 2F Flat Endmill")
            page.locator("#tl-diameter").fill("3.175")
            page.locator("#tl-stickout").fill("18")
            page.locator('#tool-library-form button[type="submit"]').click()
            expect(page.locator("main")).to_contain_text("1/8 in 2F Flat Endmill")

            # Create T8 single-form threadmill
            page.locator('[data-action="new-tool-def"]').click()
            page.locator("#tl-number").fill("8")
            page.locator("#tl-name").fill("M6x1 Single-Form Threadmill")
            page.locator("#tl-kind").select_option("threadmill")
            page.locator("#tl-diameter").fill("4.8")
            page.locator("#tl-flute-length").fill("12")
            page.locator("#tl-stickout").fill("25")
            page.locator("#tl-flutes").fill("3")
            page.locator("#tl-pitch-mm").fill("1.0")
            page.locator("#tl-tip-angle").fill("60")
            page.locator("#tl-single-form").check()
            page.locator('#tool-library-form button[type="submit"]').click()
            expect(page.locator("main")).to_contain_text("M6x1 Single-Form Threadmill")
            expect(page.locator("main")).to_contain_text("P1.00 · 60° · 1-form")

            # Edit T8
            page.locator('[data-action="edit-tool-def"][data-tool-number="8"]').click()
            page.locator("#tl-notes").fill("TiAlN coated M6x1")
            page.locator('#tool-library-form button[type="submit"]').click()
            expect(page.locator("main")).to_contain_text("TiAlN coated M6x1")

            # Delete T3
            page.locator('[data-action="delete-tool-def"][data-tool-number="3"]').click()
            page.locator("#confirm-yes").click()
            expect(page.locator("main")).not_to_contain_text("1/8 in 2F Flat Endmill")
            expect(page.locator("main")).to_contain_text("M6x1 Single-Form Threadmill")

            # Bulk import 3 tools from CSV with by_kind decade numbering, then export JSON
            page.locator("#tool-import-panel > summary").click()
            expect(page.locator("#tl-import-file")).to_be_visible()
            csv_payload = (
                "number,name,kind,diameter_mm,flute_length_mm,stickout_mm,flutes,holder_diameter_mm,holder_length_mm,material\n"
                ",3.175mm 2F Flat Endmill,endmill,3.175,12,22,2,16,30,carbide\n"
                ",3mm 2F Ballnose,ballnose,3,12,22,2,16,30,carbide\n"
                ",4.2mm Carbide Drill,drill,4.2,24,35,2,16,30,carbide\n"
            ).encode("utf-8")
            page.locator("#tl-import-file").set_input_files(
                {"name": "shop-crib.csv", "mimeType": "text/csv", "buffer": csv_payload}
            )
            page.locator("#tl-import-numbering").select_option("by_kind")
            page.locator('[data-action="import-tool-library"]').click()
            expect(page.locator("#tl-import-result")).to_contain_text("Imported 3 tools", timeout=8000)

            tool_table = page.locator(".tool-library-panel table")
            expect(tool_table).to_contain_text("3.175mm 2F Flat Endmill")
            expect(tool_table).to_contain_text("3mm 2F Ballnose")
            expect(tool_table).to_contain_text("4.2mm Carbide Drill")

            with page.expect_download() as tools_dl:
                page.locator('[data-action="export-tool-library"][data-format="json"]').click()
            assert tools_dl.value.suggested_filename == "cncdeck-tools.json"
            exported_raw = json.loads(Path(tools_dl.value.path()).read_text())
            exported_tools = exported_raw if isinstance(exported_raw, list) else exported_raw.get("tools", [])
            by_name = {t["name"]: t for t in exported_tools}
            assert "3.175mm 2F Flat Endmill" in by_name, exported_tools
            assert "3mm 2F Ballnose" in by_name, exported_tools
            assert "4.2mm Carbide Drill" in by_name, exported_tools
            n_endmill = by_name["3.175mm 2F Flat Endmill"]["number"]
            n_ballnose = by_name["3mm 2F Ballnose"]["number"]
            n_drill = by_name["4.2mm Carbide Drill"]["number"]
            assert n_endmill == 1, f"Expected <=4mm endmill at T1, got T{n_endmill}"
            assert n_ballnose == 20 and n_drill == 40, (n_ballnose, n_drill)
            expect(tool_table.locator("tr", has_text="3.175mm 2F Flat Endmill")).to_contain_text(f"T{n_endmill}")
            expect(tool_table.locator("tr", has_text="3mm 2F Ballnose")).to_contain_text(f"T{n_ballnose}")
            expect(tool_table.locator("tr", has_text="4.2mm Carbide Drill")).to_contain_text(f"T{n_drill}")

            # 2. #inspect (Setup sheets): create multi-op setup sheet with Crib tool picker and verify persistence across reload
            page.locator('nav a[href="#inspect"]').click()
            expect(page.get_by_role("heading", name="Inspect & ops")).to_be_visible()
            page.locator('[data-action="new-setup-sheet"]').click()
            page.locator("#sheet-name").fill("Motor Mount v2")
            page.locator("#sheet-material").fill("6061-T6")
            page.locator('[data-action="add-sheet-op"]').click()
            expect(page.locator("[data-sheet-op-row]")).to_have_count(2)
            page.get_by_role("button", name="Create setup sheet").click()
            expect(page.locator("main")).to_contain_text("Motor Mount v2")
            expect(page.locator("main")).to_contain_text("6061-T6")
            expect(page.locator("main")).to_contain_text("Op 2")

            page.reload()
            expect(page.locator("main")).to_contain_text("Motor Mount v2", timeout=8000)
            expect(page.locator("main")).to_contain_text("6061-T6")

            # Verify Op 2 "Probe G55 →" deep-link pre-selects G55 in Setup -> Locate & 3D Probe
            page.locator('a[href*="#setup?tab=probe&wcs=G55"]').first.click()
            expect(page.locator("#sp-probe-wcs")).to_have_value("G55", timeout=8000)

            # 3. #inspect (Metrology & FAI sub-tab): Agent-staged FAI plans + collapsible custom builder
            # Probe calibration lives exclusively on #tools (T999990 row), NOT on #inspect.
            staged_plan_res = page.request.post(
                f"{base}/metrology/fai/plans",
                data={
                    "id": "e2e-staged-fai",
                    "name": "E2E Part First Article",
                    "part_number": "E2E-001",
                    "source": "solidcraft",
                    "virtual_yield_pct": 99.4,
                    "features": [
                        {
                            "id": "bore-1",
                            "name": "Bearing Bore Ø20",
                            "kind": "bore_diameter",
                            "nominal_mm": 20.0,
                            "tolerance_plus_mm": 0.025,
                            "tolerance_minus_mm": 0.025,
                            "predicted_deviation_mm": 0.004,
                            "predicted_yield_pct": 99.6,
                            "probe_spec": {"routine": "bore_center", "wcs": "G54", "expected_diameter_mm": 20.0},
                        }
                    ],
                },
            )
            assert staged_plan_res.status == 200, f"POST /metrology/fai/plans failed: {staged_plan_res.status}"
            page.locator('nav a[href="#inspect"]').click()
            page.locator('[data-action="set-subtab"][data-tab="metrology"]').click()
            expect(page.locator("#probe-cal-form")).to_have_count(0)
            expect(page.locator("#stock-angle-form")).to_have_count(0)
            expect(page.locator("#gcode-rotate-form")).to_have_count(0)
            expect(page.locator("#surface-map-review-form")).to_have_count(0)
            expect(page.locator("#surface-warp-form")).to_have_count(0)
            expect(page.locator('.fai-plan-card[data-fai-plan-id="e2e-staged-fai"]')).to_be_visible()
            expect(page.locator('.fai-plan-card[data-fai-plan-id="e2e-staged-fai"]')).to_contain_text("Virtual FAI 99.4%")
            expect(page.locator("#fai-run-form")).to_have_count(0)
            page.locator('[data-action="new-fai-plan"]').click()
            expect(page.locator("#fai-visual-builder")).to_be_visible()
            expect(page.locator("#fai-run-form")).to_be_visible()
            expect(page.locator("#fai-name")).not_to_have_value("Motor Mount First Article")
            page.locator('[data-action="cancel-fai-plan"]').first.click()
            expect(page.locator("#fai-run-form")).to_have_count(0)

            # Verify 3D Probe Calibration opens directly from T999990 row on #tools
            page.locator('nav a[href="#tools"]').click()
            page.locator('[data-action="toggle-probe-cal"]').first.click()
            expect(page.locator("#probe-cal-form")).to_be_visible()
            page.locator('[data-action="close-probe-cal"]').click()
            expect(page.locator("#probe-cal-form")).to_have_count(0)

            # Verify canonical Host-Side XY Rotation (1.5° with G1 + G17 G2 arc) in #prepare -> Transform
            page.locator('nav a[href="#prepare"]').click()
            page.locator("#ws-cutsim-panel").wait_for(timeout=8000)
            rot_nc = (
                "G21 G90 G17 G54\n"
                "G0 X10 Y0 Z5\n"
                "G1 Z-1 F300\n"
                "G1 X50 Y0 F800\n"
                "G2 X50 Y20 I0 J10 F500\n"
                "G0 Z5\n"
                "M30\n"
            ).encode("utf-8")
            page.locator("#ws-cutsim-file").set_input_files(
                {"name": "rot-test.nc", "mimeType": "text/plain", "buffer": rot_nc}
            )
            page.locator('button[data-sim-tab="transform"]').click()
            page.locator("#ws-xfm-rotate-on").check()
            page.locator("#ws-xfm-rotate-angle").fill("1.5")
            page.locator("#ws-xfm-apply").click()
            expect(page.locator("#ws-xfm-summary")).to_contain_text("Rotate XY:", timeout=8000)
            expect(page.locator("#ws-xfm-summary")).to_contain_text("1 arcs rotated")
            expect(page.locator("#ws-cutsim-prog-meta")).to_contain_text("Rotated +1.500°")

            assert_clean(page_errors, bad_responses, "metrology_tools_sheets")
            page.close()
    finally:
        browser.close()


# ---------------------------------------------------------------------------
# Scenario 6: agent_pendant
# ---------------------------------------------------------------------------
def scenario_agent_pendant(pw) -> None:
    browser = launch_browser(pw)
    try:
        with run_daemon() as (base, _proc, _tmp):
            page = browser.new_page(viewport={"width": 1440, "height": 1100})
            page_errors, bad_responses = attach_error_collectors(page)

            page.goto(base)
            expect(page.locator("#connection-label")).to_have_text("Simulator connected")
            expect(page.locator("#autonomy-pill")).to_contain_text("Propose")

            # 1. MCP initialize + live jog proposal -> SSE badge -> Approve & execute
            init_resp = mcp_call(
                base,
                "initialize",
                {"protocolVersion": "2025-03-26", "capabilities": {}, "clientInfo": {"name": "e2e", "version": "1"}},
                req_id=1,
            )
            assert init_resp["result"]["serverInfo"]["name"] == "cncdeck", init_resp

            jog1 = mcp_call(
                base,
                "tools/call",
                {"name": "manual_jog", "arguments": {"axis": "X", "distance_mm": 2.5}},
                req_id=2,
            )
            jog1_body = json.loads(jog1["result"]["content"][0]["text"])
            assert jog1_body["status"] == "approval_required", jog1_body

            expect(page.locator("#approval-badge")).to_be_visible(timeout=8000)
            expect(page.locator("#approval-badge")).to_have_text("1")

            page.locator('nav a[href="#agent"]').click()
            expect(page.get_by_role("heading", name="Agent & approvals")).to_be_visible()
            page.locator('[data-action="approve-proposal"]').first.click()
            expect(page.locator("#notice")).to_contain_text("Proposal approved and dispatched.")
            expect(page.locator("#approval-badge")).to_be_hidden(timeout=8000)

            # 2. Second MCP jog -> Reject -> badge clears
            jog2 = mcp_call(
                base,
                "tools/call",
                {"name": "manual_jog", "arguments": {"axis": "Y", "distance_mm": 1.5}},
                req_id=3,
            )
            jog2_body = json.loads(jog2["result"]["content"][0]["text"])
            assert jog2_body["status"] == "approval_required", jog2_body

            expect(page.locator("#approval-badge")).to_be_visible(timeout=8000)
            expect(page.locator("#approval-badge")).to_have_text("1")
            page.locator('[data-action="reject-proposal"]').first.click()
            expect(page.locator("#approval-badge")).to_be_hidden(timeout=8000)

            # 3. Switch autonomy to autonomous -> save policy -> MCP manual_home executes directly
            page.locator('input[name="level"][value="autonomous"]').check()
            page.locator('#autonomy-form button[type="submit"]').click()
            expect(page.locator("#autonomy-pill")).to_contain_text("Autonomous")

            home_resp = mcp_call(base, "tools/call", {"name": "manual_home", "arguments": {}}, req_id=4)
            home_body = json.loads(home_resp["result"]["content"][0]["text"])
            assert home_body.get("status") != "approval_required", home_body

            # 3b. Verify Agent Activity pill, canonical activity panel, and Follow mode + auto-yield
            expect(page.locator("#agent-activity-btn")).to_be_visible(timeout=8000)
            expect(page.locator("#agent-activity-panel")).to_contain_text("Homing machine axes")
            page.locator("#agent-activity-btn").click()
            expect(page.locator("#agent-activity-drawer")).to_be_visible()
            expect(page.locator("#agent-activity-drawer")).to_contain_text("Homing machine axes")
            page.locator("#agent-activity-drawer-close").click()

            # Arm Follow mode on #agent, trigger a physical MCP tool targeting #pendant -> Follow switches tab!
            follow_btn = page.locator("#agent-follow-btn")
            follow_btn.click()
            expect(follow_btn).to_have_attribute("aria-pressed", "true")
            expect(follow_btn).to_have_text("Following")
            mcp_call(base, "tools/call", {"name": "manual_home", "arguments": {}}, req_id=5)
            expect(page.locator("#pendant-cockpit")).to_be_visible(timeout=8000)

            # Manual nav click must auto-pause Follow so the UI never fights the operator
            page.locator('nav a[href="#agent"]').click()
            expect(page.locator("#autonomy-form")).to_be_visible()
            expect(follow_btn).to_have_text("Follow paused")
            # Resume then turn off cleanly
            follow_btn.click()
            expect(follow_btn).to_have_text("Following")
            follow_btn.click()
            expect(follow_btn).to_have_text("Follow")

            # 4. #pendant: step pills, touch jog, feed override, EXT vacuum, mock Gamepad deadman + B halt
            page.locator('nav a[href="#pendant"]').click()
            expect(page.locator("#pendant-cockpit")).to_be_visible()

            # Select 5 mm step pill
            page.locator('label.pendant-step-pill', has_text="5 mm").click()
            expect(page.locator('input[name="jog-step"][value="5"]')).to_be_checked()

            # Touch jog X+ (verify exact /machining/manual/jog dispatch; tolerate 403 in simulator capability)
            x_before = float(page.locator('.pendant-axis-mach [data-axis="0"]').inner_text())
            with page.expect_response(lambda r: r.url.endswith("/machining/manual/jog")) as jog_resp_info:
                page.locator('[data-action="manual-jog"][data-jog-axis="X"][data-direction="-1"]').click()
            jog_resp = jog_resp_info.value
            jog_payload = jog_resp.request.post_data_json
            assert jog_payload == {"confirmed": True, "axis": "X", "distance_mm": -5}, f"Unexpected jog payload: {jog_payload}"
            assert jog_resp.status in (200, 202), f"Unexpected jog HTTP status: {jog_resp.status} ({jog_resp.text()})"
            page.wait_for_function(
                "(prev) => Math.abs(Number(document.querySelector('.pendant-axis-mach [data-axis=\"0\"]')?.textContent) - prev) > 0.5",
                arg=x_before,
                timeout=8000,
            )

            # Feed override 125%
            page.locator('#pendant-cockpit [data-action="set-feed-override"][data-percent="125"]').click()
            expect(page.locator("#override-feed-live")).to_have_text("125%")

            # EXT vacuum toggle ON then OFF
            vac_btn = page.locator('#pendant-cockpit [data-action="toggle-vacuum-ext"]')
            vac_btn.click()
            expect(page.locator(".pendant-ext-panel")).to_contain_text("ON", timeout=6000)
            vac_btn.click()
            expect(page.locator(".pendant-ext-panel")).to_contain_text("OFF", timeout=6000)

            # Inject mock navigator.getGamepads -> verify Connected, L1 deadman + stick jog, B instant halt
            page.evaluate(
                """() => {
                    const makeButtons = () => Array.from({ length: 16 }, () => ({ pressed: false, value: 0 }));
                    window.__mockPad = {
                        id: 'CNCdeck Virtual Gamepad (Standard)',
                        index: 0,
                        connected: true,
                        buttons: makeButtons(),
                        axes: [0, 0, 0, 0],
                    };
                    navigator.getGamepads = () => [window.__mockPad];
                }"""
            )
            expect(page.locator("#pendant-gamepad-badge")).to_have_text("Connected", timeout=5000)

            # 1. Step zone: L1 deadman (button 4) + light left tilt (axes[0] = -0.4 held past 110 ms settle) -> discrete step Jog X-
            with page.expect_response(lambda r: r.url.endswith("/machining/manual/jog")) as pad_jog_info:
                page.evaluate(
                    """() => {
                        window.__mockPad.buttons[4].pressed = true;
                        window.__mockPad.axes[0] = -0.4;
                    }"""
                )
            assert pad_jog_info.value.request.post_data_json == {"confirmed": True, "axis": "X", "distance_mm": -5}
            assert pad_jog_info.value.status in (200, 202), f"Unexpected gamepad jog HTTP status: {pad_jog_info.value.status}"
            expect(page.locator("#pendant-deadman-pill")).to_contain_text("ENGAGED", timeout=5000)
            expect(page.locator("#pendant-gamepad-mode")).to_contain_text("Step", timeout=5000)

            # Return to center and wait for discrete step op to complete, then simulate realistic
            # physical thumb sweep 0 -> -0.35 (35 ms) -> -0.72 -> must enter continuous WITHOUT firing a step!
            page.evaluate("() => { window.__mockPad.axes[0] = 0; }")
            page.wait_for_timeout(350)

            cont_speeds = []
            accidental_steps = []
            def _capture_stream(req):
                if req.url.endswith("/machining/manual/jog/stream") and req.method == "POST":
                    try:
                        cont_speeds.append(abs(float(req.post_data_json.get("vx_mm_min", 0))))
                    except Exception:
                        pass
                elif req.url.endswith("/machining/manual/jog") and req.method == "POST":
                    accidental_steps.append(req.post_data_json)
            page.on("request", _capture_stream)

            # Realistic thumb sweep through step zone (-0.35 for 35 ms) into continuous (-0.72)
            with page.expect_response(lambda r: r.url.endswith("/machining/manual/jog/stream")) as low_cont:
                page.evaluate("() => { window.__mockPad.axes[0] = -0.35; }")
                page.wait_for_timeout(35)
                page.evaluate("() => { window.__mockPad.axes[0] = -0.72; }")
            assert low_cont.value.status == 200, f"Unexpected low continuous jog status: {low_cont.value.status}"
            assert not accidental_steps, f"Fast sweep through step zone fired accidental step jog: {accidental_steps}"
            expect(page.locator("#pendant-gamepad-mode")).to_contain_text("Continuous XY", timeout=5000)
            low_vx = abs(float(low_cont.value.request.post_data_json["vx_mm_min"]))

            # Ramp stick further (-0.96) -> markedly faster speed
            page.wait_for_timeout(120)
            with page.expect_response(lambda r: r.url.endswith("/machining/manual/jog/stream")) as high_cont:
                page.evaluate("() => { window.__mockPad.axes[0] = -0.96; }")
            assert high_cont.value.status == 200, f"Unexpected high continuous jog status: {high_cont.value.status}"
            page.wait_for_timeout(180)
            max_vx = max(cont_speeds) if cont_speeds else abs(float(high_cont.value.request.post_data_json["vx_mm_min"]))
            assert max_vx > low_vx * 2.0, f"Expected stick deflection to ramp speed: low={low_vx}, max={max_vx}"
            page.remove_listener("request", _capture_stream)

            # Ease stick below exit threshold (0.3, inside step zone) -> clean /jog/stop without accidental step
            with page.expect_response(lambda r: r.url.endswith("/machining/manual/jog/stop")) as stop_info:
                page.evaluate("() => { window.__mockPad.axes[0] = -0.3; }")
            assert stop_info.value.status == 200, f"Unexpected continuous jog stop status: {stop_info.value.status}"

            # Release deadman & stick, press B (button 1) -> instant HALT
            with page.expect_response(lambda r: r.url.endswith("/control/halt")) as halt_info:
                page.evaluate(
                    """() => {
                        window.__mockPad.buttons[4].pressed = false;
                        window.__mockPad.axes[0] = 0;
                        window.__mockPad.buttons[1].pressed = true;
                    }"""
                )
            assert halt_info.value.status == 200, f"Expected /control/halt 200, got {halt_info.value.status}"
            expect(page.locator("#pendant-gamepad-last")).to_contain_text("HALT sent", timeout=5000)
            bad_responses[:] = [b for b in bad_responses if not b.endswith("/machining/manual/jog")]

            # Release B button so no lingering state
            page.evaluate("() => { window.__mockPad.buttons[1].pressed = false; }")

            assert_clean(page_errors, bad_responses, "agent_pendant")
            page.close()
    finally:
        browser.close()


# ---------------------------------------------------------------------------
# Scenario 7: e2e_job_journey
# ---------------------------------------------------------------------------
def scenario_e2e_job_journey(pw) -> None:
    """Full end-to-end CNC job workflow across all job-sequenced tabs."""
    browser = launch_browser(pw)
    try:
        with run_daemon() as (base, _proc, _tmp):
            page = browser.new_page(viewport={"width": 1440, "height": 1000})
            page_errors, bad_responses = attach_error_collectors(page)

            # 0. Save simulator configuration backup & profile (matches shop commissioning prerequisite)
            cfg = page.request.post(f"{base}/configuration").json()
            assert page.request.post(f"{base}/profile", data={"configuration_id": cfg["id"]}).status == 200

            # 1. Default landing view is Control & pendant (#pendant) right at top of nav
            page.goto(base)
            expect(page).to_have_title("CNCdeck · Control & pendant")
            expect(page.locator("#pendant-cockpit")).to_be_visible()
            expect(page.locator("nav a").first).to_have_attribute("href", "#pendant")

            # Verify FEED HOLD sends real /control/hold (!) and RESUME MOTION sends /control/resume (~)
            with page.expect_response(lambda r: r.url.endswith("/control/hold") and r.request.method == "POST") as hold_info:
                page.locator('[data-action="pendant-hold"]').click()
            assert hold_info.value.status == 200
            with page.expect_response(lambda r: r.url.endswith("/control/resume") and r.request.method == "POST") as resume_info:
                page.locator('[data-action="pendant-resume"]').click()
            assert resume_info.value.status == 200
            expect(page.locator("#state-badge")).to_have_text("Idle", timeout=8000)

            # 2. Tool Library: dry-run preview -> confirm import -> search filter -> hydrates Change Tool dialog
            page.locator('nav a[href="#tools"]').click()
            expect(page.get_by_role("heading", name="Tool library (Crib)")).to_be_visible()
            page.locator("#tool-import-panel > summary").click()
            csv_tools = (
                "number,name,kind,diameter_mm,flute_length_mm,stickout_mm,flutes,holder_diameter_mm,holder_length_mm,material\n"
                "11,Speed Tiger 1/4 1F ZrN,endmill,6.35,19.05,29.8,1,16,30,carbide\n"
                "32,Monster 1/8 90 Chamfer,chamfer,3.175,6,20,2,16,30,carbide\n"
            ).encode("utf-8")
            page.locator("#tl-import-file").set_input_files(
                {"name": "journey-tools.csv", "mimeType": "text/csv", "buffer": csv_tools}
            )
            page.locator('[data-action="preview-import-tool-library"]').click()
            expect(page.locator("#tl-import-result")).to_contain_text("Dry-run preview: 2 tools parsed", timeout=8000)
            page.locator('#tl-import-result [data-action="import-tool-library"]').click()
            expect(page.locator("#tl-import-result")).to_contain_text("Imported 2 tools", timeout=8000)

            page.locator("#tl-search").fill("Speed Tiger")
            expect(page.locator(".tool-library-panel table")).to_contain_text("T11")
            expect(page.locator(".tool-library-panel table")).not_to_contain_text("Monster")
            page.locator("#tl-search").fill("")

            # Verify Change Tool dialog on Control & pendant is hydrated with Tool Library names
            page.locator('nav a[href="#pendant"]').click()
            expect(page.locator("#pendant-cockpit")).to_be_visible()
            page.locator('#pendant-cockpit [data-action="select-machine-tool"]').click()
            expect(page.locator("#machine-tool-dialog")).to_be_visible()
            opts_text = page.locator("#machine-tool-choice").inner_text()
            assert "Speed Tiger 1/4 1F ZrN" in opts_text, f"Tool Library not hydrated in dialog: {opts_text}"
            page.locator("#machine-tool-cancel").click()

            # 3. Setup & Stock -> Locate & 3D Probe: Quick Jog + SVG diagram + Z Surface Probe + 2x2 Z Height Heatmap + 3D Relief
            page.locator('nav a[href="#setup"]').click()
            page.locator(".ws-canvas canvas").wait_for()
            page.locator('button[data-ws-panel="probe"]').click()
            expect(page.locator("#sp-probe-form")).to_be_visible()
            expect(page.locator(".sp-diagram-slot svg").first).to_be_visible()

            # Toggle inline Quick Jog drawer inside #setup and Home XYZ
            page.locator('[data-sp-action="toggle-jog"]').click()
            expect(page.locator(".sp-jog-drawer")).to_be_visible()
            page.locator('.sp-jog-drawer [data-action="manual-home"]').click()
            expect(page.locator("#state-badge")).to_have_text("Idle", timeout=8000)
            page.wait_for_timeout(400)
            # Set nominal G54 XY inside Carvera travel limits (POST /commands intentionally drops and reconnects TCP)
            r1 = page.request.post(f"{base}/commands", data={"command": "G10 L2 P1 X-180 Y-120 Z-55"})
            assert r1.status == 200, f"G10 failed: {r1.status} {r1.text()}"
            deadline = time.time() + 5.0
            while time.time() < deadline:
                st = page.request.get(f"{base}/status").json()
                if st.get("connected") and not st.get("stale") and (st.get("report") or {}).get("state") == "Idle":
                    break
                page.wait_for_timeout(50)

            # Load 3D Touch Probe (T999990) right inside #setup so probing safety check passes
            page.locator('[data-sp-action="load-probe"]').click()
            confirm_probe_btn = page.locator('[data-sp-action="confirm-probe"]')
            confirm_probe_btn.wait_for(timeout=8000)
            confirm_probe_btn.click()
            expect(page.locator("#ws-probe-mount")).to_contain_text("3D Probe ready", timeout=10000)

            # Jog into work area via Quick Jog inside #setup so Z clearance stays below Z=0 soft limit
            page.locator('[data-sp-step="5"]').click()
            for axis_cmd in ("Z:-1", "Z:-1", "X:-1", "Y:-1"):
                page.locator(f'[data-sp-jog="{axis_cmd}"]').click()
                page.wait_for_timeout(350)

            # Verify default routine is XYZ corner (Z + X + Y), then run direct 1-click Z height probe on G54
            expect(page.locator("#sp-probe-routine")).to_have_value("xy_corner")
            page.locator("#sp-probe-routine").select_option("z_surface")
            expect(page.locator("#sp-probe-submit")).to_have_text("Probe Z height")
            page.locator("#sp-probe-submit").click()
            expect(page.locator("#ws-probe-mount")).to_contain_text("Probe run · completed", timeout=15000)

            # Run direct 1-click 2x2 Z Surface Map right inside #setup and inspect the interactive SVG heatmap
            page.locator("#sp-surf-ox").fill("5")
            page.locator("#sp-surf-oy").fill("5")
            page.locator("#sp-surf-w").fill("30")
            page.locator("#sp-surf-h").fill("30")
            page.locator("#sp-surf-nx").fill("2")
            page.locator("#sp-surf-ny").fill("2")
            page.locator("#sp-surface-submit").click()
            expect(page.locator("#ws-probe-mount .metro-heatmap-svg")).to_be_visible(timeout=20000)
            cells = page.locator("#ws-probe-mount [data-hm-cell]")
            assert cells.count() == 4, f"Expected 4 heatmap cells for 2x2 grid, got {cells.count()}"
            cells.first.click()
            expect(page.locator("#ws-probe-mount [data-heatmap-readout]")).to_contain_text("Pt (1, 1)")

            # Toggle 3D relief scale 10x and hand off Z-Warp to Prepare & Simulate
            page.locator('[data-sp-relief="10"]').click()
            page.locator('[data-sp-action="carry-surface-map"]').click()

            # 4. Prepare & Simulate: zero-copy-paste load -> Crib tool resolution -> Transform stack -> 3D Sim -> Queue Job on Mill
            expect(page.locator("#ws-cutsim-panel")).to_be_visible(timeout=10000)
            expect(page.locator('button[data-sim-tab="transform"]')).to_have_attribute("aria-selected", "true", timeout=8000)
            expect(page.locator("#ws-xfm-warp-on")).to_be_checked()

            prog_nc = (
                "G21 G90 G17 G54\n"
                "T11 M6\n"
                "M3 S14000\n"
                "G0 Z10\n"
                "G0 X10 Y10\n"
                "G1 Z-1.0 F150\n"
                "G1 X40 Y10 F450\n"
                "G1 X40 Y30 F450\n"
                "G0 Z10\n"
                "M5\n"
                "M30\n"
            ).encode("utf-8")
            page.locator("#ws-cutsim-file").set_input_files(
                {"name": "bracket-op1.nc", "mimeType": "text/plain", "buffer": prog_nc}
            )
            expect(page.locator("#ws-cutsim-tools-resolved")).to_contain_text("Speed Tiger 1/4 1F ZrN")

            page.locator("#ws-xfm-apply").click()
            expect(page.locator("#ws-xfm-summary")).to_contain_text("Z-Warp:", timeout=12000)
            expect(page.locator("#ws-cockpit-hud")).to_be_visible(timeout=12000)
            expect(page.locator("#ws-cutsim-prog-meta")).to_contain_text("Z-Warped")

            # One-click Queue Job on Mill -> lands cleanly on #run with the prepared job
            page.locator("#ws-cutsim-queue-job").click()
            expect(page).to_have_title("CNCdeck · Run & monitor", timeout=8000)
            expect(page.locator(".jobs-programs table")).to_contain_text("bracket-op1-prep.nc", timeout=8000)

            assert_clean(page_errors, bad_responses, "e2e_job_journey")
            page.close()
    finally:
        browser.close()


SCENARIOS = {
    "auth": scenario_auth,
    "workspace_fixtures": scenario_workspace_fixtures,
    "simulate_cockpit": scenario_simulate_cockpit,
    "machine_chatter_vision": scenario_machine_chatter_vision,
    "metrology_tools_sheets": scenario_metrology_tools_sheets,
    "agent_pendant": scenario_agent_pendant,
    "e2e_job_journey": scenario_e2e_job_journey,
}


def main() -> int:
    parser = argparse.ArgumentParser(description="CNCdeck unified offline Playwright E2E suite")
    parser.add_argument(
        "--only",
        action="append",
        help="Run only the named scenario(s); can be repeated or comma-separated.",
    )
    parser.add_argument(
        "--list",
        action="store_true",
        help="List available E2E scenario names and exit.",
    )
    args = parser.parse_args()

    if args.list:
        for name in SCENARIOS:
            print(name)
        return 0

    selected: list[str]
    if args.only:
        selected = []
        for item in args.only:
            for part in item.split(","):
                part = part.strip()
                if not part:
                    continue
                if part not in SCENARIOS:
                    parser.error(f"Unknown scenario {part!r}. Valid choices: {', '.join(SCENARIOS)}")
                if part not in selected:
                    selected.append(part)
    else:
        selected = list(SCENARIOS.keys())

    ensure_binary()
    browser_exe = resolve_browser_executable()
    print(f"CNCdeck E2E suite · {len(selected)} scenario(s) · browser: {browser_exe or 'Playwright Chromium'}")

    overall_start = time.monotonic()
    with sync_playwright() as pw:
        for name in selected:
            t0 = time.monotonic()
            print(f"  -> {name} ...", flush=True)
            SCENARIOS[name](pw)
            dt = time.monotonic() - t0
            print(f"  PASS {name} ({dt:.2f}s)", flush=True)

    total = time.monotonic() - overall_start
    print(f"ALL {len(selected)} E2E SCENARIO(S) PASSED ({total:.2f}s)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
