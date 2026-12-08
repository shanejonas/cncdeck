#!/usr/bin/env python3
"""Playwright E2E smoke test for CNCdeck Wave C+D moonshot & CamCraft features."""
import contextlib
import http.server
import os
import socket
import struct
import subprocess
import sys
import tempfile
import threading
import time
import urllib.request
import zlib
from pathlib import Path
from playwright.sync_api import expect, sync_playwright

ROOT = Path(__file__).resolve().parent.parent


def free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def make_tiny_png(width=64, height=48) -> bytes:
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


def wait_ready(base: str) -> None:
    deadline = time.time() + 15
    while time.time() < deadline:
        try:
            with urllib.request.urlopen(f"{base}/status", timeout=1) as resp:
                if resp.status == 200:
                    return
        except Exception:
            time.sleep(0.1)
    raise RuntimeError("daemon did not become ready")


@contextlib.contextmanager
def daemon(camera_url: str):
    binary = ROOT / "bin" / "cncdeck"
    if not binary.exists():
        subprocess.run(
            ["go", "build", "-o", str(binary), "./cmd/cncdeck"],
            cwd=ROOT,
            check=True,
        )
    with tempfile.TemporaryDirectory(prefix="cncdeck-moonshot-smoke-") as tmp:
        port = free_port()
        base = f"http://127.0.0.1:{port}"
        proc = subprocess.Popen(
            [
                str(binary),
                "serve",
                "--listen",
                f"127.0.0.1:{port}",
                "--db",
                str(Path(tmp) / "state.db"),
                "--camera-url",
                camera_url,
            ],
            cwd=ROOT,
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            text=True,
        )
        try:
            wait_ready(base)
            yield base, proc
        finally:
            proc.terminate()
            try:
                proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                proc.kill()


def main():
    with fake_camera_server() as cam_url, daemon(cam_url) as (base, _proc):
        with sync_playwright() as pw:
            options = {
                "args": [
                    "--use-fake-device-for-media-stream",
                    "--use-fake-ui-for-media-stream",
                ],
            }
            executable = os.environ.get("CNCDECK_TEST_BROWSER")
            if executable:
                options["executable_path"] = executable
            browser = pw.chromium.launch(**options)
            context = browser.new_context(
                viewport={"width": 1280, "height": 720},
                permissions=["microphone"],
            )
            page = context.new_page()
            page_errors = []
            bad_responses = []
            expected_empty_404 = {"/profile", "/metrology/probe-calibration"}
            page.on("pageerror", lambda err: page_errors.append(str(err)))
            page.on(
                "response",
                lambda r: bad_responses.append(f"{r.status} {r.url}")
                if r.status >= 400 and not any(r.url.endswith(p) for p in expected_empty_404)
                else None,
            )

            page.goto(base)
            expect(page.locator("#connection-label")).to_have_text("Simulator connected")

            # 1. Acoustic Chatter FFT Monitor (real Live Microphone capture, zero debug controls)
            chatter_panel = page.locator("#machine-chatter-panel")
            chatter_panel.evaluate("el => { el.open = true; el.scrollIntoView({block:'center'}); }")
            assert page.locator("#chatter-btn-demo").count() == 0, "debug demo button should not be in production UI"
            assert page.locator("#chatter-inject-spike").count() == 0, "debug spike checkbox should not be in production UI"
            page.locator("#chatter-btn-mic").click()
            expect(page.locator("#chatter-status-text")).to_contain_text("microphone active", ignore_case=True, timeout=8000)
            page.wait_for_timeout(450)
            badge_text = page.locator("#chatter-index-badge").inner_text()
            assert badge_text.strip() != "", "chatter badge empty"

            # 2. Visual Checkpoints capture & filmstrip render
            vision_panel = page.locator("#machine-vision-panel")
            vision_panel.evaluate("el => { el.open = true; el.scrollIntoView({block:'center'}); }")
            page.locator("#vision-notes").fill("Pre-cut fixture check")
            page.locator("#vision-capture-btn").click()
            expect(page.locator("#vision-filmstrip img")).to_have_count(1, timeout=8000)

            # 3. Tool Library: create a T8 single-form threadmill
            page.locator('nav a[href="#tools"]').click()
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

            # 4. Dedicated Simulate & verify cockpit: ZERO vise-jaw steps, 3-tab Simulation Inspector, Force Trail, Inspector, OptiPath, Op2 Flip, CamCraft Export
            page.locator('nav a[href="#simulate"]').click()
            expect(page.locator("#ws-cutsim-showcase")).to_be_visible(timeout=8000)
            assert page.locator("#ws-steps").count() == 0, "vise-jaw steps should not appear on Simulate & verify"
            assert page.locator("#ws-vise-journeys").count() == 0, "vise-setup buttons should not appear on Simulate & verify"
            page.locator("#ws-cutsim-showcase").click()
            page.locator("#ws-cutsim-run").click()
            expect(page.locator("#ws-cockpit-hud")).to_be_visible(timeout=10000)

            # Switch to Force Trail mode and pick a move
            page.locator('#ws-cockpit-hud button[data-hud-mode="force"]').click()
            picked = page.evaluate("() => window.__cncdeckCockpit.selectMove(5)")
            assert picked, "selectMove(5) returned false"
            expect(page.locator("#ws-move-inspector")).to_be_visible()
            expect(page.locator("#ws-move-restart-btn")).to_be_visible()

            # Trigger OptiPath feed optimization from HUD -> automatically switches right inspector to OptiPath tab
            page.locator("#ws-hud-optimize").click()
            expect(page.locator(".ws-optipath-card")).to_be_visible(timeout=10000)
            expect(page.locator('button[data-sim-tab="optipath"]')).to_have_attribute("aria-selected", "true")

            # Switch to Op 2 Flip tab and run Op 2 Flip preview
            page.locator('button[data-sim-tab="op2"]').click()
            page.locator("#ws-op2-fill-facing").click()
            page.locator("#ws-op2-run").click()
            expect(page.locator(".ws-op2-card")).to_be_visible(timeout=10000)
            expect(page.locator(".ws-op2-card")).to_contain_text("Breakthrough Cells")

            # CamCraft Export popover
            page.locator("#ws-camcraft-btn").click()
            expect(page.locator("#ws-camcraft-popover")).to_be_visible(timeout=8000)
            expect(page.locator("#ws-camcraft-popover")).to_contain_text("machine.mch")
            expect(page.locator("#ws-camcraft-popover")).to_contain_text("tools.camtools")

            # 4b. Workspace mode separation: Vise & Stock Setup vs Workholding & Clamps (zero Cut Sim clutter)
            page.locator('nav a[href="#workspace"]').click()
            expect(page.locator("#ws-vise-inspector")).to_be_visible(timeout=8000)
            assert page.locator("#ws-cutsim-panel").count() == 0, "Cut simulation panel should live on #simulate, not #workspace"
            page.locator('button[data-ws-panel="workholding"]').click()
            expect(page.locator("#ws-workholding-panel")).to_be_visible()
            expect(page.locator("#ws-vise-inspector")).to_be_hidden()

            # 4c. Program inspection -> Simulate in 3D handoff
            page.locator('nav a[href="#program"]').click()
            page.locator("#program-text").fill("G21 G90 G17 G54\nM3 S12000\nG0 X10 Y10 Z5\nG1 Z-1.5 F150\nG1 X45 Y25 F400\nG0 Z5\nM5\nM30\n")
            page.locator('[data-action="simulate-program"]').click()
            expect(page.locator("#ws-cockpit-hud")).to_be_visible(timeout=10000)

            # 5. Metrology: Host-Side XY Rotation
            page.locator('nav a[href="#metrology"]').click()
            page.locator("#rotate-angle-deg").fill("1.5")
            page.locator("#rotate-program").fill("G90 G17\nG0 X10 Y0 Z5\nG1 Z-1 F300\nG1 X50 Y0 F800\nG0 Z5\nM30\n")
            page.locator('#gcode-rotate-form button[type="submit"]').click()
            expect(page.locator("main")).to_contain_text("X49.98", timeout=8000)

            assert not page_errors, f"page errors: {page_errors}"
            assert not bad_responses, f"unexpected HTTP errors: {bad_responses}"
            browser.close()
    print("moonshot_smoke_ok")


if __name__ == "__main__":
    main()
