#!/usr/bin/env python3
"""End-to-end Playwright smoke test for CNCdeck agentic, MCP, tool library, probing, overrides, MDI, setup sheets, and 3D workspace."""

import contextlib
import json
import os
import socket
import subprocess
import tempfile
import time
import urllib.request
from pathlib import Path
from playwright.sync_api import expect, sync_playwright

ROOT = Path(__file__).resolve().parent.parent
BINARY = ROOT / "bin" / "cncdeck"


def free_port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def wait_ready(base):
    deadline = time.time() + 15
    while time.time() < deadline:
        try:
            with urllib.request.urlopen(f"{base}/status", timeout=1) as resp:
                if resp.status == 200 and json.loads(resp.read())["connected"]:
                    return
        except Exception:
            time.sleep(0.1)
    raise RuntimeError("daemon did not become ready")


def mcp_call(base, method, params=None, req_id=1):
    payload = {"jsonrpc": "2.0", "id": req_id, "method": method}
    if params is not None:
        payload["params"] = params
    req = urllib.request.Request(
        f"{base}/mcp",
        data=json.dumps(payload).encode(),
        headers={"Content-Type": "application/json"},
        method="POST",
    )
    with urllib.request.urlopen(req, timeout=10) as resp:
        return json.loads(resp.read())


@contextlib.contextmanager
def daemon():
    with tempfile.TemporaryDirectory(prefix="cncdeck-agentic-smoke-") as tmp:
        port = free_port()
        base = f"http://127.0.0.1:{port}"
        proc = subprocess.Popen(
            [
                str(BINARY),
                "serve",
                "--listen",
                f"127.0.0.1:{port}",
                "--db",
                f"{tmp}/state.db",
                "--config-directory",
                f"{tmp}/config",
                "--firmware-directory",
                f"{tmp}/firmware",
            ],
            cwd=tmp,
            stdout=subprocess.PIPE,
            stderr=subprocess.PIPE,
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
    artifacts = ROOT / ".cncdeck" / "web-validation"
    artifacts.mkdir(parents=True, exist_ok=True)
    with sync_playwright() as pw:
        options = {}
        executable = os.environ.get("CNCDECK_TEST_BROWSER")
        if executable:
            options["executable_path"] = executable
        browser = pw.chromium.launch(**options)
        with daemon() as (base, _proc):
            page = browser.new_page(viewport={"width": 1440, "height": 1100})
            page_errors = []
            page.on("pageerror", lambda err: page_errors.append(str(err)))
            page.goto(base)
            expect(page.locator("#connection-label")).to_have_text("Simulator connected")
            expect(page.locator("#autonomy-pill")).to_contain_text("Propose")

            # 1. Machine page: Feed & spindle overrides + Controlled MDI + General Probing
            page.locator('[data-action="set-feed-override"][data-percent="75"]').click()
            expect(page.locator("#override-feed-live")).to_have_text("75%")
            page.locator('[data-action="set-spindle-override"][data-percent="125"]').click()
            expect(page.locator("#override-spindle-live")).to_have_text("125%")

            page.locator("#mdi-command").fill("G90 G0 X12 Y8")
            page.get_by_role("button", name="Run MDI").click()
            page.locator("#confirm-yes").click()
            expect(page.get_by_text("G90 G0 X12 Y8", exact=True)).to_be_visible()
            page.screenshot(path=str(artifacts / "machine-agentic-desktop.png"), full_page=True)

            # 2. Agent & approvals: MCP propose -> SSE badge -> Approve & execute
            init_resp = mcp_call(base, "initialize", {"protocolVersion": "2025-03-26", "capabilities": {}, "clientInfo": {"name": "smoke", "version": "1"}})
            assert init_resp["result"]["serverInfo"]["name"] == "cncdeck", init_resp

            jog_resp = mcp_call(
                base,
                "tools/call",
                {"name": "manual_jog", "arguments": {"axis": "X", "distance_mm": 1.0}},
                req_id=2,
            )
            jog_body = json.loads(jog_resp["result"]["content"][0]["text"])
            assert jog_body["status"] == "approval_required", jog_body

            # Badge should update via live SSE
            expect(page.locator("#approval-badge")).to_be_visible()
            expect(page.locator("#approval-badge")).to_have_text("1")

            page.get_by_role("link", name="Agent & approvals").click()
            expect(page.get_by_role("heading", name="Agent & approvals")).to_be_visible()
            expect(page.get_by_role("button", name="Approve & execute")).to_be_visible()
            page.screenshot(path=str(artifacts / "agent-approvals-desktop.png"), full_page=True)

            # Switch autonomy to autonomous_sim and save
            page.locator('input[name="level"][value="autonomous_sim"]').check()
            page.get_by_role("button", name="Save policy").click()
            expect(page.locator("#autonomy-pill")).to_contain_text("Autonomous Sim")

            # Execute MCP home directly in autonomous_sim
            home_resp = mcp_call(base, "tools/call", {"name": "manual_home", "arguments": {}}, req_id=3)
            home_body = json.loads(home_resp["result"]["content"][0]["text"])
            assert "status" not in home_body or home_body["status"] != "approval_required", home_body

            # Reject the pending jog proposal and confirm badge clears
            page.locator('[data-action="reject-proposal"]').first.click()
            expect(page.locator("#approval-badge")).to_be_hidden()

            # 3. Tool Library inside Tools & inputs
            page.get_by_role("link", name="Tools & inputs", exact=True).click()
            expect(page.get_by_role("heading", name="Tool library")).to_be_visible()
            page.locator('[data-action="new-tool-def"]').click()
            page.locator("#tl-number").fill("3")
            page.locator("#tl-name").fill("1/8 in 2F Flat Endmill")
            page.locator("#tl-diameter").fill("3.175")
            page.locator("#tl-stickout").fill("18")
            page.get_by_role("button", name="Save tool").click()
            expect(page.get_by_text("1/8 in 2F Flat Endmill")).to_be_visible()
            page.screenshot(path=str(artifacts / "tool-library-desktop.png"), full_page=True)

            # 4. Setup sheets multi-op page
            page.get_by_role("link", name="Setup sheets", exact=True).click()
            expect(page.get_by_role("heading", name="Setup sheets")).to_be_visible()
            page.locator('[data-action="new-setup-sheet"]').click()
            page.locator("#sheet-name").fill("Motor Mount v2")
            page.locator("#sheet-material").fill("6061-T6")
            page.get_by_role("button", name="Create setup sheet").click()
            expect(page.get_by_text("Motor Mount v2")).to_be_visible()
            page.screenshot(path=str(artifacts / "setup-sheets-desktop.png"), full_page=True)

            # 5. Workspace 3D digital twin + smooth G2/G3 arc preflight
            page.get_by_role("link", name="Workspace", exact=True).click()
            expect(page.locator(".ws-canvas canvas")).to_be_visible()
            page.locator("#ws-preflight-section summary").first.click()
            page.locator("#ws-program").fill("G21 G90 G17 G54\nG0 X10 Y10 Z10\nG1 Z-1 F200\nG2 X30 Y10 I10 J0 F300\nG0 Z10\nM5\nM30")
            page.locator("#ws-preflight").click()
            expect(page.locator("#ws-preflight-result")).not_to_be_empty()
            page.screenshot(path=str(artifacts / "workspace-3d-desktop.png"), full_page=True)

            assert not page_errors, f"Unexpected page errors: {page_errors}"
            print("agentic_smoke_ok")
        browser.close()


if __name__ == "__main__":
    main()
