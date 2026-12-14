---
name: cncdeck-postrun
description: Analyze completed CNCdeck machining runs from flight telemetry, vacuum-filtered spindle audio, and acoustic chatter FFT data; calibrate both the physical Machine Twin Fingerprint and per-tool cutting physics; and generate faster, quieter, gauntlet-verified next-run programs. Activate whenever reviewing a completed cut, filtering vacuum noise from cut audio, tuning feeds/speeds/DOC from real machine load data, running Pareto/stability-lobe optimization, or updating learned calibrations.
---

# CNCdeck Post-Run Analysis & Closed-Loop Digital Twin Optimization

This skill defines the agent-in-the-loop workflow for turning real Carvera Air machining runs into a calibrated Machine Twin Fingerprint, empirical per-tool cutting physics, vacuum-filtered acoustic diagnostics, and safer, faster, or quieter next-run G-code.

## Core Principles

1. **Key per-tool calibrations by physical tool geometry — NEVER by tool slot number.**
   Tool libraries get renumbered and edited. Every learned calibration in CNCdeck is keyed by `(material, tool_signature)` where:
   `tool_signature = <kind>:d<diameter_2dp>:f<flutes>:<tool_material>[:r<corner_radius>][:a<tip_angle>]`
   (e.g., `endmill:d6.35:f3:carbide`), plus `reference_stickout_mm` so cantilever force limits scale by `(L_ref / L_cur)^3` whenever stickout changes.
2. **Maintain the machine-level Physical Twin Fingerprint alongside tool calibrations.**
   Use `calibrate_machine_fingerprint` after new full-stock runs so CNCdeck's stability-lobe solver, Virtual FAI, Adversarial Gauntlet, Pareto optimizer, and live Shadow Twin all reflect the active machine's measured no-load PWM curve, thermal rate, and structural resonance modes (`cncdeck://twin/fingerprint`).
3. **CNCdeck's SQLite database is the system of record for `.nc` programs.**
   Use `list_programs`, `get_program`, and `save_program` (or HTTP `GET /jobs/{id}/program`, `POST /jobs/prepare`). These work 100% offline and while cutting — the mill SD card is staged just-in-time on job start.
4. **Asymmetric damping on physics updates.**
   - When real cutting ran *lighter* than predicted (`headroom_abundant`), step `kc11_scale` downward conservatively (never dropping below `0.72 × previous_scale` in one run — roughly a 1.35×–1.40× feed increase per iteration).
   - When real cutting hit *chatter*, *RPM droop*, or *high spindle load* (`chatter_limited` / `spindle_load_limited`), tighten `kc11_scale`, `max_force_n`, `max_deflection_mm`, and `avoid_chatter_hz` immediately.
5. **Zero warnings + Gauntlet check before saving a revised program.**
   Every tuned program must pass `simulate_cut` with zero critical warnings (`rapid_into_uncut_stock`, `through_cut_into_parallels`, `excessive_plunge_rate`, `steep_tight_helix`, `corner_engagement_spike`, `spindle_power_limit`, `excessive_deflection`) and pass `run_adversarial_gauntlet`.
6. **Carvera Air telemetry integrity rules.**
   - Hard ESC ceiling is **`max_spindle_pwm = 0.90`** (headroom is `0.90 - base_pwm(rpm)`, not `1.0 - base_pwm`). Read the active machine's calibrated no-load PWM curve and structural modes from `get_machine_fingerprint`.
   - Stock Carvera Air firmware sets `spindle.control_smoothing 2.5` (a 2.5 s LPF inside the spindle PID), so a sudden stall can trip hardware `H:41` before `PWM:` spikes — treat CNCdeck's ~50 ms acoustic RPM tracker and live Shadow Twin (`get_shadow_twin`) as the early overload signal.
   - Carvera retains `S[1]` (`target_rpm`) after `M5` while `PWM == 0.000` — never treat `PWM == 0` moves as cutting load or RPM droop.
   - Exclude the BLDC spin-up surge (`PWM = 0.90`) and post-`M6` RPM overshoot tail (typically `~3–4 s` until RPM settles within `±3%` of target) from peak-load, Shadow Twin, and `kc11_scale` estimates.
   - Treat continuation cuts on already-machined stock (`predP95W > 250 W` on solid stock while measured P95 load is `< 25%`) as invalid for downward `kc11_scale` shifts and solid-stock `max_force_n`/`max_deflection_mm` tightening, while still extracting valid acoustic resonance frequencies (`avoid_chatter_hz`) after filtering integer tooth-pass harmonics (`k · f_tooth`) and quiet free-air stepper whine.
   - Watch for `stock_origin_mismatch` warnings in `analyze_flight_recording`: if `WorkOrigin` in `/workspace` does not match the job's `G54`/`G55` datum (e.g., corner vs. center), CNCdeck intentionally skips `kc11_scale` proposals while still reporting empirical load, droop, and chatter metrics.

---

## Step-by-Step Workflow

### 1. Gather Evidence from the Completed Run

Run these read-only MCP tools (or equivalent HTTP endpoints):
- `list_flight_recordings` → find the target `job_id`.
- `analyze_flight_recording(job_id)` (HTTP `GET /telemetry/recordings/{job_id}/analysis`) → returns:
  - `summary`: runtime, median/P95/peak spindle load %, peak `delta_pwm`, max RPM droop %, spindle temp rise °C, peak chatter index, dominant chatter Hz, watchdog alert count, auto-nudge count.
  - `operations`: per-operation (`(Op...)` / tool segment) predicted CutSim power/force/deflection/MRR vs. measured load/droop/chatter, `empirical_load_pct_per_watt`, `implied_kc11_scale`, `bottleneck`, and `recommendation`.
  - `hotspots`: top 12 NC lines ranked by load, droop, or chatter severity (with exact G-code line text, predicted engagement/power, and measured load/chatter).
  - `proposed_calibrations`: ready-to-review `CuttingCalibration` proposals keyed by `tool_signature` with `suggested_rpms` and `estimated_feed_multiplier`.
- `get_machine_fingerprint` (or resource `cncdeck://twin/fingerprint`) & `list_cutting_calibrations` (or `cncdeck://calibrations`) → inspect the machine's current physical dynamics model and per-tool calibrations.
- `get_flight_media(job_id)` → inspect recorded webcam `video.mp4`, raw microphone `audio.wav`, and filtered playback URLs (`filtered_audio_url`, `filtered_video_url`).
- `filter_flight_audio(job_id, segment, include_video)` → synthesize/cache the vacuum-filtered spindle WAV (and optionally remuxed MP4) using harmonic-protected spectral subtraction, returning the cached path and measured vacuum attenuation in dB so you or the operator can inspect cutting sound cleanly without shop-vac masking.
- `export_job_debug_bundle(job_id)` → export the full `.zip` archive (G-code, telemetry, analysis, checkpoints, video, WAV).
- Optionally `list_visual_checkpoints` → visually inspect chips, surface finish, or built-up edge from shop camera snapshots.

### 2. Diagnose Each Operation's Bottleneck

Classify every operation before deciding where to intervene:

| Bottleneck | Signature | Primary Action |
|---|---|---|
| `headroom_abundant` | P95 load < 35%, peak chatter < 25, RPM droop < 5% | Accept conservatively damped `kc11_scale` proposal via `upsert_cutting_calibration`, then run `optimize_pareto_gcode` (or `optimize_gcode_feeds` with `use_learned_calibration: true`) — or raise CamCraft stepdown/stepover if already at max chip load. |
| `chatter_limited` | Peak chatter index >= 40 or auto-nudges fired (or localized single-op chatter spikes >= 25 near a calibrated structural mode) | Run `calibrate_machine_fingerprint`, then `predict_stability_lobes(tool_number, material)` to pick a chatter-free RPM pocket away from structural modes. Record `avoid_chatter_hz` + tightened `max_force_n`/`max_deflection_mm` via `upsert_cutting_calibration`, shorten stickout if possible, split radial depth, or reduce WOC. |
| `spindle_load_limited` | Peak load >= 75% or RPM droop >= 12% | Raise `kc11_scale` immediately via `upsert_cutting_calibration`, then run `optimize_pareto_gcode` / `optimize_gcode_feeds` (`use_learned_calibration: true`) to cap high-load passes, or reduce DOC/WOC in CamCraft. |
| `engagement_spike` | Hotspots concentrated at inner corners (>105° engagement) | Run `optimize_pareto_gcode` or `optimize_gcode_feeds` (`target_engagement_deg: 95`), or switch CamCraft roughing to adaptive clearing / add corner relief fillets. |
| `balanced` | P95 load 35–70%, low chatter, negligible droop | Keep calibration as-is (`sample_count` / `confidence` can still be updated). |

### 3. Persist Validated Calibrations & Refresh Machine Fingerprint

1. Call `calibrate_machine_fingerprint` after new full-stock runs to update the machine's no-load PWM curve, peak thermal profile, and structural resonance modes across all recordings.
2. Review `proposed_calibrations` (and any empirically observed single-op chatter frequencies) carefully before saving:
   - Check `observed_samples` and `confidence` (`low` < 15 samples: ask the operator or apply a smaller step; `medium`/`high`: safe to apply within the asymmetric damping band).
   - Confirm `tool_signature` and `reference_stickout_mm` match the physical cutter that actually ran.
   - Call `upsert_cutting_calibration` with the vetted parameters and clear `notes` referencing the `source_job_ids`.

### 4. Generate, Stress-Test & Verify the Tuned Next-Run Program

**Path A — Pareto Multi-Objective + Stability-Lobe Optimization (recommended default):**
1. Call `predict_stability_lobes(tool_number, material)` for each roughing/finishing tool to verify chatter-free RPM pockets.
2. Call `optimize_pareto_gcode(program_id: "<job_id>", enable_rpm_tuning: true)` to compare all 4 Pareto candidates (`Fastest Safe`, `Balanced`, `Mirror Quiet`, `Chatter Tuned`) on cycle time, peak force/power/deflection, and stability margin.
3. For surgical single-policy feed shaping without RPM changes, `optimize_gcode_feeds(program_id: "<job_id>", use_learned_calibration: true, max_feed_scale: 1.45)` remains available.

**Path B — CamCraft Toolpath Re-Generation (when DOC, WOC, ramp, or tool selection is the real lever):**
1. If CutSim shows chip load is already near ceiling while spindle load is still < 30%, feeding faster alone risks chip-load warnings — instead, increase axial DOC or stepover in CamCraft using the calibrated tool limits and stability-lobe RPMs, re-post G-code, and run `optimize_pareto_gcode`.

**Final Pre-Flight Verification & Storage:**
1. Run `simulate_cut` on the chosen candidate with `use_learned_calibration: true` and verify `warning_counts` is clean and CAD diff (if loaded) has `0` gouges.
2. Run `run_adversarial_gauntlet(program: ...)` to verify all 7 perturbation scenarios (tall saw-cut stock, skewed stock, runout, TLO drift, chip-packing helix stress, mid-job Restart-from-Line).
3. For tight-tolerance bores/heights/walls, run `run_virtual_fai(program: ..., features: ...)` to check predicted mean, 95% CI, and pass probability before cutting metal.
4. Store the verified program in CNCdeck's DB via `save_program(name: "<part>_tuned_v2.nc", program: ...)`.
5. During live execution, monitor `get_shadow_twin` (or `cncdeck://twin/shadow`) to catch unexpected load/RPM drift (`in_sync` → `minor_drift` → `diverging`) early.
6. For offline watchdog/recovery regression tests on the simulator, use `replay_flight_recording(job_id, speed)` and `inject_simulator_fault` (simulator-only).
7. Present a concise before/after summary to the operator: telemetry & acoustics findings, fingerprint/calibration updates, Pareto trade-off chosen, Gauntlet/Virtual FAI results, and any CamCraft or RPM recommendations.
