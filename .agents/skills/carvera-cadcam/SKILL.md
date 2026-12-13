---
name: carvera-cadcam
description: Design, program, verify, and finish aluminum and metal parts for the Makera Carvera Air using SolidCraft, CamCraft, and CNCdeck. Activate whenever creating CAD features, generating or post-processing CAM toolpaths, checking tool stickout/clearance, planning Op 1 -> Op 2 flips, or tuning surface finish (ball-nose 3D, engraving, chamfers, threadmilling) for the Carvera Air.
---

# Carvera Air + CNCdeck CAD/CAM Machining Skill

Empirical rules, safety checks, and surface-finish recipes proven on 6061-T6 aluminum with the Makera Carvera Air (`200 W` brushless spindle, closed-loop steppers, vacuum-only chip evacuation) and SMW ModVise workholding.

---

## 1. Machine Envelope & Empirical Spindle Baseline

- **Spindle power envelope:** `200 W` brushless DC spindle (closed-loop speed control).
  - Empirical no-load PWM baseline on our Carvera Air:
    - `7,000 RPM` → `PWM ≈ 0.40`
    - `10,000 RPM` → `PWM ≈ 0.58`
    - `12,000 RPM` → `PWM ≈ 0.70`
  - Exclude the ~1.5 s spin-up surge (`PWM = 0.90`) when evaluating steady-state load.
  - Normal aluminum cutting stays cool (`28–35 °C` spindle temp).
- **Closed-loop stall behavior:** Axis/spindle stalls trigger a latched **`H:41`** alarm that does not clear with `$X` or `M999` and requires a physical power-cycle (verify the bit turns freely by hand while powered off, then `$H` homes Z straight up first).
- **Workholding orientation:** Always clamp the long side of stock in the SMW ModVise (`Width X`, `Length Y`, `Height Z`), and never fudge physical tool stickout in the tool library—cap/split deep features across Op 1 and Op 2 instead.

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

Never run an unpecked tight helical bore deep into aluminum without flood/air-blast—chips pack solid and stall the axis (`H:41`).

1. **Minimum hole-to-tool diameter ratio:** Require **`D_hole ≥ 1.25 × D_tool`** (`orbit_radius ≥ 0.15 × D_tool`) for unpiloted helical boring. For tight tap drills (e.g., `3.30 mm` M4 tap hole with a `3.175 mm` bit = `0.0625 mm` radial gap), **pilot-drill first** or use short `0.50 mm` chip-clearing pecks at `F100`.
2. **Check true 3D helix ramp angle, not just Z-pitch:**
   - Compute `ramp_deg = atan(pitch_per_rev / (2 · π · R_orbit))`.
   - Keep `ramp_deg ≤ 3–5°` in 6061 aluminum (a `0.10 mm` pitch on a `0.0625 mm` orbit is a **14.3°** vertical plunge!).
3. **Mandatory chip-clearing peck retracts:** Whenever blind hole depth exceeds **`2 × D_tool`** (`> 6.35 mm` for `1/8"`), retract fully above `Z = 0` (`Z = +2.0 mm`) every **`1.5–2.0 mm`** so the shop vacuum pulls chips out of the bore.
4. **Peck drilling (`T40` #40 carbide drill):** `0.75 mm` full chip-clearing pecks retracting above the faced top at **`S7000 F90`** cut effortlessly (`PWM 0.40–0.42`).
5. **Preflight check:** Run CutSim (`simulate_cut`) and verify **`warning_counts["steep_tight_helix"] == 0`**.

---

## 4. Surface Finish & Cosmetic Recipes (Solve It on the Mill!)

### 3D Ball-Nose Mirror Finish (`T20` 1/8" 2F Ball Nose)
- **Leave real finishing stock:** Roughing (`T11`) must leave **`0.15–0.25 mm`** on 3D surfaces so the finishing ball nose takes a clean continuous chip (leaving `< 0.05 mm` risks skipping over roughing ridges).
- **Climb-only constant-scallop passes:** Use **100% climb milling** (same direction on every Z-slice, fast return in air outside the wall—never zig-zag conventional+climb on visible curved faces!).
- **Scallop target:** Keep surface step **`ds ≤ 0.075–0.080 mm`** on `R = 1.5875 mm` → theoretical cusp height `ds² / (8 · R) ≤ 0.45–0.50 µm` (glassy smooth to fingertip!).
- **Analytic arcs:** Use true **`G2`/`G3`** circular arcs on spherical/cylindrical slices (zero polygon faceting, zero Smoothieware lookahead stutter) at `S12000 F750–850`.

### Curved-Rim & Perimeter Chamfers (`T32` 90° Chamfer Mill)
- Whenever a 3D curved relief (like a finger-grip hemisphere) intersects a flat top face, **don't leave an unchamfered crescent edge**—sweep a matching **`0.45–0.60 mm` × 45°** circular arc chamfer along the intersection curve, starting/ending cleanly outside the finished wall so it blends seamlessly into the perimeter chamfer.
- Always verify the exact finished wall coordinates from `Op1_Finish_Outer` before placing chamfer entry/exit points!

### Razor-Crisp Burr-Free Engraving + Top Face Sheen (`T31` + `T11`)
- A `30°` V-bit (`T31`) always pushes a tiny `~0.03–0.05 mm` raised micro-burr lip along aluminum lettering.
- **Two-step aerospace finish:**
  1. Engrave **`0.30 mm`** deep with `T31` (`S12000`)—always inspect the posted `.nc` to verify every text group emitted cutting points!
  2. Follow with a **`0.05 mm` (`2 thou`) single-direction climb skim-face** using **`T11`** (`1/4"` 1F ZrN, `3.0 mm` stepover, `S12000 F900`, lifting `1.0 mm` on return moves). Slices off 100% of the engraving burr, leaves `0.25 mm` crisp lettering, and gives the entire top face a uniform parallel machined sheen.

### Single-Form Threadmilling (`T50` M3, `T51` M4, `T52` M5)
- Proven 6061 parameters: **`S10000`** (`PWM 0.580` steady!), climb helical upward pass from bottom of thread (`M3`: `Z = -8.5 mm` below top; `M4`: `-10.5 mm`; `M5`: `-12.5 mm`).
- **Pre-unclamp rule:** Always **test-thread physical M3/M4/M5 screws while the part is still clamped on `G54`**! If any thread feels snug from aluminum springback, take a quick `+0.04 mm` pitch-diameter spring pass while `G54` is still exact.

---

## 5. Multi-Op Flip & Registration (Op 1 → Op 2)

1. **Design Op 1 for Op 2 datum transfer:** Cut the outer perimeter (`Op1_Finish_Outer`) and at least one primary circular through-bore (e.g., `Ø 20.00 mm`) **`0.50 mm` past finished part thickness** so they provide flat parallel clamping walls and an exposed through-bore datum as soon as Op 2 faces off the hat.
2. **Measure before clamping Op 2:** Record exact caliper total block height before flipping so Op 2 faces off the exact hat thickness to hit final part height dead-on.
3. **Two-stage Op 2 (`G55`):**
   - **Stage 2A (`T11`):** Clamp machined outer walls on parallels/vise step, locate rough `G55` XY (boss center on machined walls) + `Z = 0` on top of hat, and deck off the hat down to exact finished thickness (finishing with a `0.05 mm` single-direction climb pass) to expose the through-bore.
   - **Stage 2B (Precision re-zero):** Probe **Bore Center (`G55`)** inside the exposed `Ø 20.00 mm` through-bore + probe **`Z = 0`** on the freshly faced bottom surface (`±0.01 mm` Op 1 ↔ Op 2 registration!). Then break through any Op 1 collar-capped through-holes (`2–3 mm` shallow cut with `T1`) and chamfer all bottom edges (`T32`).

---

## 6. G-Code & CNCdeck Preflight Hygiene

- **Z-only first move:** Always start every program with a Z-only rapid (`G0 Z15.000`) before any XY motion.
- **Explicit XYZ after `M6`:** Always emit explicit `X`, `Y`, and `Z` on the first move after any `M6` tool change so CNCdeck's preflight path checker tracks 100% of moves (`geometry_complete: true`).
- **Sliced/continuation programs:** Convert any sub-`Z = 0` rapid approaches (`G0 ... Z<0`) entering previously machined pockets into feed-controlled `G1 ... F600` moves (and verify every following cutting move sets its own explicit `F`).
- **End-of-job clearance park:** Always end every program after `M5` by retracting and parking the gantry cleanly clear of the vise (e.g., `G0 Z45.000` → `G0 X130.000 Y90.000 Z45.000` in work coords for multi-tool programs, or `G53 G0 Z-2.000` → `G53 G0 X-2.000 Y-2.000` on single-tool programs).
- **Zero preflight blockers:** Always run `simulate_cut` and `POST /machining/jobs/{id}/review` and confirm `0` blockers and `0` `steep_tight_helix` / `holder_stock_overlap` / `rapid_into_uncut_stock` warnings before cutting metal.
