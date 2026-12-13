---
name: cncdeck-postrun
description: Analyze completed CNCdeck machining runs from flight telemetry and acoustic chatter FFT data, calibrate empirical cutting physics keyed by physical tool fingerprint, and generate faster or quieter next-run programs. Activate whenever reviewing a completed cut, tuning feeds/speeds/DOC from real machine load data, or updating learned cutting calibrations.
---

# CNCdeck Post-Run Analysis & Closed-Loop Optimization

This skill defines the agent-in-the-loop workflow for turning real Carvera Air machining runs into calibrated cutting physics and safer, faster, or quieter next-run G-code.

## Core Principles

1. **Key calibrations by physical tool geometry — NEVER by tool slot number.**
   Tool libraries get renumbered and edited. Every learned calibration in CNCdeck is keyed by `(material, tool_signature)` where:
   `tool_signature = <kind>:d<diameter_2dp>:f<flutes>:<tool_material>[:r<corner_radius>][:a<tip_angle>]`
   (e.g., `endmill:d6.35:f3:carbide`), plus `reference_stickout_mm` so cantilever force limits scale by `(L_ref / L_cur)^3` whenever stickout changes.
2. **CNCdeck's SQLite database is the system of record for `.nc` programs.**
   Use `list_programs`, `get_program`, and `save_program` (or HTTP `GET /jobs/{id}/program`, `POST /jobs/prepare`). These work 100% offline and while cutting — the mill SD card is staged just-in-time on job start.
3. **Asymmetric damping on physics updates.**
   - When real cutting ran *lighter* than predicted (`headroom_abundant`), step `kc11_scale` downward conservatively (never dropping below `0.72 × previous_scale` in one run — roughly a 1.35×–1.40× feed increase per iteration).
   - When real cutting hit *chatter*, *RPM droop*, or *high spindle load* (`chatter_limited` / `spindle_load_limited`), tighten `kc11_scale`, `max_force_n`, `max_deflection_mm`, and `avoid_chatter_hz` immediately.
4. **Zero warnings before saving a revised program.**
   Every tuned program must pass `simulate_cut` with zero errors/warnings (`rapid_into_uncut_stock`, `through_cut_into_parallels`, `excessive_plunge_rate`, `steep_tight_helix`, `corner_engagement_spike`, `spindle_power_limit`, `excessive_deflection`).
5. **Empirical Carvera Air telemetry rules.**
   - Carvera retains `S[1]` (`target_rpm`) after `M5` while `PWM == 0.000`—never treat `PWM == 0` moves as cutting load or RPM droop.
   - Exclude the ~1.5 s spindle spin-up surge (`PWM = 0.90`) from peak-load and `kc11_scale` estimates; prefer full-stock cuts (not sliced `0.05 mm` skim continuations simulated against unmachined stock) when updating `kc11_scale`.
   - Empirical free-air PWM baselines on our Carvera Air: `7k RPM ≈ 0.40`, `10k RPM ≈ 0.58`, `12k RPM ≈ 0.70`.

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
- `list_cutting_calibrations` (or resource `cncdeck://calibrations`) → inspect existing calibrations for this material and tool signature.
- `get_flight_media(job_id)` / `export_job_debug_bundle(job_id)` → inspect recorded spindle-gated webcam `video.mp4`, 16 kHz mono microphone `audio.wav` (with exact cutting-segment timestamp offsets), or export the full job debug bundle `.zip` containing G-code, telemetry, analysis, checkpoints, video, and WAV audio.
- Optionally `list_visual_checkpoints` → visually inspect chips, surface finish, or built-up edge from shop camera snapshots.

### 2. Diagnose Each Operation's Bottleneck

Classify every operation before deciding where to intervene:

| Bottleneck | Signature | Primary Action |
|---|---|---|
| `headroom_abundant` | P95 load < 35%, peak chatter < 25, RPM droop < 5% | Accept conservatively damped `kc11_scale` proposal via `upsert_cutting_calibration`, then re-run `optimize_gcode_feeds` (`use_learned_calibration: true`) — or raise CamCraft stepdown/stepover if already at max chip load. |
| `chatter_limited` | Peak chatter index >= 40 or auto-nudges fired | Record `avoid_chatter_hz` + tightened `max_force_n`/`max_deflection_mm` via `upsert_cutting_calibration`. Shift spindle RPM to one of `suggested_rpms` (away from tooth-passing harmonics), shorten stickout if possible, or reduce radial engagement (WOC) in CamCraft. |
| `spindle_load_limited` | Peak load >= 75% or RPM droop >= 12% | Raise `kc11_scale` immediately via `upsert_cutting_calibration`, then run `optimize_gcode_feeds` (`use_learned_calibration: true`) to cap high-load passes, or reduce DOC/WOC in CamCraft. |
| `engagement_spike` | Hotspots concentrated at inner corners (>105° engagement) | Run `optimize_gcode_feeds` with `target_engagement_deg: 95` or switch CamCraft roughing to adaptive clearing / add corner relief fillets. |
| `balanced` | P95 load 35–70%, low chatter, negligible droop | Keep calibration as-is (`sample_count` / `confidence` can still be updated). |

### 3. Persist Validated Calibration Updates

Review `proposed_calibrations` carefully before saving:
- Check `observed_samples` and `confidence` (`low` < 15 samples: ask the operator or apply a smaller step; `medium`/`high`: safe to apply within the asymmetric damping band).
- Confirm `tool_signature` and `reference_stickout_mm` match the physical cutter that actually ran.
- Call `upsert_cutting_calibration` with the vetted parameters and clear `notes` referencing the `source_job_ids`.

### 4. Generate & Verify the Tuned Next-Run Program

**Path A — Feed-Rate & Corner Re-Optimization (fast, preserves toolpath geometry):**
1. Call `optimize_gcode_feeds` with `program_id: "<job_id>"`, `use_learned_calibration: true`, and appropriate `max_feed_scale` (typically `1.40`–`1.60` when stepping up from conservative first cuts).
2. Inspect `chatter_advisories`, `time_delta_percent`, and `after_sim.warning_counts`.
3. If `chatter_advisories` flags an RPM resonance, update the `S<rpm>` commands (or adjust RPM in CamCraft) to one of the suggested harmonic-clear RPMs and re-verify.

**Path B — CamCraft Toolpath Re-Generation (when DOC, WOC, ramp, or tool selection is the real lever):**
1. If CutSim shows chip load is already near ceiling while spindle load is still < 30%, feeding faster alone risks chip-load warnings — instead, increase axial DOC or stepover in CamCraft using the calibrated tool limits, re-post G-code, and run `optimize_gcode_feeds(use_learned_calibration: true)`.

**Final Verification & Storage:**
1. Run `simulate_cut` on the candidate program with `use_learned_calibration: true` and verify `warning_counts` is empty (`0` errors, `0` warnings) and CAD diff (if target mesh is loaded) has `0` gouges.
2. Store the verified program directly into CNCdeck's DB via `save_program(name: "<part>_tuned_v2.nc", program: ...)`.
3. Present a concise before/after summary to the operator:
   - What the telemetry & acoustics showed per operation (predicted vs. measured).
   - Which tool-signature calibrations were updated (and why).
   - Cycle time delta, peak force/power/deflection before vs. after, and any CamCraft or RPM recommendations.
