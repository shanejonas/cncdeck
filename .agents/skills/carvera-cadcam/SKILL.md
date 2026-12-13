---
name: carvera-cadcam
description: Design, program, verify, and finish aluminum and metal parts for the Makera Carvera Air using SolidCraft, CamCraft, and CNCdeck (including Digital Twin stability lobes, Virtual FAI, Adversarial Gauntlet, and Pareto optimization). Activate whenever creating CAD features, generating or post-processing CAM toolpaths, checking tool stickout/clearance, planning Op 1 -> Op 2 flips, or tuning surface finish (ball-nose 3D, engraving, chamfers, threadmilling) for the Carvera Air.
---

# Carvera Air + CNCdeck CAD/CAM Machining Skill

Empirical rules, safety checks, Digital Twin pre-flight gates, and surface-finish recipes proven on 6061-T6 aluminum with the Makera Carvera Air (`200 W` brushless spindle, closed-loop steppers, vacuum-only chip evacuation) and SMW ModVise workholding.

---

## 1. Machine Envelope, Calibrated Fingerprint & Coordinate Convention

- **Spindle power envelope (`max_spindle_pwm = 0.90`):** `200 W` brushless DC spindle (closed-loop speed control; firmware hard-clamps PWM at `0.90`, so available load headroom is `0.90 - base_pwm`).
  - Calibrated no-load PWM baseline on our Carvera Air (`get_machine_fingerprint` / `cncdeck://twin/fingerprint`):
    - `7,000 RPM` → `PWM ≈ 0.353`
    - `10,000 RPM` → `PWM ≈ 0.558`
    - `11,000 RPM` → `PWM ≈ 0.623`
    - `12,000 RPM` → `PWM ≈ 0.684`
  - Measured structural acoustic resonance modes: `1404 / 1828 / 2142 / 2531 / 3307 Hz`. Always call `predict_stability_lobes(tool_number, material)` to pick chatter-free RPM pockets (e.g., `13,250 RPM` for `T1` at `18 mm` stickout).
  - Exclude the ~2.5 s BLDC spin-up surge (`PWM = 0.90`) when evaluating steady-state load.
  - Normal aluminum cutting stays cool (`28–35 °C` spindle temp).
- **Closed-loop stall behavior (`H:41`):** Carvera Air `config.txt` uses `spindle.control_smoothing 2.5` (a 2.5 s LPF inside the spindle PID — keep firmware stock). A sudden bind trips the ESC's microsecond hardware alarm (`H:41`) before `PWM:` visibly spikes, and `H:41` does not clear with `$X` or `M999` — it requires a physical power-cycle (verify the bit turns freely by hand while powered off, then `$H` homes Z straight up first). Rely on CNCdeck's ~50 ms acoustic RPM tracker and live Shadow Twin (`get_shadow_twin`) for early overload detection.
- **Plate-aligned stock coordinate convention:** In CNCdeck, `Stock.Size` is always plate/machine `[X, Y, Z]` with `Stock.Pose.Yaw = 0`. Clamping orientation (`0°` / `90°` / `180°` / `270°`) lives strictly on the vise jaws, never as a rotated stock frame. Always clamp the long side of stock in the SMW ModVise, and never fudge physical tool stickout in the tool library — cap/split deep features across Op 1 and Op 2 instead.

---

## 2. Physical Tool Stickout, Collars & Tool Identity

- **Collar-limited stickout:** Most Makera and SpeTool `1/8"` tools have press-fit depth collars (`~18–19 mm` below collar). Always verify max cutting depth against **stickout below the collar** (relative to both raw stock `Z = 0` and faced top `Z = -1.15 mm`), leaving `≥ 1.0 mm` safety margin.
- **Confirmed shop tool crib stickouts (below collar / nut):**
  - `T11` Speed Tiger `1/4"` 1F ZrN Aluminum (`D6.35`, `19.05 mm` LOC): `29.8 mm` stickout.
  - `T1` Makera Spiral O Metal (`D3.175`, `12 mm` LOC): **`18.0 mm`** below collar (cap Op 1 blind holes at `Z ≥ -16.95 mm`, finish deep through-holes from Op 2!).
  - `T40` M.A. Ford `#40` Carbide Drill (`D2.489`, `~11–12 mm` flute): `19.0 mm` below collar.
  - `T20` SpeTool `1/8"` 2F Ball Nose (`P2B-D1/8`, `12.7 mm` LOC): `19.0 mm` below collar.
  - `T21` SpeTool `1/16"` 2F Ball Nose (`P2B-D1/16`, `4.76 mm` LOC): `19.0 mm` below collar — **watch out for lookalike tubes when loading `T20` vs `T21`!** Collared TLO repeats within `~0.01 mm` (`27.756` vs `27.763 mm`), which immediately catches a wrong bit.
  - `T32` Monster `1/8"` 2F 90° Chamfer Mill: `19.0 mm` below collar.
  - `T31` Makera `30° 0.2 mm` Engraving Metal Bit: `19.0 mm` below collar.
  - `T50` / `T51` / `T52` Makera M3 / M4 / M5 Single-Form Threadmills (`9 / 12 / 15 mm` reach): `18–19 mm` below collar.

---

## 3. Deep Holes & Helical Boring in 6061 (Vacuum-Only)

Never run an unpecked tight helical bore deep into aluminum without flood/air-blast — chips pack solid and stall the axis (`H:41`).

1. **Minimum hole-to-tool diameter ratio:** Require **`D_hole ≥ 1.25 × D_tool`** (`orbit_radius ≥ 0.15 × D_tool`) for unpiloted helical boring. For tight tap drills (e.g., `3.30 mm` M4 tap hole with a `3.175 mm` bit = `0.0625 mm` radial gap), **pilot-drill first** or use short `0.50 mm` chip-clearing pecks at `F100`.
2. **Check true 3D helix ramp angle, not just Z-pitch:**
   - Compute `ramp_deg = atan(pitch_per_rev / (2 · π · R_orbit))`.
   - Keep `ramp_deg ≤ 3–5°` in 6061 aluminum (a `0.10 mm` pitch on a `0.0625 mm` orbit is a **14.3°** vertical plunge!).
3. **Mandatory chip-clearing peck retracts:** Whenever blind hole depth exceeds **`2 × D_tool`** (`> 6.35 mm` for `1/8"`), retract fully above `Z = 0` (`Z = +2.0 mm`) every **`1.5–2.0 mm`** so the shop vacuum pulls chips out of the bore.
4. **Peck drilling (`T40` #40 carbide drill):** `0.75 mm` full chip-clearing pecks retracting above the faced top at **`S7000 F90`** cut effortlessly (`PWM 0.40–0.42`).
5. **Preflight check:** Run `simulate_cut` and `run_adversarial_gauntlet` and verify **`warning_counts["steep_tight_helix"] == 0`**.

---

## 4. Surface Finish & Cosmetic Recipes (Solve It on the Mill!)

### 3D Ball-Nose Mirror Finish (`T20` 1/8" 2F Ball Nose)
- **Leave real finishing stock:** Roughing (`T11`) must leave **`0.15–0.25 mm`** on 3D surfaces so the finishing ball nose takes a clean continuous chip (leaving `< 0.05 mm` risks skipping over roughing ridges).
- **Climb-only constant-scallop passes:** Use **100% climb milling** (same direction on every Z-slice, fast return in air outside the wall — never zig-zag conventional+climb on visible curved faces!).
- **Scallop target:** Keep surface step **`ds ≤ 0.075–0.080 mm`** on `R = 1.5875 mm` → theoretical cusp height `ds² / (8 · R) ≤ 0.45–0.50 µm` (glassy smooth to fingertip!).
- **Analytic arcs:** Use true **`G2`/`G3`** circular arcs on spherical/cylindrical slices (zero polygon faceting, zero Smoothieware lookahead stutter) at `S12000 F750–850`.

### Curved-Rim & Perimeter Chamfers (`T32` 90° Chamfer Mill)
- Whenever a 3D curved relief (like a finger-grip hemisphere) intersects a flat top face, **don't leave an unchamfered crescent edge** — sweep a matching **`0.45–0.60 mm` × 45°** circular arc chamfer along the intersection curve, starting/ending cleanly outside the finished wall so it blends seamlessly into the perimeter chamfer.
- Always verify the exact finished wall coordinates from `Op1_Finish_Outer` before placing chamfer entry/exit points!

### Razor-Crisp Burr-Free Engraving + Top Face Sheen (`T31` + `T11`)
- A `30°` V-bit (`T31`) always pushes a tiny `~0.03–0.05 mm` raised micro-burr lip along aluminum lettering.
- **Two-step aerospace finish:**
  1. Engrave **`0.30 mm`** deep with `T31` (`S12000`) — always inspect the posted `.nc` to verify every text group emitted cutting points!
  2. Follow with a **`0.05 mm` (`2 thou`) single-direction climb skim-face** using **`T11`** (`1/4"` 1F ZrN, `3.0 mm` stepover, `S12000 F900`, lifting `1.0 mm` on return moves). Slices off 100% of the engraving burr, leaves `0.25 mm` crisp lettering, and gives the entire top face a uniform parallel machined sheen.

### Single-Form Threadmilling (`T50` M3, `T51` M4, `T52` M5)
- Proven 6061 parameters: **`S10000`** (`PWM 0.580` steady!), climb helical upward pass from bottom of thread (`M3`: `Z = -8.5 mm` below top; `M4`: `-10.5 mm`; `M5`: `-12.5 mm`).
- **Pre-unclamp rule:** Always **test-thread physical M3/M4/M5 screws while the part is still clamped on `G54`**! If any thread feels snug from aluminum springback, take a quick `+0.04 mm` pitch-diameter spring pass while `G54` is still exact.

---

## 5. Multi-Op Flip & Registration (Op 1 → Op 2, Option 2 Two-Probe Strategy)

1. **Design Op 1 for Op 2 datum transfer:** Cut the outer perimeter (`Op1_Finish_Outer`) and at least one primary circular through-bore (e.g., `Ø 20.00 mm`) **`0.50 mm` past finished part thickness** so they provide flat parallel clamping walls and an exposed through-bore datum as soon as Op 2 faces off the hat.
2. **Option 2 Two-Probe Z Datum (immune to uneven saw-cut stock!):**
   - Clamp the machined Op 1 outer walls upside-down resting cleanly on the vise step / parallels.
   - **Probe the vise step / parallel top** with the 3D probe to lock exact `Z_bottom` of the finished part (`Z_finished_top = Z_step + finished_part_height`, e.g., `Z_step + 18.00 mm`). Zero `G55 Z` at `Z_finished_top` (so finished bottom is `Z = 0` and all saw-cut hat stock sits at `Z > 0`).
   - Run a **Z Surface Map** (`review_surface_map` → `run_surface_map`) across the uneven saw-cut hat top to measure `Z_max_hat` and set a guaranteed-safe first facing pass Z without air-cutting or crashing into a high saw-cut corner.
3. **Two-stage Op 2 (`G55`):**
   - **Stage 2A (`T11`):** Locate rough `G55` XY (boss center on machined outer walls), face off the hat from `Z_max_hat` down to `Z = 0.00` (finishing with a `0.05 mm` single-direction climb skim pass) to expose the through-bore.
   - **Stage 2B (Precision re-zero):** Probe **Bore Center (`G55`)** inside the exposed `Ø 20.00 mm` through-bore (`±0.01 mm` Op 1 ↔ Op 2 registration!). Then break through any Op 1 collar-capped through-holes (`2–3 mm` shallow cut with `T1`) and chamfer all bottom edges (`T32`).

---

## 6. G-Code & CNCdeck Preflight Hygiene

- **Z-only first move:** Always start every program with a Z-only rapid (`G0 Z15.000`) before any XY motion.
- **Explicit XYZ after `M6`:** Always emit explicit `X`, `Y`, and `Z` on the first move after any `M6` tool change so CNCdeck's preflight path checker tracks 100% of moves (`geometry_complete: true`).
- **Sliced/continuation programs:** Convert any sub-`Z = 0` rapid approaches (`G0 ... Z<0`) entering previously machined pockets into feed-controlled `G1 ... F600` moves (and verify every following cutting move sets its own explicit `F`).
- **End-of-job clearance park:** Always end every program after `M5` by retracting and parking the gantry cleanly clear of the vise (e.g., `G0 Z45.000` → `G0 X130.000 Y90.000 Z45.000` in work coords for multi-tool programs, or `G53 G0 Z-2.000` → `G53 G0 X-2.000 Y-2.000` on single-tool programs).

---

## 7. Digital Twin Pre-Flight Gate (Before Cutting Metal)

Before running any new or modified aluminum program on the mill, run these CNCdeck MCP tools against the staged program:

1. **RPM Stability Lobes (`predict_stability_lobes`):** Check each cutter's stable RPM pockets against the calibrated Carvera Air structural modes before posting CAM (or let Pareto tune `S` words automatically).
2. **CutSim + Preflight Review (`simulate_cut` + `review_job`):** Confirm `0` blockers and `0` `steep_tight_helix` / `holder_stock_overlap` / `rapid_into_uncut_stock` / `through_cut_into_parallels` warnings.
3. **Adversarial Gauntlet (`run_adversarial_gauntlet`):** Stress-test all 7 real-shop perturbations (nominal baseline, `+0.40 mm` saw-cut tall stock, `0.35°` skewed stock, `+0.05 mm` cutter runout, `-0.25 mm` proud-collar TLO, `+25%` chip-packing helix load, and mid-job Restart-from-Line safety). Address any critical failures before cutting.
4. **Virtual FAI (`run_virtual_fai`):** For critical bores, bosses, walls, or overall heights (especially Op 2 flips), pass the feature list and tolerances to verify predicted 95% CI, Cpk, and dominant error contributor (deflection, thermal drift, or probe/TLO stackup) before cutting metal.
5. **Pareto Optimization (`optimize_pareto_gcode`):** When tuning cycle time vs. finish/chatter, inspect the 4 Pareto candidates (`Fastest Safe`, `Balanced`, `Mirror Quiet`, `Chatter Tuned`) and save the chosen candidate with `save_program`.
6. **Optional Full Simulator Dress Rehearsal (simulator-only):** Switch the simulator to `configure_simulator_faults(profile: "carvera-air", time_scale: 25, saw_cut_ripple_mm: 0.4)` to dry-run multi-tool jobs, probing, `inject_simulator_fault`, and `power_cycle_simulator` recovery before touching physical stock.
