# Agentic Control, MCP, and Machining CLI

CNCdeck exposes an MCP (Model Context Protocol) server, a five-level agent autonomy policy, a human-in-the-loop approval queue, a persistent tool library, general probing routines, live overrides, single-line MDI, multi-operation setup sheets, and shop camera snapshots. Every capability is available through the HTTP API, the web interface, the `cncdeck` CLI, and MCP.

Hardware access remains **stationary by default**. Agent autonomy sits on top of the daemon's hardware capability (`stationary-read-only`, `stationary-storage`, `fixed-jaw-indication`, `machining`, or `simulator`): raising the autonomy level never grants physical motion permissions that were not enabled on `cncdeck serve`.

## Autonomy Levels and Permission Matrix

The active autonomy policy is stored in SQLite and defaults to `propose`. Set an initial level at startup with `--autonomy`, or update it at runtime from the web UI, `PUT /autonomy`, or `cncdeck autonomy set`.

```sh
cncdeck serve --profile PATH/air.json --live-jobs --autonomy propose
cncdeck autonomy show
cncdeck autonomy set --level supervised_probe --max-jog 5 --allow-feed-override=false --allow-mdi=false
```

| Action Class | `observe` | `propose` (default) | `supervised_probe` | `supervised_run` | `autonomous` |
| --- | --- | --- | --- | --- | --- |
| Read (`get_status`, `get_readiness`, `get_workspace`, tool library, camera, etc.) | Allowed | Allowed | Allowed | Allowed | Allowed |
| Plan & Review (`inspect_gcode`, `preflight_*`, `review_*`, tool library & setup sheet edits) | Allowed | Allowed | Allowed | Allowed | Allowed |
| Upload / Stage (`prepare_job`) | Blocked | Allowed | Allowed | Allowed | Allowed |
| Manual Motion (`manual_jog`, `manual_home`, `manual_clear_alarm`, `manual_ext`) | Blocked | Approval | Allowed* | Allowed* | Allowed* |
| Probing (`run_jaw_sweep`, `probe_stock`, `run_general_probe`) | Blocked | Approval | Allowed | Allowed | Allowed |
| Set WCS (`set_g54`) | Blocked | Approval | Allowed | Allowed | Allowed |
| Job Start (`start_job`) | Blocked | Approval | Approval | Allowed | Allowed |
| Tool Change / Calibration (`prepare_tool`, `calibrate_tool`) | Blocked | Approval | Approval | Approval | Allowed |
| Feed / Spindle Override (`set_feed_override`, `set_spindle_override`) | Blocked | Approval | Approval unless `allow_feed_override` | Allowed by default (`allow_feed_override`) | Allowed by default (`allow_feed_override`) |
| Single-Line MDI (`run_mdi`) | Blocked | Blocked unless `allow_mdi` (then Approval) | Blocked unless `allow_mdi` (then Allowed) | Blocked unless `allow_mdi` (then Allowed) | Allowed by default (`allow_mdi`) |
| Firmware Maintenance | Blocked | Approval | Approval | Approval | Approval |

\* **Jog distance limit (`max_agent_jog_mm`)**: Defaults to `5.0 mm` (`25.0 mm` in `autonomous`, configurable from `0.1` to `25.0 mm`). In `supervised_probe`, `supervised_run`, and `autonomous`, any `manual_jog` request whose absolute distance exceeds `max_agent_jog_mm` is downgraded to require human approval.

Additional policy rules:

- **Fault auto-downgrade in `autonomous`:** Any machine `Alarm`, emergency halt, or watchdog safety hold/halt automatically steps `autonomous` down to `supervised_run` (resetting `allow_mdi=false` and clamping `max_agent_jog_mm <= 5.0 mm`). Normal machine power-offs / disconnects do not trigger a downgrade. Legacy `autonomous_sim` remains accepted on the simulator as a backwards-compatible alias and is rejected on physical hardware.
- **Policy flags:**
  - `allow_feed_override` defaults to `true` for `supervised_run` and `autonomous`, and `false` for all other levels.
  - `allow_mdi` defaults to `true` for `autonomous` and `false` for all other levels.
- **Human operators:** Actions initiated directly by a human operator (`human`, `web`, or `operator`) bypass the agent approval gate and remain subject to standard controller capability, confirmation, and machine-state checks.
- **Emergency stop and job controls:** `halt_machine`, `pause_job`, `resume_job`, and `cancel_job` are always callable via MCP so an agent or operator can stop or pause the machine immediately without waiting for approval.

## Connecting MCP Clients

CNCdeck implements JSON-RPC 2.0 MCP (protocol versions `2025-03-26` and `2024-11-05`) over two transports.

### 1. Streamable HTTP (`POST /mcp`)

Every running `cncdeck serve` daemon exposes `POST /mcp` on its HTTP listener:

- Send one JSON-RPC 2.0 request per `POST /mcp` body (up to 16 MiB).
- Notifications (messages without an `id`) return `HTTP 202 Accepted` with an empty body.
- When the daemon is started with `--require-api-token`, include `Authorization: Bearer <CNCDECK_API_TOKEN>`.

### 2. Stdio Transport (`cncdeck mcp`)

For MCP clients that launch a local stdio subprocess:

- **Proxy to a running daemon** (recommended for live hardware or shared web UI visibility):
  ```sh
  cncdeck mcp --url http://127.0.0.1:8080
  ```
  Set `CNCDECK_API_TOKEN` in the environment if the daemon requires bearer authentication.

- **Standalone embedded simulator** (no separate daemon required; uses an in-memory SQLite database unless `--db` is provided):
  ```sh
  cncdeck mcp --simulator --autonomy autonomous
  ```
  Optional flags: `--db PATH` to persist state and `--camera-url URL` for snapshot testing.

Example MCP client configuration (`claude_desktop_config.json` or similar):

```json
{
  "mcpServers": {
    "cncdeck": {
      "command": "/path/to/cncdeck",
      "args": ["mcp", "--url", "http://127.0.0.1:8080"],
      "env": {
        "CNCDECK_API_TOKEN": "optional-token"
      }
    }
  }
}
```

### MCP Resources and Tools

CNCdeck exposes 8 read-only JSON resources:

- `cncdeck://status` — connection state, machine coordinates, and active autonomy level
- `cncdeck://readiness` — homing, lid, probe/tool-setter, E-stop, blockers, and structured diagnostics
- `cncdeck://workspace` — fixture plate, vise jaws, stock geometry, and work origin
- `cncdeck://tool-library` — saved cutter and probe definitions
- `cncdeck://autonomy` — current autonomy policy
- `cncdeck://approvals` — agent approval proposals
- `cncdeck://setup-sheets` — multi-operation setup sheets
- `cncdeck://jobs` — prepared, active, and historical jobs

Exposed MCP tool groups:

- **Read:** `get_status`, `get_readiness`, `get_tools_state`, `get_workspace`, `list_tool_library`, `get_autonomy`, `list_approvals`, `list_setup_sheets`, `list_jobs`, `get_job`, `get_operation`, `get_camera_snapshot`
- **Plan & Review:** `inspect_gcode`, `preflight_workspace`, `preflight_machine`, `search_jaw_placements`, `review_jaw_sweep`, `review_stock_probe`, `review_general_probe`, `review_job`
- **Library, Setup Sheets & Staging:** `upsert_tool`, `delete_tool`, `save_setup_sheet`, `update_setup_operation`, `prepare_job`
- **Motion & Actuation (policy-checked):** `manual_jog`, `manual_home`, `manual_clear_alarm`, `manual_ext`, `prepare_tool`, `calibrate_tool`, `run_jaw_sweep`, `probe_stock`, `set_g54`, `run_general_probe`, `start_job`, `set_feed_override`, `set_spindle_override`, `run_mdi`
- **Safety Controls (always available):** `halt_machine`, `pause_job`, `resume_job`, `cancel_job`

## Human-in-the-Loop Approval Flow

When an MCP tool call requests an action whose policy decision is **Approval Required**, CNCdeck does not execute it. Instead, it persists a `pending` proposal, publishes an `approval_created` SSE event, and returns a structured response:

```json
{
  "status": "approval_required",
  "code": "APPROVAL_REQUIRED",
  "reason": "action start_job requires human operator approval in propose mode",
  "level": "propose",
  "proposal": { "id": "...", "state": "pending", "title": "...", "expires_at": "..." },
  "message": "Pending human operator approval in CNCdeck UI or CLI"
}
```

Proposal lifecycle:

- States: `pending` -> `approved` -> `executing` -> `completed` or `failed` (or `rejected` / `expired`).
- Default lifetime is **10 minutes** (maximum 24 hours). Pending proposals expire automatically once `expires_at` passes.
- Pending proposals survive daemon restarts. Proposals that were mid-execution when a daemon stopped are marked `failed` with an unknown-outcome message and are never replayed automatically.
- Operators inspect and decide proposals in the web UI **Approvals** inbox or via CLI:

```sh
cncdeck approvals list --state pending
cncdeck approvals show PROPOSAL_ID
cncdeck approvals approve --by "alice" --note "verified setup" PROPOSAL_ID
cncdeck approvals reject --by "alice" --note "re-check clearance" PROPOSAL_ID
```

Approving a proposal immediately dispatches its recorded action through the controller's built-in executor with idempotency key `approval:<id>` and records the resulting `execution_record_id`.

## Tool Library (`tool-library` / `crib`)

The tool library stores cutter and probe geometry in SQLite so job review and workspace preflight can check swept cutter and holder clearance instead of relying on tool-tip coordinates alone.

- Built-in probe entries **T0** (Wired Z Probe) and **T999990** (3D XYZ Probe) are seeded by default and cannot be deleted.
- Cutters use numbers **1–99**.
- Valid tool kinds: `endmill`, `ballnose`, `chamfer`, `drill`, `facemill`, `vbit`, `engraver`, `threadmill`, `probe_3d`, `probe_z`.
- Valid materials: `carbide`, `hss`, `diamond`, `steel`, `ceramic` (or empty).
- Validation ranges: `diameter_mm` 0.05–50, `flute_length_mm` 0–100, `stickout_mm` 0.5–150, `flutes` 0–12, `corner_radius_mm` 0–25, `pitch_mm` 0–25, `pitch_min_mm` 0–25 (must not exceed `pitch_mm`), `tip_angle_deg` 0–180, `holder_diameter_mm` 1–80, `holder_length_mm` 1–150.
- Calibrating a tool automatically records `last_measured_tlo_mm` and `last_calibrated_at`; completed jobs accumulate `usage_seconds` and `job_count`.

```sh
cncdeck tool-library list            # alias: cncdeck crib list
cncdeck tool-library show 3
cncdeck tool-library set 3 \
  --name "1/8 2FL Flat Endmill" --kind endmill \
  --diameter 3.175 --stickout 18 --flute-length 12 --flutes 2 \
  --holder-diameter 16 --holder-length 25 --material carbide
cncdeck tool-library set 7 \
  --name "M6 Single-Form Threadmill" --kind threadmill \
  --diameter 4.5 --stickout 22 --flute-length 14 --flutes 3 \
  --pitch 1.0 --pitch-min 0.5 --tip-angle 60 --single-form \
  --holder-diameter 16 --holder-length 25 --material carbide
cncdeck tool-library delete 3
cncdeck tool-library import tools.csv --mode merge --numbering by_kind --auto-assign
cncdeck tool-library import "Makera O Flute Bits.tools" --mode merge --numbering by_kind --auto-assign
cncdeck tool-library export --format json --out my-tools.json
cncdeck tool-library export --format camtools --out my-tools.camtools
cncdeck tool-library export --format csv --out my-tools.csv
```

Bulk import (`POST /tool-library/import`, CLI `cncdeck tool-library import`, MCP `import_tool_library`) auto-detects **CNCdeck JSON**, **CamCraft `.camtools`**, **Fusion 360 `.tools`** (ZIP or JSON, converting inches to mm and Fusion half-angles `TA × 2`), and **CSV** (up to 4 MiB / 99 cutters). Supported numbering modes are `preserve`, `by_kind` (decade ranges `T1–T9` primary endmills, `T10–T19` >4 mm roughers/facemills, `T20–T29` ballnose, `T30–T39` chamfers/V-bits, `T40–T49` drills, `T50–T59` threadmills, `T60–T79` PCB/micro tools, `T80–T99` specialty), and `sequential`. Built-in probes (`T0`, `T999990`) are never deleted or overwritten by bulk imports.

## Multi-Tool Jobs and Arc/Helix Clearance

### Multi-Tool Job Workflow on Carvera Air

Because the Carvera Air uses manual collet tool changes with a fixed tool-length setter:

1. Put each tool change on its own `M6 Tn` or `Tn M6` line (`T1–T99`).
2. Include `M5` before every `M6` following an `M3`/`M4` spindle start, and `M5` after the last spindle start.
3. Prepare and calibrate the program's initial cutter before uploading or starting the job (`cncdeck machining tool prepare 1 --confirm`, then `cncdeck machining tool confirm` after installing the cutter).
4. During program preparation, CNCdeck rewrites any standalone `M6 Tn` whose tool already matches the active tool (the initially loaded tool or a consecutive section repeating the same tool) to `Tn` so the machine does not pause redundantly for an unchanged cutter.
5. Every remaining `M6 Tn` that switches to a different tool stays in the uploaded program. When the firmware reaches a mid-job tool change, it pauses for the operator to swap cutters; confirming with `cncdeck machining tool confirm` (or the web UI) resumes and runs the firmware's tool-setter measurement (`M490.2`).

### Arc and Helix Clearance Checking

Workspace preflight, offline G-code inspection, and `cncdeck machining job review` inspect straight moves and circular/helical `G2`/`G3` arcs in `G17` (XY), `G18` (XZ), and `G19` (YZ) planes:

- Arcs are sampled into chords with at most **0.05 mm** radial sagitta (minimum 4 segments, maximum 512 segments per arc).
- When tools are defined in the Tool Library, each move is checked using the swept cutter and holder cylinder (`diameter_mm`, `stickout_mm`, `holder_diameter_mm`, `holder_length_mm`) for that move's active tool number.
- Rapids (`G0`) are checked against modeled fixtures and stock (with placement uncertainty); cutting feeds are checked against fixtures and holder clearance. Stock material removal is not simulated.

## General Probing Routines

Beyond the built-in fixed-jaw and four-contact stock workflows, CNCdeck supports five composable probing routines across `G54`–`G59`:

| Routine | Purpose | Required Extra Fields |
| --- | --- | --- |
| `z_surface` | Single `-Z` surface touch (optional touch plate) | Optional `plate_thickness_mm` (0–50) |
| `xy_corner` | Top Z + X/Y corner faces | `corner`: `front_left`, `front_right`, `back_left`, or `back_right` |
| `bore_center` | Internal circular bore center and diameter | `expected_diameter_mm` (> `ball_diameter_mm`, up to 200) |
| `boss_center` | External boss center and width/length | `expected_width_mm` & `expected_length_mm` (or `expected_diameter_mm`), 1–200 |
| `web_pocket` | Single-axis center and span of a web or pocket | `axis`: `X` or `Y`, `feature`: `web` or `pocket`, `expected_diameter_mm` (1–200) |

Common optional fields with defaults: `wcs` (`G54`), `set_origin` (`false`), `probe_depth_mm` (`4.0`, range 1–30), `clearance_mm` (`5.0`, range 1–50), `search_distance_mm` (`15.0`, range 1–50), `feed_mm_min` (`60.0`, range 10–300), `ball_diameter_mm` (`2.0`, range 0.5–10).

Execution always follows a two-step review-then-run workflow:

```sh
cncdeck machining probe review probe-spec.json
cncdeck machining probe run --review REVIEW_ID --confirm
```

## Live Overrides and Single-Line MDI

### Feed and Spindle Overrides

Allowed in `Idle`, `Run`, `Hold`, or `Pause` states; CNCdeck sends the override command and reads back live status to confirm the percentage within 1%:

- **Feed override (`10–200%`):** sends `M220 S<pct>` and verifies status `F[2]`.
- **Spindle override (`50–150%`):** sends `M223 S<pct>` and verifies status `S[2]`.

```sh
cncdeck machining override --feed 80
cncdeck machining override --spindle 110
```

### Controlled Single-Line MDI

`cncdeck machining mdi` runs a single validated G-code line in `machining` or `simulator` mode and records an audit entry (`kind: "mdi"`):

- Requires fresh `Idle` status, machine XYZ coordinates, and E-stop released.
- Rejects multi-line input, syntax errors, unsupported codes, tool changes (`M6`), TLO changes, arcs, and moves outside saved profile travel limits.
- Rejects `M3`/`M4` spindle starts unless `--allow-spindle` (`allow_spindle: true`) is passed, and rejects spindle speeds above 24,000 RPM.
- Requires probe and tool-setter inputs clear before motion or spindle commands, and XYZ homing before motion.

```sh
cncdeck machining mdi --confirm "G90 G53 G1 Z-5 F120"
cncdeck machining mdi --confirm --allow-spindle "M3 S8000"
```

## Multi-Op Setup Sheets

Setup sheets track multi-operation parts across work coordinate systems (`G54`–`G59`), workholding changes, tool lists, probing instructions, and job IDs.

```sh
cncdeck setup-sheets list
cncdeck setup-sheets save bracket-ops.json
cncdeck setup-sheets show SHEET_ID
cncdeck setup-sheets op SHEET_ID OP_ID --status completed --job JOB_ID --notes "deburred"
cncdeck setup-sheets delete SHEET_ID
```

Operation statuses: `pending`, `in_progress`, `completed`, `skipped`.

## Shop Camera Snapshots

Pass an HTTP or HTTPS image snapshot URL (for example, a Frigate NVR endpoint) to expose live visual inspection in the web UI, HTTP API, and MCP:

```sh
cncdeck serve --profile PATH/air.json --live-jobs \
  --camera-url http://CAMERA_HOST:5000/api/enclosure/latest.jpg
```

- Supported image types: `image/jpeg`, `image/png`, `image/webp`.
- Fetch limits: 5-second timeout and 10 MiB maximum response size.
- Endpoints: `GET /camera/status` returns `{"configured": true|false}`, `GET /camera/snapshot` proxies the latest image, and MCP `get_camera_snapshot` returns an MCP `image` content block alongside metadata.

## Live Machining CLI Reference

All live machining controls previously available only in the web UI or HTTP API are available under `cncdeck machining`:

```sh
cncdeck machining setup
cncdeck machining jog --axis Z --distance -2 --confirm --key jog-1
cncdeck machining home --confirm --key home-1
cncdeck machining clear-alarm --confirm
cncdeck machining ext --on --confirm
cncdeck machining tool prepare 3 --confirm
cncdeck machining tool calibrate 3 --confirm
cncdeck machining tool confirm
cncdeck machining stock review --revision 2 --y-buffer 3
cncdeck machining stock probe --review REVIEW_ID --confirm
cncdeck machining stock set-origin --measurement MEAS_ID --confirm
cncdeck machining stock replace --revision 2
cncdeck machining probe review routine.json
cncdeck machining probe run --review REVIEW_ID --confirm
cncdeck machining override --feed 100
cncdeck machining mdi --confirm "G54"
cncdeck machining job review JOB_ID
cncdeck machining job start --review REVIEW_ID --confirm --key run-1 JOB_ID
```

Every command supports `--url` and `--json`.

## Pillars 1–5: Vacuum, Telemetry, Cut Simulation, Metrology, Workholding, and Restart

CNCdeck extends live machining and offline verification with five capability areas, exposed through the HTTP API and the `cncdeck` CLI.

### 1. EXT SSR Vacuum Automation (`cncdeck vacuum`)

CNCdeck manages the Carvera Air EXT solid-state relay output (`M851 S100` / `M851 S0`) alongside the firmware's `auto_ext_out` setting from `config.txt`:

- **Endpoints:** `GET /vacuum`, `PUT /vacuum/policy`, `POST /vacuum/ext` (`{"enabled": true|false}`).
- **Policy fields:** `auto_ext` (default `false`), `cooldown_seconds` (`0–120`, default `10`), `pause_during_tool_change` (default `true`), and `power_percent` (`1–100`, default `100`).
- When firmware `auto_ext_out` is `true`, CNCdeck skips automatic EXT toggling during jobs so it does not conflict with firmware control.

```sh
cncdeck vacuum status
cncdeck vacuum on
cncdeck vacuum off
cncdeck vacuum policy --auto-ext=true --cooldown 15 --pause-on-tool-change=true
```

### 2. Live Telemetry, Spindle Watchdog, and Flight Recordings (`cncdeck telemetry`)

CNCdeck records up to 1,800 recent machine status samples in an in-memory ring buffer, runs a spindle stall and overtemperature watchdog, and saves up to 1,800 evenly decimated samples per completed job as a persistent flight recording in SQLite:

- **Endpoints:** `GET /telemetry?limit=N`, `PUT /telemetry/watchdog`, `GET /telemetry/recordings`, `GET /telemetry/recordings/{jobId}`.
- **Watchdog thresholds:** `rpm_droop_percent` (`10–80%`, default `25`), `min_target_rpm` (`1000–24000`, default `3000`), `consecutive_samples` (`2–20`, default `3`), `max_spindle_temp_c` (`40–100 °C`, default `65`), and `action` (`alert`, `feed_drop_50`, or `hold`).

```sh
cncdeck telemetry recent --limit 50
cncdeck telemetry watchdog --enabled=true --droop 25 --max-temp 65 --action feed_drop_50
cncdeck telemetry recordings
cncdeck telemetry recording JOB_ID
```

### 3. 3D Dexel Material Removal Simulation and CAD Diff (`cncdeck simulate-cut`)

Workspace cut simulation sweeps each move's active cutter profile over a 2.5D dexel height grid (0.15–2.0 mm cell resolution, up to 120,000 cells, up to 100 playback snapshots, and up to 2,000 physics warnings) and checks engagement against conservative Carvera Air (200 W spindle) presets (`aluminum_6061`, `aluminum_7075`, `brass`, `delrin`, `acrylic`, `fr4`, `hardwood`):

- **Endpoint:** `POST /workspace/simulate-cut` (`{"program", "material", "resolution_mm", "use_tool_library", "max_snapshots", "target_model_id", "tolerance_mm"}`).
- When `target_model_id` is supplied, CNCdeck rasterizes the upper Z envelope of the target CAD mesh onto the dexel grid and reports in-tolerance, gouge, and uncut cell counts and worst-case deviations in millimeters.

```sh
cncdeck simulate-cut part.nc --material aluminum_6061 --resolution 0.5
cncdeck simulate-cut part.nc --material delrin --target-model MODEL_ID --tolerance 0.05 --snapshots 10
```

### 4. Metrology: Probe Calibration, Stock Angle, FAI, and Z Auto-Leveling (`cncdeck metrology`)

All physical probing endpoints check active machine state and require explicit confirmation (`--confirm` / `"confirmed": true`):

- **3D Probe Calibration:** Measures effective ball diameter and X/Y runout offsets against a precision ring bore or gauge block (`GET /metrology/probe-calibration`, `POST /metrology/probe-calibration/run`).
- **Stock Angle Measurement:** Probes two points along a stock edge (`front_y`, `back_y`, `left_x`, `right_x`) to compute skew angle and optionally apply WCS rotation (`POST /metrology/stock-angle`).
- **First-Article Inspection (FAI):** Runs up to 64 feature checks (`bore_diameter`, `boss_width`, `web_width`, `pocket_width`, `surface_z`), records pass/fail verdicts and suggested radial compensation, and stores reports in SQLite (`GET /metrology/fai`, `GET /metrology/fai/{id}`, `POST /metrology/fai/run`).
- **Surface Maps and Z Auto-Level Warping:** Reviews and probes a `2x2` to `25x25` Z surface grid (`GET /metrology/surface-maps`, `GET /metrology/surface-maps/{id}`, `POST /metrology/surface-maps/review`, `POST /metrology/surface-maps/run`), then subdivides moves (0.25–20.0 mm max segment length) and warps cutting Z depths by bilinear interpolation (`POST /metrology/surface-maps/{id}/warp`).

```sh
cncdeck metrology calibration
cncdeck metrology calibrate ring-spec.json --confirm
cncdeck metrology stock-angle front-edge.json --confirm
cncdeck metrology fai list
cncdeck metrology fai show REPORT_ID
cncdeck metrology fai run fai-plan.json --confirm
cncdeck metrology surface-map list
cncdeck metrology surface-map show MAP_ID
cncdeck metrology surface-map review grid-spec.json
cncdeck metrology surface-map run REVIEW_ID --confirm
cncdeck metrology surface-map warp MAP_ID pcb.nc --max-segment 1.5 --out pcb-warped.nc
```

### 5. Flexible Workholding, Mesh BVH Clearance, and Restart-From-Line (`cncdeck restart-plan`)

- **Flexible Workholding & Triangle-Mesh BVH Clearance:** Beyond vises, workspace setups support up to 32 non-vise workholding items (`toe_clamp`, `step_clamp`, `spoilboard`, `tape_bed`, `locating_pin`, `soft_jaw`, `custom_vise`, `custom_mesh`) with standard Carvera Air / SMW presets at `GET /workspace/workholding/presets`. Exact swept tool-and-holder clearance against triangle meshes uses a BVH (up to 8 triangles per leaf) via `POST /workspace/workholding/mesh-clearance`.
- **Restart-From-Line:** Reconstructs modal state (units, distance mode, plane, WCS, motion mode, tool, spindle state/RPM, feed rate, EXT state, and XYZ position) through `line - 1` and generates a self-contained restart G-code program with safe retract, modal restore, XY rapid, controlled Z plunge, and the remaining lines (`POST /machining/jobs/{id}/restart-plan` or `POST /machining/restart/plan`).

```sh
cncdeck restart-plan --line 420 --clearance-z 10 --plunge-feed 120 --job JOB_ID --out resume.nc
cncdeck restart-plan --line 420 --clearance-z 10 --plunge-feed 120 part.nc --out resume.nc
```

## CamCraft Export, Feed Optimization, Two-Sided IPS, Rotation, Visual Checkpoints, and OpenAPI

### CamCraft Context Export (`cncdeck camcraft export`)

CNCdeck exports the active machine profile, Tool Library (including `threadmill` definitions with `pitch_mm`, `pitch_min_mm`, `tip_angle_deg`, and `single_form`), workspace stock/G54 origin metadata, and combined fixture obstacle geometry as a CamCraft bundle:

- **HTTP endpoints:**
  - `GET /camcraft/export` — bundle metadata (`context`, `fixture_filename`, `fixture_summary`, `machine_mch`, `tools_camtools`, `fixtures_stl_bytes`)
  - `GET /camcraft/machine.mch` — raw machine definition JSON (axis travel, rapid/cutting feeds, spindle RPM and power)
  - `GET /camcraft/tools.camtools` — raw CamCraft tool library JSON mapped from CNCdeck's Tool Library
  - `GET /camcraft/fixtures.stl` — raw binary STL of all modeled fixtures in the workspace coordinate frame
- **MCP tool:** `export_camcraft_context`
- **Multi-tool and arc review:** Programs generated by CamCraft or other CAM systems are checked for `G17`/`G18`/`G19` circular and helical arcs, and consecutive duplicate `M6 Tn` lines targeting the active tool are deduplicated to `Tn` during multi-tool preparation.

```sh
cncdeck camcraft export --out-dir ./camcraft-bundle
cncdeck camcraft export --out-dir ./camcraft-bundle --url http://127.0.0.1:8080 --token "$CNCDECK_API_TOKEN" --json
```

The command creates `--out-dir` and writes `machine.mch`, `tools.camtools`, `<fixture_filename>` (such as `fixtures-rev1.stl`), and formatted `context.json`.

### Cutting Physics and OptiPath Feed Optimization (`cncdeck optimize-feed`)

CNCdeck models Kienzle cutting force, cantilever tool deflection, spindle power, and cutter engagement angle across dexel material removal and rewrites per-line `F` feed words to stay within machine and tool limits while accelerating light finishing passes:

- **HTTP endpoint:** `POST /workspace/optimize-feed` (`{"gcode", "material", "cell_mm", "max_cutting_force_n", "max_deflection_mm", "max_spindle_power_w", "target_engagement_deg", "min_feed_scale", "max_feed_scale", "use_tool_library"}`)
- **MCP tool:** `optimize_gcode_feeds`
- **Output:** Before/after peak cutting force (N), peak tool deflection (mm), peak spindle power (W), cycle time (s), slowed and accelerated move counts, up to 500 per-line change entries, and the rewritten G-code program.

```sh
cncdeck optimize-feed roughing.nc \
  --material aluminum_6061 --max-force 25 --max-deflection 0.03 \
  --max-power 180 --target-engagement 90 --min-scale 0.35 --max-scale 1.35 \
  --cell 1.0 --out roughing-opt.nc
```

### Multi-Op Two-Sided IPS and Flip Simulation (`cncdeck simulate-op2`)

For two-sided parts (Op 1 -> 180° flip around stock-local `X` or `Y` -> Op 2), CNCdeck tracks both `TopZ` and `BottomZ` across every dexel column to simulate Op 2 removal on the flipped Op 1 in-process stock (IPS):

- **HTTP endpoint:** `POST /workspace/simulate-op2` (`{"op1_gcode", "op2_gcode", "flip_axis", "op2_z_offset_mm", "material", "cell_mm", "use_tool_library"}`)
- **MCP tool:** `simulate_op2_flip`
- **Output:** Op 1 removal volume, flip axis, Op 2 removal volume, remaining part volume, minimum/maximum remaining wall thickness, breakthrough (`through_cut_cells`) count, and carrier-hat warnings when Op 2 breaks through into Op 1 cavities.

```sh
cncdeck simulate-op2 --op1 op1.nc --op2 op2.nc --flip X --z-offset 0 --material aluminum_6061 --cell 1.0
```

### Host-Side XY G-Code Rotation (`cncdeck rotate-gcode`)

When stock is clamped at a measured skew angle (for example from `cncdeck metrology stock-angle`) and firmware does not support `G68` coordinate rotation, CNCdeck rotates work-coordinate XY moves and `G17` `I`/`J` arc offsets counter-clockwise around `(origin_x, origin_y)` on the host while preserving `G53` machine-coordinate moves, comments, `Z`, `F`, `S`, `T`, and `M` codes:

- **HTTP endpoint:** `POST /gcode/rotate` (`{"gcode", "origin_x", "origin_y", "angle_degrees"}`)
- **MCP tool:** `rotate_gcode_xy`

```sh
cncdeck rotate-gcode part.nc --angle 1.5 --origin-x 0 --origin-y 0 --out part-rotated.nc
cncdeck rotate-gcode part.nc --angle -0.45 > part-rotated.nc
```

When `--out` is omitted without `--json`, the rotated G-code is written to stdout and the rotation summary is written to stderr.

### Visual Checkpoints (`cncdeck vision`)

When the daemon is started with `--camera-url` (an `http://`/`https://` snapshot URL, macOS USB camera `avfoundation:0`, or Linux USB camera `v4l2:/dev/video0`), CNCdeck captures and stores timestamped camera snapshots (up to 10 MiB, `image/jpeg`, `image/png`, or `image/webp`) tagged with lifecycle stage (`pre_probe`, `post_tool_change`, `pre_start`, `mid_cut`, `completed`, or `manual`), machine state, machine position, active tool, job ID, and operator notes:

- **HTTP endpoints:**
  - `GET /vision/checkpoints?job_id=...&limit=...` — list saved checkpoints
  - `POST /vision/checkpoints` (`{"stage", "job_id", "notes"}`) — capture and persist a new checkpoint
  - `GET /vision/checkpoints/{id}/image` — download raw image bytes for a checkpoint
- **MCP tools:** `capture_visual_checkpoint`, `list_visual_checkpoints`

```sh
cncdeck vision list --job JOB_ID --limit 10
cncdeck vision capture --stage pre_start --job JOB_ID --notes "vise tightened" --out pre-start.jpg
```

### Daemon Acoustic Chatter FFT Monitor (`--audio-input`)

CNCdeck captures enclosure audio directly inside `cncdeck serve` (via `ffmpeg` `avfoundation:` on macOS, `alsa:` or `pulse:` on Linux, or a looping WAV `file:<path>` for offline testing), runs a pure-Go 2048-point Hann-windowed FFT (`16 kHz`, `0–4000 Hz`, 256 display bins), excludes live tooth-passing harmonics (`1×–4× f_t` tracked from live spindle RPM and active tool flute count), streams frames over SSE to any LAN browser over plain HTTP, and can automatically step feed override down `-10%` via `M220` when chatter persists (`>= 1.5 s`, `8 s` cooldown) even with zero browser tabs open:

- **CLI flags (`cncdeck serve`):**
  - `--audio-input` — default capture input (e.g. `avfoundation::0`, `alsa:plughw:1,0`, `pulse:default`, or `file:sample.wav`)
  - `--audio-autostart` — start daemon audio capture automatically when the server starts
- **HTTP & SSE endpoints:**
  - `GET /machining/audio/status` — capture state, active input, live Chatter Index, peak frequency, tooth frequency, auto-nudge count, and detected devices
  - `GET /machining/audio/devices` — list local capture devices (`avfoundation` on macOS, `alsa` on Linux, plus any configured WAV input)
  - `POST /machining/audio/start` — start capture (`{"input", "rpm", "flutes", "auto_nudge", "chatter_threshold"}`); caller-supplied `file:` paths over HTTP are rejected unless pre-configured on the CLI
  - `POST /machining/audio/stop` — stop capture
  - `PUT /machining/audio/config` — update RPM fallback, flute count, threshold, or `auto_nudge`
  - `GET /machining/audio/stream` — SSE stream (`audio_status` + real-time `audio_fft` frames)
- **MCP tools:** `get_audio_chatter_status`, `configure_audio_chatter`

### OpenAPI 3.1 Schema (`GET /openapi.json`)

Every running `cncdeck serve` daemon serves an OpenAPI 3.1 JSON specification at `GET /openapi.json` describing all HTTP endpoints, request payloads, and response schemas for client generation and automated tool discovery.

