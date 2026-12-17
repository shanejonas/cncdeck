#!/usr/bin/env python3
"""Deterministic UX Storyboard screenshot suite for CNCdeck.

Captures a comprehensive state-matrix filmstrip across desktop (1440x900) and
shop-tablet (1024x768) viewports against the embedded simulator so UI/UX
changes and adversarial critiques can be reviewed visually before hardware runs.

Usage:
  uv run --with playwright python3 tests/ux_storyboard.py --out /tmp/cncdeck-storyboard
"""
from __future__ import annotations

import argparse
import json
import os
import pathlib
import re
import select
import subprocess
import sys
import tempfile
import time

ROOT = pathlib.Path(__file__).resolve().parent.parent
BINARY = ROOT / "bin" / "cncdeck"


def detect_chrome() -> str | None:
    if os.environ.get("CNCDECK_TEST_BROWSER"):
        return os.environ["CNCDECK_TEST_BROWSER"]
    mac = pathlib.Path("/Applications/Google Chrome.app/Contents/MacOS/Google Chrome")
    return str(mac) if mac.is_file() else None


def capture_storyboard(out_dir: pathlib.Path) -> list[dict]:
    from playwright.sync_api import sync_playwright

    if not BINARY.is_file():
        raise FileNotFoundError(f"Missing {BINARY}; run `go build -o bin/cncdeck ./cmd/cncdeck` first")

    out_dir.mkdir(parents=True, exist_ok=True)
    frames: list[dict] = []

    with tempfile.TemporaryDirectory(prefix="cncdeck-storyboard-") as tmp:
        tmp_path = pathlib.Path(tmp)
        env = dict(os.environ)
        env.pop("CNCDECK_API_TOKEN", None)
        proc = subprocess.Popen(
            [
                str(BINARY), "serve",
                "--listen", "127.0.0.1:0",
                "--db", str(tmp_path / "state.db"),
                "--config-directory", str(tmp_path / "config"),
                "--firmware-directory", str(tmp_path / "firmware"),
                "--camera-url", "sim://",
            ],
            cwd=tmp,
            env=env,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.PIPE,
            text=True,
        )
        try:
            base = None
            output = ""
            deadline = time.time() + 15.0
            while time.time() < deadline:
                ready, _, _ = select.select([proc.stderr], [], [], 0.25)
                if ready:
                    line = proc.stderr.readline()
                    output += line
                    m = re.search(r"CNCdeck listening at http://(?:\[::\]|0\.0\.0\.0|127\.0\.0\.1):(\d+)", output)
                    if m:
                        base = f"http://127.0.0.1:{m.group(1)}"
                        break
            if not base:
                raise RuntimeError(f"Simulator startup failed: {output}")

            with sync_playwright() as pw:
                chrome = detect_chrome()
                launch_kwargs = {"headless": True}
                if chrome:
                    launch_kwargs["executable_path"] = chrome
                browser = pw.chromium.launch(**launch_kwargs)
                page = browser.new_page(viewport={"width": 1440, "height": 900})

                def snap(filename: str, title: str, viewport: str = "1440x900") -> None:
                    dest = out_dir / filename
                    page.screenshot(path=str(dest))
                    frames.append({"file": filename, "path": str(dest), "title": title, "viewport": viewport})

                # Seed profile and representative tool crib
                cfg = page.request.post(f"{base}/configuration").json()
                page.request.post(f"{base}/profile", data={"configuration_id": cfg["id"]})
                csv_tools = (
                    "number,name,kind,diameter_mm,flute_length_mm,stickout_mm,flutes,holder_diameter_mm,holder_length_mm,material\n"
                    "1,1/8 1F Spiral O Aluminum,endmill,3.175,12,20,1,16,30,carbide\n"
                    "10,1/4 3F SPE-X Aluminum,endmill,6.35,19.05,34.5,3,16,30,carbide\n"
                    "11,1/4 1F ZrN Aluminum,endmill,6.35,19.05,29.8,1,16,30,carbide\n"
                    "20,1/8 2F Ball Nose,ballnose,3.175,12,22,2,16,30,carbide\n"
                    "32,1/8 2F 90 Chamfer,chamfer,3.175,6,20,2,16,30,carbide\n"
                    "50,M3 Single-Form Threadmill,threadmill,2.4,9,18,1,16,30,carbide\n"
                ).encode("utf-8")
                page.request.post(
                    f"{base}/tool-library/import?filename=crib.csv&mode=merge&numbering=preserve&dry_run=false",
                    headers={"X-CNCdeck-Raw-Import": "1", "Content-Type": "application/octet-stream"},
                    data=csv_tools,
                )

                # 1. Control & pendant (desktop)
                page.goto(f"{base}/#pendant", wait_until="domcontentloaded")
                page.wait_for_selector("#pendant-cockpit")
                page.wait_for_timeout(450)
                snap("01-pendant-idle-1440.png", "Control & pendant (default top tab)")

                # 2. Setup & stock -> Vise & Stock
                page.goto(f"{base}/#setup", wait_until="domcontentloaded")
                page.wait_for_selector(".ws-canvas canvas")
                page.wait_for_timeout(400)
                snap("02-setup-vise-1440.png", "Setup & stock · Vise & Stock")

                # 3. Setup & stock -> Locate & 3D Probe (with live 3D grid preview incl. red out-of-bounds warning)
                page.locator('button[data-ws-panel="probe"]').click()
                page.wait_for_selector("#sp-surface-form")
                page.locator('[data-sp-action="toggle-jog"]').click()
                page.locator('.sp-jog-drawer [data-action="manual-home"]').click()
                page.wait_for_function("() => document.querySelector('#state-badge')?.textContent?.trim() === 'Idle'", timeout=8000)
                page.wait_for_timeout(350)
                page.request.post(f"{base}/commands", data={"command": "G10 L2 P1 X-180 Y-120 Z-55"})
                deadline = time.time() + 5.0
                while time.time() < deadline:
                    st = page.request.get(f"{base}/status").json()
                    if st.get("connected") and not st.get("stale") and (st.get("report") or {}).get("state") == "Idle":
                        break
                    page.wait_for_timeout(50)
                page.locator('[data-sp-action="load-probe"]').click()
                page.locator('[data-sp-action="confirm-probe"]').wait_for(timeout=8000)
                page.locator('[data-sp-action="confirm-probe"]').click()
                page.wait_for_function("() => document.querySelector('#ws-probe-mount')?.textContent?.includes('3D Probe ready')", timeout=10000)
                page.locator('[data-sp-step="5"]').click()
                for axis_cmd in ("Z:-1", "Z:-1", "X:-1", "Y:-1"):
                    page.locator(f'[data-sp-jog="{axis_cmd}"]').click()
                    page.wait_for_timeout(250)
                page.locator('[data-sp-action="toggle-jog"]').click()
                # Set an intentionally oversized grid width to showcase red off-stock preview dots
                page.locator("#sp-surf-w").fill("140")
                page.locator("#sp-surf-h").fill("65")
                page.wait_for_timeout(350)
                snap("03-setup-probe-grid-1440.png", "Setup & stock · Locate & 3D Probe + 3D Grid Preview")

                # 4. Run 1-click Z height probe + 3x3 Z surface map -> 2D heatmap + 10x 3D relief
                page.locator("#sp-probe-routine").select_option("z_surface")
                page.locator("#sp-probe-submit").click()
                page.wait_for_function("() => document.querySelector('#ws-probe-mount')?.textContent?.includes('Probe run · completed')", timeout=15000)
                page.locator("#sp-surf-ox").fill("5")
                page.locator("#sp-surf-oy").fill("5")
                page.locator("#sp-surf-w").fill("60")
                page.locator("#sp-surf-h").fill("45")
                page.locator("#sp-surf-nx").fill("3")
                page.locator("#sp-surf-ny").fill("3")
                page.locator("#sp-surface-submit").click()
                page.locator("#ws-probe-mount .metro-heatmap-svg").wait_for(timeout=20000)
                page.locator('[data-sp-relief="10"]').click()
                page.locator("#ws-probe-mount [data-hm-cell]").nth(4).click()
                page.locator("#ws-probe-mount .metro-heatmap-svg").scroll_into_view_if_needed()
                page.wait_for_timeout(450)
                snap("04-setup-heatmap-3d-1440.png", "Setup & stock · 2D Z Height Heatmap + 10× 3D Stock Scale")

                # 5. Prepare & simulate
                page.goto(f"{base}/#prepare", wait_until="domcontentloaded")
                page.wait_for_selector("#ws-cutsim-run")
                nc_fixture = ROOT / "testdata" / "e2e_parts" / "smw_workstop" / "op1_g54.nc"
                stl_fixture = ROOT / "testdata" / "e2e_parts" / "smw_workstop" / "smw_workstop.stl"
                page.locator("#ws-cutsim-file").set_input_files([str(nc_fixture), str(stl_fixture)])
                page.locator("#ws-cutsim-cad-status").wait_for(timeout=10000)
                page.locator("#ws-cutsim-run").click()
                page.locator("#ws-cockpit-hud").wait_for(timeout=12000)
                page.wait_for_timeout(450)
                snap("05-prepare-sim-1440.png", "Prepare & simulate · Active Program Bar + 3D Cut Sim")

                # 6. Run & monitor — load T1 (swapping out 3D probe), run multi-tool M6 T1->T11 job -> tool_change_wait for T11
                c_op = page.request.post(f"{base}/machining/cutter", data={"tool": 1, "confirmed": True}).json()
                c_op_id = c_op.get("id")
                deadline_t1 = time.time() + 10.0
                while time.time() < deadline_t1:
                    st_t1 = page.request.get(f"{base}/status").json()
                    if (st_t1.get("report") or {}).get("state") == "Tool":
                        page.request.post(f"{base}/machining/cutter/continue", data={"confirmed": True})
                        break
                    time.sleep(0.15)
                deadline_idle = time.time() + 12.0
                while time.time() < deadline_idle:
                    st_idle = page.request.get(f"{base}/status").json()
                    rep_idle = st_idle.get("report") or {}
                    op_done = True
                    if c_op_id:
                        op_rec = page.request.get(f"{base}/operations/{c_op_id}").json()
                        op_done = op_rec.get("state") in ("completed", "failed")
                    if op_done and rep_idle.get("state") == "Idle" and (rep_idle.get("tool") or [None])[0] == 1:
                        break
                    time.sleep(0.15)

                mt_prog = (
                    "G21 G90 G54 G17\n"
                    "M6 T1\nM3 S12000\nG0 Z10\nG0 X10 Y10\nG1 Z-1 F120\nG1 X25 Y10 F400\nG0 Z10\nM5\n"
                    "M6 T11\nM3 S12000\nG0 Z10\nG1 Z-1 F120\nG1 X25 Y20 F400\nG0 Z10\nM5\nM30\n"
                ).encode("utf-8")
                simple_prog = b"G21 G90 G54\nM3 S10000\nG0 Z10\nG1 Z-1 F120\nG1 X15 Y15 F300\nG0 Z10\nM5\nM30\n"
                def _wait_ready(jid: str | None) -> None:
                    if not jid:
                        return
                    deadline_j = time.time() + 12.0
                    while time.time() < deadline_j:
                        if page.request.get(f"{base}/jobs/{jid}").json().get("state") == "ready":
                            return
                        time.sleep(0.15)

                p_mt = page.request.post(
                    f"{base}/jobs?name=option1_op1_multitool.nc",
                    headers={"Idempotency-Key": "sb-mt-1", "Content-Type": "application/octet-stream"},
                    data=mt_prog,
                ).json()
                job_mt = p_mt.get("job_id") or p_mt.get("id")
                _wait_ready(job_mt)

                p_q1 = page.request.post(
                    f"{base}/jobs?name=option1_op2_finish.nc",
                    headers={"Idempotency-Key": "sb-q-1", "Content-Type": "application/octet-stream"},
                    data=simple_prog,
                ).json()
                _wait_ready(p_q1.get("job_id"))

                p_q2 = page.request.post(
                    f"{base}/jobs?name=facing_pass_fixture.nc",
                    headers={"Idempotency-Key": "sb-q-2", "Content-Type": "application/octet-stream"},
                    data=simple_prog,
                ).json()
                _wait_ready(p_q2.get("job_id"))

                page.request.post(f"{base}/jobs/{job_mt}/start", headers={"Idempotency-Key": "sb-mt-start"})
                deadline_tw = time.time() + 15.0
                while time.time() < deadline_tw:
                    if page.request.get(f"{base}/jobs/{job_mt}").json().get("state") == "tool_change_wait":
                        break
                    time.sleep(0.15)

                page.goto(f"{base}/#run", wait_until="domcontentloaded")
                page.wait_for_selector('.job-active[data-current-job="tool_change_wait"]', timeout=10000)
                page.wait_for_function(
                    "() => document.querySelector('.job-active [data-action=\"finish-cutter\"]')?.textContent?.includes('T11')",
                    timeout=8000,
                )
                # Force 1-flute (f_t = 200 Hz) in FFT monitor to visually verify staggered harmonic labels
                page.locator("#chatter-flutes").fill("1")
                page.locator("#chatter-flutes").dispatch_event("change")
                page.wait_for_timeout(450)
                snap("06-run-toolwait-1440.png", "Run & monitor · Active M6 Tool Change Wait + Live Telemetry & FFT")

                # 6b. Confirm T11 installed via UI button -> complete multi-tool job -> compact queue dropdown + merged Job history & Flight Replay
                page.locator('.job-active [data-action="finish-cutter"]').click()
                page.wait_for_selector('#job-history-panel [data-action="inspect-flight-recording"]', timeout=18000)
                page.wait_for_timeout(350)
                snap("06b-run-queue-1440.png", "Run & monitor · Compact Queue Picker + Live Telemetry")
                page.locator('#job-history-panel [data-action="inspect-flight-recording"]').first.click()
                page.wait_for_selector("#tele-replay-panel", timeout=8000)
                page.locator("#job-history-panel").scroll_into_view_if_needed()
                page.wait_for_timeout(350)
                snap("06c-run-history-replay-1440.png", "Run & monitor · Merged Job History & Flight Recordings Replay")

                # 6d. Opt-in Live Camera PiP overlay on desktop (1440x900)
                page.locator("#camera-pip-btn").click()
                page.wait_for_selector("#camera-pip:not([hidden])")
                page.wait_for_function(
                    "() => { const st = document.querySelector('#camera-pip-status'); return st && st.hidden; }",
                    timeout=5000,
                )
                page.wait_for_timeout(350)
                snap("06d-run-camera-pip-1440.png", "Run & monitor · Opt-in Live Camera PiP Overlay")
                page.locator("#camera-pip-close-btn").click()
                page.wait_for_selector("#camera-pip", state="hidden")

                # 7. Tool library with T999990 Probe Calibration open
                page.goto(f"{base}/#tools", wait_until="domcontentloaded")
                page.wait_for_selector('[data-action="toggle-probe-cal"]')
                page.locator('[data-action="toggle-probe-cal"]').first.click()
                page.wait_for_selector("#probe-cal-form")
                page.wait_for_timeout(350)
                snap("07-tools-probe-cal-1440.png", "Tool library · Crib + T999990 3D Probe Calibration")

                # 8. Inspect & ops -> Setup sheets
                page.goto(f"{base}/#inspect", wait_until="domcontentloaded")
                page.wait_for_selector('[data-action="new-setup-sheet"]')
                page.locator('[data-action="new-setup-sheet"]').click()
                page.wait_for_selector(".sheet-crib-grid")
                page.wait_for_timeout(350)
                snap("08-inspect-sheets-1440.png", "Inspect & ops · Executable Setup Sheets")

                # 9. Inspect & ops -> Metrology & FAI (with agent-staged CAD inspection plan)
                page.request.post(
                    f"{base}/metrology/fai/plans",
                    data={
                        "id": "storyboard-option3-fai",
                        "name": "Option 3 Workstop — Op 2 First Article",
                        "part_number": "CNCDECK-002",
                        "source": "solidcraft",
                        "notes": "Auto-staged from SolidCraft STEP + CamCraft Op 2 G55 with Virtual FAI predictions.",
                        "virtual_yield_pct": 99.6,
                        "features": [
                            {
                                "id": "outer-x",
                                "name": "Outer Profile Width X",
                                "kind": "boss_width",
                                "nominal_mm": 56.0,
                                "tolerance_plus_mm": 0.05,
                                "tolerance_minus_mm": 0.05,
                                "predicted_deviation_mm": 0.006,
                                "predicted_yield_pct": 99.8,
                                "probe_spec": {"routine": "boss_center", "wcs": "G55", "axis": "X", "expected_width_mm": 56.0, "expected_length_mm": 70.0},
                            },
                            {
                                "id": "outer-y",
                                "name": "Outer Profile Length Y",
                                "kind": "boss_width",
                                "nominal_mm": 70.0,
                                "tolerance_plus_mm": 0.05,
                                "tolerance_minus_mm": 0.05,
                                "predicted_deviation_mm": 0.005,
                                "predicted_yield_pct": 99.9,
                                "probe_spec": {"routine": "boss_center", "wcs": "G55", "axis": "Y", "expected_width_mm": 56.0, "expected_length_mm": 70.0},
                            },
                            {
                                "id": "slot-width",
                                "name": "M6 Mounting Slot Width",
                                "kind": "pocket_width",
                                "nominal_mm": 6.4,
                                "tolerance_plus_mm": 0.05,
                                "tolerance_minus_mm": 0.03,
                                "predicted_deviation_mm": -0.008,
                                "predicted_yield_pct": 99.4,
                                "probe_spec": {"routine": "web_pocket", "wcs": "G55", "axis": "X", "feature": "pocket", "expected_diameter_mm": 6.4},
                            },
                            {
                                "id": "deck-z",
                                "name": "Finished Top Mirror Deck Z",
                                "kind": "surface_z",
                                "nominal_mm": 0.0,
                                "tolerance_plus_mm": 0.03,
                                "tolerance_minus_mm": 0.03,
                                "predicted_deviation_mm": 0.002,
                                "predicted_yield_pct": 99.7,
                                "probe_spec": {"routine": "z_surface", "wcs": "G55"},
                            },
                        ],
                    },
                )
                page.locator('[data-action="set-subtab"][data-tab="metrology"]').click()
                page.wait_for_selector(".fai-plan-card")
                page.wait_for_timeout(350)
                snap("09-inspect-metrology-1440.png", "Inspect & ops · Metrology & FAI (Agent-Staged CAD Plan)")

                # 10-11. Shop-tablet (1024x768) responsive captures
                page.set_viewport_size({"width": 1024, "height": 768})
                page.goto(f"{base}/#pendant", wait_until="domcontentloaded")
                page.wait_for_selector("#pendant-cockpit")
                page.wait_for_timeout(350)
                snap("10-pendant-tablet-1024.png", "Control & pendant (Shop Tablet 1024×768)", "1024x768")

                page.goto(f"{base}/#setup", wait_until="domcontentloaded")
                page.wait_for_selector('button[data-ws-panel="probe"]')
                page.locator('button[data-ws-panel="probe"]').click()
                page.wait_for_selector("#sp-probe-form")
                page.wait_for_timeout(350)
                snap("11-setup-probe-tablet-1024.png", "Setup & stock · Locate & 3D Probe (Shop Tablet 1024×768)", "1024x768")

                page.goto(f"{base}/#run", wait_until="domcontentloaded")
                page.wait_for_selector("#job-history-panel", timeout=10000)
                page.wait_for_timeout(350)
                snap("12-run-live-tablet-1024.png", "Run & monitor · Populated Queue & Telemetry (Shop Tablet 1024×768)", "1024x768")
                page.locator("#job-history-panel").scroll_into_view_if_needed()
                page.wait_for_timeout(300)
                snap("13-run-history-tablet-1024.png", "Run & monitor · Merged Job History (Shop Tablet 1024×768)", "1024x768")

                page.goto(f"{base}/#pendant", wait_until="domcontentloaded")
                page.wait_for_selector("#pendant-cockpit")
                page.locator("#camera-pip-btn").click()
                page.wait_for_selector("#camera-pip:not([hidden])")
                page.wait_for_function(
                    "() => { const st = document.querySelector('#camera-pip-status'); return st && st.hidden; }",
                    timeout=5000,
                )
                page.wait_for_timeout(350)
                snap("14-pendant-camera-pip-tablet-1024.png", "Control & pendant · Opt-in Live Camera PiP (Shop Tablet 1024×768)", "1024x768")
                page.locator("#camera-pip-close-btn").click()

                browser.close()
        finally:
            proc.terminate()
            try:
                proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                proc.kill()

    manifest = out_dir / "manifest.json"
    manifest.write_text(json.dumps(frames, indent=2), encoding="utf-8")
    return frames


def main() -> int:
    ap = argparse.ArgumentParser(description="Capture CNCdeck UX Storyboard filmstrip.")
    ap.add_argument("--out", type=pathlib.Path, required=True, help="Output directory for PNG frames and manifest.json")
    args = ap.parse_args()
    frames = capture_storyboard(args.out)
    print(f"Captured {len(frames)} storyboard frames in {args.out}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
