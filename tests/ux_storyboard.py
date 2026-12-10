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
                page.locator('[data-sp-action="home"]').click()
                page.wait_for_function("() => document.querySelector('#state-badge')?.textContent?.trim() === 'Idle'", timeout=8000)
                page.wait_for_timeout(350)
                page.request.post(f"{base}/commands", data={"command": "G10 L2 P1 X-180 Y-120 Z-55"})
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
                page.wait_for_selector("#ws-cutsim-showcase")
                page.locator("#ws-cutsim-showcase").click()
                page.locator("#ws-cutsim-run").click()
                page.locator("#ws-cockpit-hud").wait_for(timeout=12000)
                page.wait_for_timeout(450)
                snap("05-prepare-sim-1440.png", "Prepare & simulate · Active Program Bar + 3D Cut Sim")

                # 6. Run & monitor
                page.goto(f"{base}/#run", wait_until="domcontentloaded")
                page.wait_for_selector("#machine-telemetry-panel")
                page.wait_for_timeout(450)
                snap("06-run-monitor-1440.png", "Run & monitor · Setup Readiness + Live Controls")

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

                # 9. Inspect & ops -> Metrology & FAI
                page.locator('[data-action="set-subtab"][data-tab="metrology"]').click()
                page.wait_for_selector("#fai-visual-builder")
                page.wait_for_timeout(350)
                snap("09-inspect-metrology-1440.png", "Inspect & ops · Metrology & Visual FAI")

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
