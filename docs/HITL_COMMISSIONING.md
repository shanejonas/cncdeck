# Carvera Air Hardware-in-the-Loop (HITL) Commissioning Guide

This runbook defines the step-by-step online commissioning sequence for CNCdeck on a physical **Makera Carvera Air (`CA1`)** running **Carvera Community Firmware `2.2.0c`** (`MACHINE_IP:2222`, framed protocol) with an SMW fixture plate + smooth-insert vise, an **EXT-port SSR shop vacuum** (`M851`/`M852`), a **wired 3D touch probe**, and a dedicated USB webcam + mic attached to a dedicated local host next to the mill (using `--camera-url avfoundation:0` and daemon-side `--audio-input avfoundation::0`).

> **Local Host Deployment**: Run `cncdeck serve` directly on a dedicated host next to the mill so daemon-side acoustic capture (`--audio-input`), live chatter auto-nudge (`M220`), and camera snapshots stay local to the enclosure USB webcam and work from any LAN browser or iPad over plain HTTP (no browser microphone prompt or HTTPS required). On macOS, grant **Microphone** and **Camera** permissions in **System Settings → Privacy & Security** to the host process (Terminal / `launchd` app or `sshd-keygen-wrapper` if launched over SSH); macOS returns `-120 dB` digital silence until Microphone permission is approved.

> **Strict Gate Rule**: Never skip a gate or advance to Gate N+1 if any check in Gate N fails or behaves unexpectedly. Keep one hand on the physical E-stop during every motion gate (H2–H6). Confirm no other controller (Carvera Community Controller / official app) is connected to `MACHINE_IP:2222` before starting CNCdeck.

---

## Gate H0 — Power-On & Stationary Read-Only Audit (Zero Motion)

**Prerequisites**: Offline validation (`./scripts/validate-offline.sh`) passes 100%. Collet empty, door closed, axes unobstructed. Do **not** pass `--live-jobs` or `--live-indication`.

1. Power on the Carvera Air.
2. Run a read-only framed stationary check:
   ```sh
   ./bin/cncdeck stationary-check --target MACHINE_IP:2222 --protocol framed
   ```
   Confirm model `CA1`, firmware `2.2.0c`, state `Idle`, unchanged coordinates, and `0 RPM`.
3. Capture a fresh private configuration snapshot and inspect `config.txt` for:
   - `soft_endstop.x_min`, `soft_endstop.y_min`, `soft_endstop.z_min` (confirm `-302 / -212 / -121` and note whether positive max limits are configured)
   - `switch.extendout.output_pin` and `auto_ext_out` (for EXT SSR vacuum interaction)
   - `stop_on_cover_open` (previously `false` on `2.2.0c`)
4. Start CNCdeck on the local host in read-only mode with the saved profile, local USB webcam, and daemon audio capture (optional `--audio-input avfoundation::0` or leave blank to pick the USB webcam mic from the UI dropdown):
   ```sh
   ./bin/cncdeck serve --listen 0.0.0.0:8080 --profile .cncdeck/air.json --camera-url avfoundation:0 --audio-input avfoundation::0
   ```
5. Verify in the Web UI (from a LAN browser or tablet at `http://HOST_LAN_IP:8080`): live status, TLO report agreement, enclosure camera snapshot, and `GET /camcraft/export` matching the real machine profile limits.

**Pass Criteria**: Coordinates identical before/after, zero motion commands sent, fresh private config backup (`0600`) saved, `.cncdeck/air.json` fingerprint verified.

---

## Gate H1 — Physical Inputs, EXT SSR Vacuum & Acoustic Baseline (Zero Axis Motion)

**Prerequisites**: Gate H0 passed. Machine `Idle`, spindle OFF, collet empty.

1. **Physical Input Transition Checks** (`#tools` → *Physical input checks*):
   - **Cover**: open → closed → open (record exact polarity)
   - **Emergency Stop**: press → release (verify alarm state & clear path)
   - **Wired Z Touchplate**: touch tip to clip → release
   - **Wired 3D Touch Probe**: plug into probe jack, deflect stylus gently → release (confirm probe input transition)
2. **EXT SSR Vacuum Commissioning** (`#machine` and `#pendant`):
   - Toggle EXT SSR ON (`M851 S100`) and OFF (`M852`).
   - Confirm physical SSR LED lights up, shop vacuum turns ON cleanly, `M852` turns it OFF, post-job cooldown timer stops vacuum after the configured delay, and pressing E-stop / Halt turns EXT output OFF.
3. **Visual Checkpoints** (`#machine` → *Visual Checkpoints*):
   - Capture a manual checkpoint from the enclosure webcam and confirm the thumbnail persists and renders cleanly.
4. **Acoustic Chatter Baseline** (`#machine` → *Acoustic Chatter FFT Monitor*):
   - Select the attached USB webcam mic from the audio input dropdown (or use the `--audio-input` default), click **Start Capture**, and verify the daemon-streamed FFT ambient noise floor reads `Stable` (Chatter Index `< 20`) from a remote browser on the LAN.

**Pass Criteria**: All 4 physical inputs pass open/closed/open checks, EXT SSR switches cleanly on `M851`/`M852`, enclosure webcam checkpoint saves, daemon acoustic capture & ambient noise floor verified over LAN.

---

## Gate H2 — Homing, Low-Speed Jogging, Overrides, Spindle Telemetry & Halt Latency (Empty Collet)

**Prerequisites**: Gate H1 passed. Clear table completely, collet empty. Restart daemon with `--live-jobs --autonomy propose`. Hand on E-stop.

1. **Homing**: Run `$H` from CNCdeck; verify smooth homing and updated machine coordinates.
2. **Incremental Jogs**: Jog `0.1 mm` → `1.0 mm` → `5.0 mm` in `+X/-X/+Y/-Y/+Z/-Z` from `#machine` and `#pendant`; confirm every physical axis direction matches CNCdeck.
3. **Halt Responsiveness**: Start a slow `50 mm` jog (`F200`) in open space and press **Halt** mid-move; verify immediate stop, clean state transition, and re-verification prompt before resuming.
4. **Spindle Ramp & Live Telemetry**: Command `M3 S3000` → `S6000` → `S12000` → `M5` (empty collet); verify live `S:` actual RPM vs target RPM, spindle temperature readout, and streaming telemetry sparklines with zero false watchdog triggers. Verify **Acoustic Chatter FFT** tracks real spindle/bearing frequency.
5. **Feed & Spindle Overrides**: Test `M220 S75` / `S100` / `S125` and `M223 S80` / `S100`; confirm live override percentages update in status.
6. **Agentic MCP Live Approval**: With autonomy at `propose`, send one MCP `manual_jog` (`X +1.0 mm`); confirm it blocks until operator clicks **Approve & execute** in `#agent`, then moves exactly `1.0 mm`.

**Pass Criteria**: Axis directions, soft limits, halt stop distance, live RPM/temp telemetry, overrides, and MCP approval gate all behave as expected.

> **Observed on `CA1` (`2.2.0c`, Gates H0–H2 Passed)**:
> - `config.txt` sets `soft_endstop.* = -302 / -212 / -121`, `stop_on_cover_open = false`, and `ca1_ext_control_as_vacuum = true`.
> - Physical E-stop immediately cuts 24 V EXT vacuum power in hardware, while Smoothieware keeps the software `G[4]` EXT flag latched (`100`) until `$X` + `M852` are sent.
> - Carvera Air wired 3D probe power is controlled by the `toolsensor` switch (`M831` ON / `M832` OFF; firmware also enables it automatically when `T999990` is active).
> - Firmware `2.2.0c` reports `State: Run` (with `F:0.0`) while the spindle is spinning via MDI; CNCdeck allows stationary spindle-only MDI (`M5`, `M3`/`M4` with `allow_spindle`) in that state.
> - Live Halt latency measured `11.6 ms` (`0.111 mm` overrun at `F200`).

---

## Gate H3 — SMW Fixed-Jaw Indication, 3D Probe Calibration & Metrology (3D Probe Mounted)

**Prerequisites**: Gate H2 passed. Mount SMW plate & vise (smooth inserts). Install and plug in the wired 3D touch probe. Re-confirm probe input triggers before starting motion. Keep probe feeds conservative (`F30–F60`).

1. **Fixed-Jaw Indication (`--live-indication`)**: Walk through `#workspace` → *Vise & Stock Setup* fixed-jaw indication twice; confirm repeatability (`≤ 0.02 mm` position, `≤ 0.05°` yaw).
2. **3D Probe Calibration (`#metrology`)**: Probe a known gauge ring or 1-2-3 block in X and Y; inspect effective ball diameter and XY runout; save calibration.
3. **General Probing & Skewed Stock**: Clamp a 6061-T6 scrap coupon slightly skewed (`~1°`); run `z_surface`, `xy_corner`, and **Skewed-Stock Angle** routine. Confirm measured angle matches physical check and record whether firmware `2.2.0c` applies `G10 L2 P1 R<angle>` or requires CNCdeck's host-side `RotateGCodeXY`.
4. **Z Surface Map**: Run a small `3×3` serpentine surface map (`search=5 mm`, `clearance=6 mm`, `feed=40 mm/min`) over a clamped flat plate and inspect the heatmap.

**Pass Criteria**: Repeatable probe contacts, zero false triggers or collisions, calibrated probe offsets saved, `G10 L2 R` firmware behavior documented in [HARDWARE.md](HARDWARE.md).

---

## Gate H4 — Dry Air-Cut & Mid-Job Recovery Drills (G54 Z0 Raised +30 mm Above Stock)

**Prerequisites**: Gate H3 passed. Export live CamCraft bundle via `cncdeck camcraft export --out-dir ./camcraft-live`, import into CamCraft, and post a short 2-tool test program (`T3` + `T5`). **Set G54 Z0 to +30 mm above stock top (air-cut only).**

1. Inspect the posted program in CNCdeck (`#program` → **Simulate in 3D →** `#simulate`), run 3D Cut Simulation + OptiPath + Job Review.
2. Start the air-cut job with **Auto-EXT Vacuum** ON:
   - Confirm EXT vacuum starts on job start (`M851`), pauses during the mid-job `M6`/`M490.2` tool-change wait (`M852`), and resumes after tool-swap confirmation.
3. Mid-job drills (in air):
   - Test **Pause → Resume**.
   - Test live **Feed Override (`M220`)** and **Spindle Override (`M223`)**.
   - Press **Halt** mid-program → open **Restart from Line** (via `#files` or clicking the 3D move in `#simulate`) → inspect reconstructed safe preamble → execute restart job in air.
4. Confirm flight recording is persisted and post-job EXT vacuum cooldown turns vacuum OFF after the configured timer.

**Pass Criteria**: Full 2-tool air-cut + pause/resume + halt/restart-from-line + EXT vacuum automation + flight recording all succeed with zero surprises.

---

## Gate H5 — First Real Chips & Physics Calibration (6061-T6 Aluminum)

**Prerequisites**: Gate H4 passed. Real `G54 Z0` probed on top of a clamped **6061-T6 aluminum** coupon in the SMW vise, enclosure webcam aimed at the vise (`--camera-url`). Use a conservative CamCraft program (`T3` 1/8" 2F flat carbide endmill) optimized via CNCdeck **OptiPath** (`max_cutting_force_n = 18 N`, `max_deflection_mm = 0.020`, `max_spindle_power_w = 150 W`).

1. Cut a pocket + circular boss + counterbore test coupon in **6061-T6 aluminum** while monitoring live **Acoustic Chatter FFT** (shop mic), **EXT SSR Vacuum** chip evacuation, **Visual Checkpoints** (enclosure webcam), and **Live Telemetry** (RPM droop & temperature).
2. Confirm smooth `G2`/`G3` arc interpolation, zero spindle stalls, and zero false watchdog stops.
3. Measure the finished coupon with calipers/micrometer AND run CNCdeck **First-Article Inspection (FAI)** with the 3D probe on the pocket & boss; verify `SuggestedRadialCompMM` agrees with physical measurements.
4. Compare real RPM droop and acoustics against CNCdeck's Kienzle power & deflection predictions; tune material cutting constants if needed.

**Pass Criteria**: Clean surface finish, dimensional accuracy within target tolerance, zero spindle stalls or false watchdog triggers, FAI matches caliper measurements.

---

## Gate H6 — Multi-Tool & Two-Sided Op 1 / Op 2 Production Dress Rehearsal

**Prerequisites**: Gate H5 passed.

1. Run a 2-tool Op 1 in 6061-T6 aluminum (e.g., `T3` flat endmill + `T7` chamfer or `T8` single-form threadmill) with mid-job `M6`/`M490.2` TLO measurement; verify Z step alignment between tools (`≤ 0.03 mm`).
2. Flip the stock 180° matching CNCdeck's **Op 2 Flip Preview**, re-probe Op 2 G54, and deck off the carrier hat to free the two-sided part.
3. Record commissioning results and anonymized `2.2.0c` protocol fixtures (`M851`/`M852`, `G10 L2 R`, `S:` RPM/temp telemetry, `M490.2`) into [HARDWARE.md](HARDWARE.md).

**Pass Criteria**: End-to-end CamCraft → CNCdeck → physical two-sided multi-tool aluminum part completed cleanly with documented evidence.
