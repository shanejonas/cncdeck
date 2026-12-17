#!/usr/bin/env python3
"""Live-daemon E2E test suite against real SolidCraft + CamCraft fixtures.

Boots the compiled bin/cncdeck binary in simulator mode with an isolated
temporary database and exercises the full HTTP pipeline against every real
two-setup (Op 1 G54 + Op 2 G55) project in testdata/e2e_parts/:

  1. Profile seeding + CSV tool crib import (incl. zero-pitch threadmills).
  2. CamCraft bundle export round-trip (tools.camtools, machine.mch, fixtures.stl).
  3. Workspace stock + work-origin configuration (76.5 x 64.0 x 28.15 mm 6061-T6).
  4. Per-part HTTP verification across all 4 real projects:
       - POST /gcode/inspect (Op 1 & Op 2)
       - POST /workspace/preflight (0 collisions)
       - POST /workspace/models/import (binary STL auto-mesh parsing)
       - POST /workspace/simulate-cut + CAD target diff (0 gouges, 0 plunge warnings)
       - POST /gcode/rotate (+0.35 deg XY skew compensation)
       - POST /workspace/optimize-feed (OptiPath <= 180 W peak, 0 plunge warnings)
       - POST /workspace/simulate-op2 (Op 1 -> Flip X -> Op 2 breakthrough & thickness)
       - POST /setup-sheets
       - POST /jobs (async SD upload -> completed) + safety-gate check on review
  5. Negative regression check: deliberately unsafe 240 mm/min vertical plunge
     G-code sent to POST /workspace/optimize-feed must trigger >= 1 raw
     excessive_plunge_rate warning and 0 warnings after OptiPath clamping.
"""
from __future__ import annotations

import json
import math
import os
import pathlib
import re
import select
import subprocess
import sys
import tempfile
import time
import urllib.error
import urllib.parse
import urllib.request

ROOT = pathlib.Path(__file__).resolve().parent.parent
BINARY = ROOT / "bin" / "cncdeck"
FIXTURES = ROOT / "testdata" / "e2e_parts"

PARTS = [
    {
        "id": "metrology_block",
        "title": "Option 1 — CNCdeck Calibration & Metrology Block",
        "stl": "metrology_block.stl",
        "hat_mm": 8.50,
        "expected_max_thick_mm": 18.50,
        "min_op1_lines": 35000,
        "min_removed_mm3": 18000.0,
        "min_through_cells": 500,
        "tools_used": [11, 1, 40, 50, 51, 52],
    },
    {
        "id": "machinist_valet",
        "title": "Option 2 — Billet Machinist Valet & Collet Dock",
        "stl": "machinist_valet.stl",
        "hat_mm": 8.50,
        "expected_max_thick_mm": 18.50,
        "min_op1_lines": 30000,
        "min_removed_mm3": 15000.0,
        "min_through_cells": 100,
        "tools_used": [11, 1, 52],
    },
    {
        "id": "smw_workstop",
        "title": "Option 3 — SMW-20 Low-Profile Modular Workstop",
        "stl": "smw_workstop.stl",
        "hat_mm": 8.50,
        "expected_max_thick_mm": 18.50,
        "min_op1_lines": 20000,
        "min_removed_mm3": 40000.0,
        "min_through_cells": 1000,
        "tools_used": [11, 1, 52],
    },
    {
        "id": "wave_showpiece",
        "title": "Option 4 — Sculpted 3D Wave & Precision Bore Showpiece",
        "stl": "wave_showpiece.stl",
        "extra_stl": "op2_cradle.stl",
        "hat_mm": 8.20,
        "expected_max_thick_mm": 18.93,
        "min_op1_lines": 100000,
        "min_removed_mm3": 20000.0,
        "min_through_cells": 300,
        "tools_used": [11, 1, 20],
    },
]

TOOL_CRIB_CSV = (
    "number,name,kind,diameter_mm,flute_length_mm,stickout_mm,flutes,"
    "holder_diameter_mm,holder_length_mm,tip_angle_deg,material,single_form\n"
    "1,Makera Spiral O Metal 3.175x12mm,endmill,3.175,12,19,1,16,25,0,carbide,false\n"
    "10,SpeTool 1/4 in 3F Aluminum Endmill (AU3E-D1/4),endmill,6.35,19.05,34.5,3,16,25,0,carbide,false\n"
    "11,Speed Tiger 1/4 in 1F ZrN Aluminum Endmill (IAP),endmill,6.35,19.05,29.8,1,16,25,0,carbide,false\n"
    "20,SpeTool 1/8 in 2F Ball Nose (P2B-D1/8),ballnose,3.175,12.7,19,2,16,25,0,carbide,false\n"
    "31,Makera Engraving Metal 30deg 0.2mm,engraver,3.175,9,19,1,16,25,30,carbide,false\n"
    "32,Monster 1/8 in 2F 90deg Chamfer Mill (209-092125),chamfer,3.175,1.588,19,2,16,25,90,carbide,false\n"
    "33,Monster 1/4 in 2F 90deg Chamfer Mill (209-092250),chamfer,6.35,3.175,34.5,2,16,25,90,carbide,false\n"
    "40,2.5mm Stub Drill (M3 Pilot),drill,2.5,16,24,2,16,25,118,carbide,false\n"
    "50,Makera M3 Threadmill (d2.42x9mm),threadmill,2.42,9,19,3,16,25,60,carbide,true\n"
    "51,Makera M4 Threadmill (d3.15x12mm),threadmill,3.15,12,19,3,16,25,60,carbide,true\n"
    "52,Makera M5 Threadmill (d4.0x15mm),threadmill,4.0,15,19,3,16,25,60,carbide,true\n"
    "999990,Makera 3D XYZ Probe,probe_3d,2.0,10,30,0,16,25,0,steel,false\n"
).encode("utf-8")


def http_req(base: str, method: str, path: str, body=None, headers=None, timeout: float = 120.0):
    url = base + path
    hdrs = dict(headers or {})
    data = None
    if isinstance(body, (dict, list)):
        data = json.dumps(body).encode("utf-8")
        hdrs.setdefault("Content-Type", "application/json")
    elif isinstance(body, str):
        data = body.encode("utf-8")
        hdrs.setdefault("Content-Type", "text/plain; charset=utf-8")
    elif isinstance(body, bytes):
        data = body
        hdrs.setdefault("Content-Type", "application/octet-stream")
    req = urllib.request.Request(url, data=data, headers=hdrs, method=method)
    t0 = time.time()
    try:
        with urllib.request.urlopen(req, timeout=timeout) as resp:
            raw = resp.read()
            dt = time.time() - t0
            ctype = resp.headers.get("Content-Type", "")
            if "json" in ctype or raw.startswith((b"{", b"[")):
                try:
                    return resp.status, json.loads(raw.decode("utf-8")), dt
                except Exception:
                    return resp.status, raw, dt
            return resp.status, raw, dt
    except urllib.error.HTTPError as exc:
        raw = exc.read().decode("utf-8", errors="replace")
        dt = time.time() - t0
        try:
            return exc.code, json.loads(raw), dt
        except Exception:
            return exc.code, raw, dt


def wait_operation(base: str, accepted_body: dict, timeout: float = 20.0) -> dict:
    op = accepted_body.get("operation") if isinstance(accepted_body.get("operation"), dict) else accepted_body
    op_id = op.get("id")
    if not op_id:
        return op
    deadline = time.time() + timeout
    last = op
    while time.time() < deadline:
        st, body, _ = http_req(base, "GET", f"/operations/{op_id}")
        if st == 200 and isinstance(body, dict):
            last = body
            state = body.get("state") or body.get("status") or ""
            if state in ("completed", "succeeded", "failed", "cancelled"):
                return body
        time.sleep(0.05)
    return last


def main() -> int:
    if not BINARY.is_file():
        print(f"ERROR: compiled binary not found at {BINARY}; build it first.", file=sys.stderr)
        return 1

    failures: list[str] = []

    def check(cond: bool, msg: str):
        if not cond:
            print(f"  FAIL: {msg}", file=sys.stderr)
            failures.append(msg)

    t_start = time.time()
    with tempfile.TemporaryDirectory(prefix="cncdeck-e2e-real-parts-") as tmp:
        tmp_path = pathlib.Path(tmp)
        env = dict(os.environ)
        env.pop("CNCDECK_API_TOKEN", None)
        proc = subprocess.Popen(
            [
                str(BINARY),
                "serve",
                "--listen", "127.0.0.1:0",
                "--db", str(tmp_path / "state.db"),
                "--config-directory", str(tmp_path / "config"),
                "--firmware-directory", str(tmp_path / "firmware"),
                "--model-directory", str(tmp_path / "models"),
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
            boot_log = ""
            deadline = time.time() + 15.0
            while time.time() < deadline:
                ready, _, _ = select.select([proc.stderr], [], [], 0.25)
                if ready:
                    line = proc.stderr.readline()
                    if not line:
                        break
                    boot_log += line
                    m = re.search(r"CNCdeck listening at http://(?:\[::\]|0\.0\.0\.0|127\.0\.0\.1):(\d+)", boot_log)
                    if m:
                        base = f"http://127.0.0.1:{m.group(1)}"
                        break
            if not base:
                print(f"ERROR: cncdeck simulator failed to start:\n{boot_log}", file=sys.stderr)
                return 1
            print(f"CNCdeck live-daemon real-parts E2E · {len(PARTS)} parts · {base}")

            # 1. Seed configuration & profile.
            st, cfg, _ = http_req(base, "POST", "/configuration", {})
            check(st == 200 and isinstance(cfg, dict) and bool(cfg.get("id")), f"POST /configuration -> HTTP {st}: {cfg}")
            st, prof, _ = http_req(base, "POST", "/profile", {"configuration_id": cfg["id"]})
            check(st == 200 and isinstance(prof, dict), f"POST /profile -> HTTP {st}: {prof}")

            # 2. Import CSV tool crib (T50/T51/T52 omit pitch to verify automatic ISO metric inference).
            st, imp, _ = http_req(
                base,
                "POST",
                "/tool-library/import?filename=crib.csv&mode=merge&numbering=preserve&dry_run=false",
                body=TOOL_CRIB_CSV,
                headers={"X-CNCdeck-Raw-Import": "1", "Content-Type": "application/octet-stream"},
            )
            check(st == 200 and isinstance(imp, dict) and imp.get("imported", 0) >= 11, f"tool import -> HTTP {st}: {imp}")

            # 3. Verify CamCraft export bundle round-trip.
            st, camtools, _ = http_req(base, "GET", "/camcraft/tools.camtools")
            check(st == 200 and isinstance(camtools, dict), f"GET /camcraft/tools.camtools -> HTTP {st}")
            if isinstance(camtools, dict):
                pitches = {t["number"]: t["definition"].get("pitch") for t in camtools.get("tools", []) if t.get("number") in (50, 51, 52)}
                check(pitches == {50: 0.5, 51: 0.7, 52: 0.8}, f"CamCraft threadmill pitches = {pitches}, want {{50: 0.5, 51: 0.7, 52: 0.8}}")
            st, mch, _ = http_req(base, "GET", "/camcraft/machine.mch")
            check(st == 200 and isinstance(mch, dict), f"GET /camcraft/machine.mch -> HTTP {st}")
            st, fix_stl, _ = http_req(base, "GET", "/camcraft/fixtures.stl")
            check(st == 200 and isinstance(fix_stl, bytes) and len(fix_stl) >= 84, f"GET /camcraft/fixtures.stl -> HTTP {st}")

            # 4. Configure 76.5 x 64.0 x 28.15 mm 6061-T6 stock and work origin (top center).
            st, ws, _ = http_req(base, "GET", "/workspace")
            check(st == 200 and isinstance(ws, dict), f"GET /workspace -> HTTP {st}")
            ws["stock"]["size"] = [76.5, 64.0, 28.15]
            ws["stock"]["material"] = "aluminum_6061"
            ws["stock"]["removed_for_setup"] = False
            stock_pos = ws["stock"]["pose"]["position"]
            ws["work_origin"] = {
                "position": [stock_pos[0], stock_pos[1], stock_pos[2] + 28.15],
                "yaw_degrees": ws["stock"]["pose"].get("yaw_degrees", 0.0),
            }
            st, ws2, _ = http_req(base, "PUT", "/workspace", ws)
            check(st == 200 and isinstance(ws2, dict), f"PUT /workspace -> HTTP {st}: {ws2}")
            ws_rev = ws2["revision"]

            # 5. Exercise all 4 real SolidCraft + CamCraft projects over HTTP.
            for part in PARTS:
                pid = part["id"]
                pdir = FIXTURES / pid
                t0 = time.time()
                op1_text = (pdir / "op1_g54.nc").read_text(encoding="utf-8")
                op2_text = (pdir / "op2_g55.nc").read_text(encoding="utf-8")
                stl_bytes = (pdir / part["stl"]).read_bytes()

                # 5A. G-code inspect (Op 1 + Op 2).
                for label, txt, min_lines in [("op1", op1_text, part["min_op1_lines"]), ("op2", op2_text, 300)]:
                    st, ins, _ = http_req(base, "POST", "/gcode/inspect", txt)
                    check(st == 200 and isinstance(ins, dict), f"{pid}.{label} inspect HTTP {st}")
                    if isinstance(ins, dict):
                        check(ins.get("lines", 0) >= min_lines, f"{pid}.{label} lines={ins.get('lines')}, want >={min_lines}")
                        check(not (ins.get("errors") or []), f"{pid}.{label} inspect errors: {ins.get('errors')}")

                # 5B. Workspace clearance preflight.
                st, wpf, _ = http_req(base, "POST", "/workspace/preflight", {"revision": ws_rev, "program": op1_text})
                check(st == 200 and isinstance(wpf, dict), f"{pid} workspace preflight HTTP {st}")
                if isinstance(wpf, dict):
                    mc = wpf.get("move_clearance") or {}
                    check(len(mc.get("collisions") or []) == 0, f"{pid} preflight collisions: {mc.get('collisions')}")
                    if pid == "wave_showpiece":
                        check(
                            mc.get("unrecorded_motion_blocks") == 0,
                            f"{pid} preflight unrecorded_motion_blocks={mc.get('unrecorded_motion_blocks')}, want 0 (full >100k-move check)",
                        )

                # 5C. Binary STL import + automatic mesh parsing.
                st, mod, _ = http_req(
                    base,
                    "POST",
                    f"/workspace/models/import?name={urllib.parse.quote(part['stl'])}",
                    body=stl_bytes,
                    headers={"Content-Type": "application/octet-stream"},
                )
                check(st == 200 and isinstance(mod, dict) and mod.get("mesh_available") is True, f"{pid} STL import HTTP {st}: {mod}")
                model_id = mod.get("id") if isinstance(mod, dict) else ""

                if part.get("extra_stl"):
                    extra_bytes = (pdir / part["extra_stl"]).read_bytes()
                    st_e, mod_e, _ = http_req(
                        base,
                        "POST",
                        f"/workspace/models/import?name={urllib.parse.quote(part['extra_stl'])}",
                        body=extra_bytes,
                        headers={"Content-Type": "application/octet-stream"},
                    )
                    check(st_e == 200 and isinstance(mod_e, dict) and mod_e.get("mesh_available") is True, f"{pid} extra STL import HTTP {st_e}")

                # 5D. 3D Dexel Cut Simulation + CAD target diff (assert untruncated warning_counts).
                st, sim, _ = http_req(
                    base,
                    "POST",
                    "/workspace/simulate-cut",
                    {
                        "program": op1_text,
                        "material": "6061-T6",
                        "resolution_mm": 0.75,
                        "max_snapshots": 4,
                        "tolerance_mm": 0.25,
                        "use_tool_library": True,
                        "target_model_id": model_id,
                        "target_pose": {"position": [0.0, 0.0, part["hat_mm"]], "yaw_degrees": 0.0},
                    },
                )
                check(st == 200 and isinstance(sim, dict), f"{pid} simulate-cut HTTP {st}: {sim}")
                if isinstance(sim, dict):
                    diff = sim.get("cad_diff") or {}
                    wcounts = sim.get("warning_counts") or {}
                    warns = sim.get("warnings") or []
                    check(sim.get("removed_volume_mm3", 0) >= part["min_removed_mm3"], f"{pid} removed_vol={sim.get('removed_volume_mm3')}, want >={part['min_removed_mm3']}")
                    check(diff.get("gouge_cells") == 0, f"{pid} CAD diff gouge_cells={diff.get('gouge_cells')}")
                    check(int(wcounts.get("excessive_plunge_rate", 0)) == 0, f"{pid} raw excessive_plunge_rate count={wcounts.get('excessive_plunge_rate')}")
                    check(not any(w.get("code") == "excessive_plunge_rate" for w in warns), f"{pid} raw warnings contain excessive_plunge_rate")

                # 5E. XY skew rotation (+0.35 deg).
                st, rot, _ = http_req(
                    base,
                    "POST",
                    "/gcode/rotate",
                    {"gcode": op1_text, "angle_deg": 0.35, "origin_x": 0.0, "origin_y": 0.0},
                )
                rot_out = (rot.get("gcode") or rot.get("program") or "") if isinstance(rot, dict) else ""
                check(st == 200 and len(rot_out) > 10000, f"{pid} gcode rotate HTTP {st} bytes={len(rot_out)}")

                # 5F. OptiPath feed optimization across entire program.
                st, opt, _ = http_req(
                    base,
                    "POST",
                    "/workspace/optimize-feed",
                    {"gcode": op1_text, "material": "aluminium_6061", "cell_mm": 1.0, "use_tool_library": True},
                )
                check(st == 200 and isinstance(opt, dict), f"{pid} optimize-feed HTTP {st}: {opt}")
                if isinstance(opt, dict):
                    after_sim = opt.get("after_sim") or {}
                    after_counts = after_sim.get("warning_counts") or {}
                    after_warns = after_sim.get("warnings") or []
                    check(opt.get("modified_lines", 0) >= 500, f"{pid} OptiPath modified_lines={opt.get('modified_lines')}, want >=500")
                    check(opt.get("optimized_peak_power_w", 999) <= 180.0, f"{pid} OptiPath peak_W={opt.get('optimized_peak_power_w')}, want <=180")
                    for zero_code in (
                        "excessive_plunge_rate",
                        "spindle_power_limit",
                        "excessive_mrr",
                        "excessive_depth_of_cut",
                        "excessive_deflection",
                        "excessive_chip_load",
                        "depth_exceeds_flute_length",
                        "rapid_in_stock",
                        "through_cut_into_parallels",
                    ):
                        check(int(after_counts.get(zero_code, 0)) == 0, f"{pid} post-OptiPath {zero_code}={after_counts.get(zero_code)}, want 0")
                    check(int(after_counts.get("corner_engagement_spike", 0)) <= 100, f"{pid} post-OptiPath corner_engagement_spike={after_counts.get('corner_engagement_spike')}, want <=100")
                    check(not any(w.get("code") == "excessive_plunge_rate" for w in after_warns), f"{pid} post-OptiPath warnings contain excessive_plunge_rate")

                # 5G. Multi-Op In-Process Stock breakthrough (Op 1 -> Flip X -> Op 2).
                st, op2sim, _ = http_req(
                    base,
                    "POST",
                    "/workspace/simulate-op2",
                    {
                        "op1_gcode": op1_text,
                        "op2_gcode": op2_text,
                        "flip_axis": "X",
                        "material": "aluminum_6061",
                        "cell_mm": 0.75,
                        "use_tool_library": True,
                    },
                )
                check(st == 200 and isinstance(op2sim, dict), f"{pid} simulate-op2 HTTP {st}: {op2sim}")
                if isinstance(op2sim, dict):
                    o2 = op2sim.get("op2") or {}
                    check(o2.get("through_cut_cells", 0) >= part["min_through_cells"], f"{pid} Op 2 through_cut_cells={o2.get('through_cut_cells')}, want >={part['min_through_cells']}")
                    got_thick = float(o2.get("max_part_thickness_mm", 0.0))
                    want_thick = part["expected_max_thick_mm"]
                    check(math.fabs(got_thick - want_thick) <= 0.15, f"{pid} Op 2 max_part_thickness_mm={got_thick:.2f}, want {want_thick:.2f} +/- 0.15")

                # 5H. Setup sheet creation.
                st, sheet, _ = http_req(
                    base,
                    "POST",
                    "/setup-sheets",
                    {
                        "name": part["title"],
                        "part_number": pid.upper(),
                        "material": "6061-T6 Aluminum",
                        "operations": [
                            {
                                "id": "op1",
                                "order": 1,
                                "name": "Op 1 — Top Side",
                                "workholding": "SMW Mod Vise",
                                "wcs": "G54",
                                "stock_size_mm": [76.5, 64.0, 28.15],
                                "required_tools": part["tools_used"],
                                "program_name": "op1_g54.nc",
                                "status": "pending",
                            }
                        ],
                    },
                )
                check(st in (200, 201) and isinstance(sheet, dict) and bool(sheet.get("id")), f"{pid} setup-sheet HTTP {st}: {sheet}")

                # 5I. Async job upload to simulated SD card + workholding safety gate verification.
                st, job_resp, _ = http_req(
                    base,
                    "POST",
                    f"/jobs?name={urllib.parse.quote(pid + '_op1_g54.nc')}",
                    body=op1_text.encode("utf-8"),
                    headers={"Content-Type": "text/plain", "Idempotency-Key": f"real-parts-{pid}-op1"},
                )
                check(st == 202 and isinstance(job_resp, dict), f"{pid} POST /jobs HTTP {st}: {job_resp}")
                if isinstance(job_resp, dict):
                    op_done = wait_operation(base, job_resp)
                    op_state = op_done.get("state") or op_done.get("status")
                    job_id = op_done.get("job_id") or (job_resp.get("operation") or {}).get("job_id")
                    check(op_state == "completed", f"{pid} job upload op_state={op_state}, want completed")
                    if job_id:
                        st_r, rev_body, _ = http_req(base, "POST", f"/machining/jobs/{job_id}/review", {})
                        err_msg = rev_body.get("error", "") if isinstance(rev_body, dict) else str(rev_body)
                        check(
                            st_r == 400 and "fit the adjustable jaw" in err_msg,
                            f"{pid} un-indicated job review expected 400 workholding gate, got HTTP {st_r}: {err_msg}",
                        )

                dt_part = time.time() - t0
                print(
                    f"  PASS {pid} ({dt_part:.2f}s) · "
                    f"peak {opt.get('original_peak_power_w', 0):.0f}W->{opt.get('optimized_peak_power_w', 0):.0f}W · "
                    f"plunge 0/0 · gouges 0 · Op2 {o2.get('max_part_thickness_mm', 0):.2f}mm"
                )

            # 6. Negative regression test: deliberately unsafe 240 mm/min vertical plunge in 6061-T6.
            unsafe_plunge_nc = "\n".join([
                "G21", "G90", "G17", "G54",
                "T11 M6", "M3 S12000",
                "G0 X0 Y0 Z5", "G0 Z1",
                "G1 Z-2 F240",
                "G1 X15 F400",
                "G0 Z5", "M5", "M30",
            ]) + "\n"
            st_p, opt_p, dt_p = http_req(
                base,
                "POST",
                "/workspace/optimize-feed",
                {"gcode": unsafe_plunge_nc, "material": "6061-T6", "cell_mm": 1.0, "use_tool_library": True},
            )
            check(st_p == 200 and isinstance(opt_p, dict), f"negative plunge clamp HTTP {st_p}: {opt_p}")
            if isinstance(opt_p, dict):
                b_cnt = int(((opt_p.get("before_sim") or {}).get("warning_counts") or {}).get("excessive_plunge_rate", 0))
                a_cnt = int(((opt_p.get("after_sim") or {}).get("warning_counts") or {}).get("excessive_plunge_rate", 0))
                check(b_cnt >= 1, f"negative plunge test expected before excessive_plunge_rate >= 1, got {b_cnt}")
                check(a_cnt == 0, f"negative plunge test expected after excessive_plunge_rate == 0, got {a_cnt}")
                check(opt_p.get("slowed_lines", 0) >= 1, f"negative plunge test expected slowed_lines >= 1, got {opt_p.get('slowed_lines')}")
                print(f"  PASS negative_plunge_clamp ({dt_p:.2f}s) · plunge warnings {b_cnt}->{a_cnt} · slowed {opt_p.get('slowed_lines')} line(s)")

            # 7. Live multi-tool job execution: redundant consecutive M6 collapse + mid-job tool_change_wait resume -> completed.
            t_mt = time.time()
            multitool_nc = "\n".join([
                "G21 G90 G54 G17",
                "M6 T11",
                "M3 S12000",
                "G0 Z10",
                "G0 X-10 Y-10",
                "G1 Z-1 F120",
                "G1 X-20 Y-10 F400",
                "G0 Z10",
                "M5",
                "M6 T11",
                "M3 S12000",
                "G0 X-20 Y-20",
                "G1 Z-1 F120",
                "G0 Z10",
                "M5",
                "M6 T1",
                "M3 S12000",
                "G0 Z10",
                "G1 Z-1 F120",
                "G0 Z10",
                "M5",
                "M30",
            ]) + "\n"
            st_mt, mt_prep, _ = http_req(
                base,
                "POST",
                "/jobs?name=multitool_e2e.nc",
                body=multitool_nc.encode("utf-8"),
                headers={"Content-Type": "text/plain", "Idempotency-Key": "real-parts-multitool-prep"},
            )
            check(st_mt == 202 and isinstance(mt_prep, dict), f"multitool POST /jobs HTTP {st_mt}: {mt_prep}")
            if isinstance(mt_prep, dict):
                mt_done = wait_operation(base, mt_prep)
                mt_state = mt_done.get("state") or mt_done.get("status")
                mt_job_id = mt_done.get("job_id") or (mt_prep.get("operation") or {}).get("job_id")
                check(mt_state == "completed" and bool(mt_job_id), f"multitool prep op_state={mt_state} job_id={mt_job_id}")
                if mt_job_id:
                    st_j, job_rec, _ = http_req(base, "GET", f"/jobs/{mt_job_id}")
                    check(st_j == 200 and isinstance(job_rec, dict), f"GET /jobs/{mt_job_id} HTTP {st_j}")
                    if isinstance(job_rec, dict):
                        check(
                            sorted(job_rec.get("required_tools") or []) == [1, 11],
                            f"multitool required_tools={job_rec.get('required_tools')}, want [1, 11]",
                        )
                        st_p, prog_bytes, _ = http_req(base, "GET", f"/jobs/{mt_job_id}/program")
                        prog_txt = prog_bytes.decode("utf-8", errors="replace") if isinstance(prog_bytes, bytes) else str(prog_bytes)
                        active_m6_t11 = [
                            ln.strip() for ln in prog_txt.splitlines()
                            if "M6 T11" in ln and not ln.strip().startswith("(")
                        ]
                        active_m6_t1 = [
                            ln.strip() for ln in prog_txt.splitlines()
                            if "M6 T1" in ln and "M6 T11" not in ln and not ln.strip().startswith("(")
                        ]
                        check(
                            st_p == 200 and len(active_m6_t11) == 0 and len(active_m6_t1) == 1,
                            f"multitool M6 DB program preparation unexpected: HTTP {st_p} m6_t11={active_m6_t11} m6_t1={active_m6_t1}",
                        )
                    st_s, start_resp, _ = http_req(
                        base,
                        "POST",
                        f"/jobs/{mt_job_id}/start",
                        headers={"Idempotency-Key": "real-parts-multitool-start"},
                    )
                    check(st_s == 202 and isinstance(start_resp, dict), f"multitool start HTTP {st_s}: {start_resp}")
                    tool_pauses = 0
                    final_job_state = ""
                    deadline_mt = time.time() + 25.0
                    while time.time() < deadline_mt:
                        st_poll, poll_rec, _ = http_req(base, "GET", f"/jobs/{mt_job_id}")
                        if st_poll == 200 and isinstance(poll_rec, dict):
                            final_job_state = poll_rec.get("state") or ""
                            if final_job_state == "tool_change_wait":
                                tool_pauses += 1
                                st_res, res_body, _ = http_req(base, "POST", f"/jobs/{mt_job_id}/resume", {})
                                check(st_res == 200, f"multitool resume #{tool_pauses} HTTP {st_res}: {res_body}")
                            elif final_job_state in ("completed", "failed", "aborted", "unknown"):
                                break
                        time.sleep(0.1)
                    if isinstance(start_resp, dict):
                        start_done = wait_operation(base, start_resp, timeout=10.0)
                        start_state = start_done.get("state") or start_done.get("status")
                        check(start_state == "completed", f"multitool start op_state={start_state}, want completed")
                    check(tool_pauses >= 1, f"multitool expected >=1 tool_change_wait pause, got {tool_pauses}")
                    check(final_job_state == "completed", f"multitool final_job_state={final_job_state}, want completed")
                    remote_path = (job_rec.get("file") or "") if isinstance(job_rec, dict) else ""
                    if remote_path:
                        st_f, remote_bytes, _ = http_req(
                            base, "GET", f"/files/content?path={urllib.parse.quote(remote_path)}"
                        )
                        check(
                            st_f == 200 and len(remote_bytes) > 0,
                            f"multitool JIT SD staging unexpected: HTTP {st_f} bytes={len(remote_bytes)}",
                        )
                    # Post-run analysis & learned calibration loop against live compiled daemon.
                    st_an, analysis, _ = http_req(base, "GET", f"/telemetry/recordings/{mt_job_id}/analysis")
                    check(
                        st_an == 200 and isinstance(analysis, dict) and analysis.get("simulation_available") is True,
                        f"post-run analysis unexpected: HTTP {st_an} body={analysis}",
                    )
                    cal_payload = {
                        "material": "aluminum_6061",
                        "tool_signature": "endmill:d6.35:f1:carbide",
                        "tool_label": "1/4 in 1F Carbide",
                        "reference_stickout_mm": 22.0,
                        "kc11_scale": 0.78,
                        "sample_count": 30,
                        "notes": "Live E2E calibration verification",
                    }
                    st_put, saved_cal, _ = http_req(base, "PUT", "/calibrations", cal_payload)
                    check(st_put == 200 and isinstance(saved_cal, dict) and saved_cal.get("id") == "aluminum_6061|endmill:d6.35:f1:carbide", f"PUT /calibrations HTTP {st_put}: {saved_cal}")
                    st_cs, cal_sim, _ = http_req(base, "POST", "/workspace/simulate-cut", {
                        "program_id": mt_job_id,
                        "material": "aluminum_6061",
                        "resolution_mm": 1.0,
                        "use_learned_calibration": True,
                    })
                    check(
                        st_cs == 200 and isinstance(cal_sim, dict) and len(cal_sim.get("applied_calibrations") or []) >= 1,
                        f"calibrated simulate-cut by program_id HTTP {st_cs}: {cal_sim.get('applied_calibrations') if isinstance(cal_sim, dict) else cal_sim}",
                    )
                    st_del, _, _ = http_req(base, "DELETE", "/calibrations?id=" + urllib.parse.quote("aluminum_6061|endmill:d6.35:f1:carbide"))
                    check(st_del == 200, f"DELETE /calibrations HTTP {st_del}")
                    print(f"  PASS multitool_live_run ({time.time() - t_mt:.2f}s) · M6 pauses resumed={tool_pauses} · JIT SD + post-run analysis + calibration verified")

            # 8. Live single-owner MJPEG camera stream + simultaneous snapshot E2E check.
            t_cam = time.time()
            st_cs, cam_status, _ = http_req(base, "GET", "/camera/status")
            check(
                st_cs == 200 and isinstance(cam_status, dict) and cam_status.get("configured") is True and cam_status.get("streaming_supported") is True,
                f"GET /camera/status unexpected: HTTP {st_cs} body={cam_status}",
            )
            st_bad_fps, _, _ = http_req(base, "GET", "/camera/stream?fps=99")
            check(st_bad_fps == 400, f"GET /camera/stream?fps=99 expected 400, got {st_bad_fps}")
            stream_req = urllib.request.Request(f"{base}/camera/stream?fps=10", method="GET")
            with urllib.request.urlopen(stream_req, timeout=8) as sresp:
                ct_hdr = sresp.headers.get("Content-Type", "")
                check(
                    sresp.status == 200 and "multipart/x-mixed-replace" in ct_hdr and "cncdeckframe" in ct_hdr,
                    f"GET /camera/stream headers unexpected: status={sresp.status} ct={ct_hdr!r}",
                )
                buf = b""
                while buf.count(b"--cncdeckframe\r\n") < 2 and len(buf) < 2 * 1024 * 1024:
                    chunk = sresp.read(4096)
                    if not chunk:
                        break
                    buf += chunk
                check(
                    buf.count(b"--cncdeckframe\r\n") >= 2 and b"\xff\xd8" in buf and b"\xff\xd9" in buf,
                    f"GET /camera/stream expected >=2 JPEG frames, got boundaries={buf.count(b'--cncdeckframe\\r\\n')} bytes={len(buf)}",
                )
                # Concurrent /camera/snapshot served immediately from hub RAM while stream is open.
                st_sn, snap_bytes, snap_hdrs = http_req(base, "GET", "/camera/snapshot")
                check(
                    st_sn == 200 and isinstance(snap_bytes, bytes) and snap_bytes.startswith(b"\xff\xd8") and snap_bytes.endswith(b"\xff\xd9"),
                    f"concurrent /camera/snapshot while streaming failed: HTTP {st_sn} len={len(snap_bytes) if isinstance(snap_bytes, bytes) else 0}",
                )
                st_cs2, cam_status2, _ = http_req(base, "GET", "/camera/status")
                check(
                    st_cs2 == 200 and isinstance(cam_status2, dict) and cam_status2.get("stream_capturing") is True and (cam_status2.get("stream_subscribers") or 0) >= 1,
                    f"active /camera/status metrics unexpected: {cam_status2}",
                )
            print(f"  PASS camera_hub_stream ({time.time() - t_cam:.2f}s) · live MJPEG stream + concurrent snapshot verified")

        finally:
            proc.terminate()
            try:
                proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                proc.kill()

    elapsed = time.time() - t_start
    if failures:
        print(f"REAL-PARTS DAEMON E2E FAILED: {len(failures)} failure(s) in {elapsed:.2f}s", file=sys.stderr)
        return 1
    print(f"ALL {len(PARTS)} REAL PARTS + NEGATIVE CLAMP CHECK PASSED ({elapsed:.2f}s)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
