# CNCdeck UX Design Philosophy & Tenets

CNCdeck is a precision CNC machine controller built for real shop floors—operated at a laptop, a touchscreen tablet beside an enclosure, a gamepad, or by an AI agent over MCP. Every screen, control, and prompt must earn its pixels by reducing physical error, cognitive load, and wasted time.

These tenets are normative for all UI and workflow changes in this repository. They are enforced both during design review and mechanically through [ui-graph.json](./ui-graph.json) and [verify-ui-graph.py](../scripts/verify-ui-graph.py).

---

## Core Tenets

### 1. Automate Everything Safely Knowable
If CNCdeck already holds the physical facts—stock dimensions, vise pose, indicated fixed jaw coordinates, tool crib geometry, or active flute count—the system must compute and apply them automatically instead of asking the operator to jog manually, re-type dimensions, or toggle settings.
- **Do**: Auto-stage 3D probes over modeled stock using protected `G38.3` descent; auto-load `T999990` when a probing workflow requires it; hydrate tool names, diameters, and flute counts from the Tool Library everywhere.
- **Don't**: Ask for `NO`/`NC` wiring or probe dimensions already defined by `T999990`; force manual jogging to a stock corner CNCdeck already knows to sub-millimeter precision; require manual `Z -1.0 mm` jogs from homed `Z = -2.0` to `clearance_z = -3.0`.

### 2. One Canonical Home per Concept
Every operator capability has **one** authoritative entry point in the UI. Never duplicate a workflow across tabs or sub-panels.
- **Canonical ownership map**:
  - Live machine control, jogging, overrides, halt/hold, tool swap: **`Control & pendant` (`#pendant`)**
  - Workholding, stock geometry, jaw indication, stock locating, 3D probing, stock skew, Z surface maps: **`Setup & stock` (`#setup`)**
  - G-code loading, XY rotation / Z-warp transforms, 3D cut simulation, OptiPath, Op 2 flip, queuing to mill: **`Prepare & simulate` (`#prepare`)**
  - Job execution, live monitoring, telemetry, acoustic chatter, vision checkpoints: **`Run & monitor` (`#run`)**
  - Setup sheets & First-Article Inspection (FAI): **`Inspect & ops` (`#inspect`)**
  - Tool definitions, bulk import/export, live offset check, and **3D probe calibration (`T999990` row)**: **`Tool library` (`#tools`)**
  - MCP autonomy & pending approvals: **`Agent & approvals` (`#agent`)**
  - Machine profile, configuration backups, physical input commissioning, firmware updates: **`System` (`#system`)**
- **Don't**: Put a second "Locate stock" flow inside `Vise & Stock` when `Locate & 3D Probe` owns stock locating; put 3D probe calibration in `#inspect` or `#setup` when `T999990` lives in `#tools`.

### 3. Default to the Complete Happy Path (No Scavenger Hunts)
Never force an operator to infer hidden prerequisites, hunt for collapsed buttons, or piece together a multi-step sequence through trial and error.
- **Do**: Default stock locating to the full **`XYZ corner (Z + X + Y)`** probe (probing Z first, then X and Y); keep primary action buttons immediately visible (never buried inside a collapsed `<details>`); handle multi-step flows (like overhead approach → jaw probe) in a single continuous flow instead of bouncing between tab and modal.
- **Don't**: Allow a Z surface map to run silently against stale unprobed `G54 X/Y` without visual warning; hide the only "Probe new surface map" button inside a closed disclosure once one map exists.

### 4. Action Over Ceremony
Reserve blocking confirmation modals for genuinely irreversible or physically ambiguous operations (such as jaw indication over an unverified mount, starting a cutting job, or destructive deletion). Routine probed actions should execute in **one click** with an always-reachable **`Halt`** button.
- **Do**: Make **`Probe XYZ corner`**, **`Probe Z height`**, **`Probe stock angle`**, and **`Probe Z surface map`** direct 1-click actions with live progress and a visible `Halt` button.
- **Don't**: Dump raw 10-row waypoint tables and mandatory review checkboxes into an already-tight inspector sidebar before every probe.

### 5. Factual Confirmations, Never First-Person Attestations
CNCdeck serves human machinists, remote operators, and autonomous/teleoperated systems alike. Confirmation copy must state **observable physical facts**, never first-person human attestations.
- **Do**: *"The ball is over the solid middle of the fixed insert."*, *"The machine is safe for motion."*, *"Confirm pressed — take readings"*.
- **Don't**: *"I can see the ball..."*, *"I am at the machine stop."*, *"I have pressed it..."*, *"I am ready..."*.

### 6. Show Physical Intent in 3D Before Moving Metal
Whenever a feature operates in 3D workspace coordinates, visualize the planned geometry on the 3D scene **before** motion starts, and keep visual aids physically accurate.
- **Do**: Preview planned Z surface map grid points and serpentine order on top of the 3D stock billet (highlighting any off-stock point in red); clip the spindle laser guide and reticle cleanly at the stock top surface; keep the 3D viewport sticky beside scrolling setup/probing inspectors.
- **Don't**: Stab the spindle laser line through the stock down to the fixture plate; let the 3D canvas scroll out of view while the operator adjusts a 3D height overlay.

### 7. Unambiguous Physical Terminology & Progressive Disclosure
Use consistent machinist terminology everywhere, and keep primary forms lean by tucking rare overrides under **Advanced options**.
- **Axis dimensions**: Always **`Width X`**, **`Length Y`**, **`Height Z`** (never *"Height Y"*).
- **Plain labels**: *"Apply rotation to WCS"* instead of *"Apply G10 L2 R directly to WCS"*; *"3D Z scale"* with clear vertical-exaggeration tooltips instead of cryptic *"3D Relief"*; **`Don't store (measure only)`** inside the Target WCS dropdown instead of an extra checkbox.
- **Progressive disclosure**: Move secondary tuning parameters (touchplate thickness, search/clearance/depth/feed/ball Ø) into an **Advanced options** disclosure while keeping primary controls crisp.
- **No floating orphan buttons**: Place helper actions (`Fill from stock`) inside the form they affect, not detached next to a section heading.

### 8. Shop-Floor Craft & Zero-Dependency Resilience
CNCdeck's web UI is embedded in a single static Go binary with a strict Content-Security-Policy (zero inline scripts/handlers/styles, zero external URLs).
- **Legibility**: High-contrast dark industrial palette, monospace tabular numerals (`font-variant-numeric: tabular-nums`) for all coordinates/TLOs/metrics, zero mid-word wrapping (`Uncalibrate / d`), zero horizontal page overflow at desktop (`1440×900`) and shop-tablet (`1024×768`) viewports.
- **Motion discipline**: Animate only compositor properties (`transform`, `opacity`), respect `prefers-reduced-motion`, and never let 2-second status polling clobber active form input or focus.

### 9. Temporal Hierarchy & Signal-to-Noise
Order panels on operational views by time horizon from top to bottom: **Immediate Actions & Active Job → Real-Time Readouts (Telemetry, Acoustic FFT, Camera, Vacuum) → Historical Logs (Job History & Flight Recordings)**.
- **Do**: Merge overlapping historical tables (e.g., pair past jobs with their flight recordings in one `Job history & flight recordings` table at the bottom of `#run`); keep growing alert/log feeds inside a fixed-height scrollable area (`max-height <= 220px`, newest first, sentence-case messages); show only the active/selected queued job with a dropdown when multiple jobs are queued; hide the global run banner on `#run` where the active job card is already the primary surface.
- **Don't**: Sandwich historical tables between two real-time monitors; display `"Unknown"` hardware badges when the machine has not reported a value; let watchdog alerts push live panels off-screen indefinitely; draw overlapping canvas frequency labels on the same horizontal baseline.

### 10. Live-State & Wire Discipline
Audit and visually verify every operational screen in **populated, active-motion, pause/tool-change, and populated-history states**—never solely in empty Idle state.
- **Do**: Test `#run` with active progress bars, `M6` tool-change prompts naming the target tool (`tool[2]`), multiple queued jobs, populated watchdog alerts, and completed flight recordings at both `1440×900` and `1024×768`; keep live cutting wire traffic quiet (zero blocking console commands such as `diagnose`, `model`, or `version` on background timers while a job is running).
- **Don't**: Treat a passing empty-Idle screenshot or empty-state DOM check as proof that an active cutting cockpit is bug-free; allow transient `0`/empty inter-op firmware status frames to hide the active job progress bar.

---

## Required UI/UX Engineering Process

For any new screen, workflow, or non-trivial UI refactor:
1. **Storyboard first**: Sketch the end-to-end operator journey (*Trigger → Preconditions → Visible context → Clicks → 3D/machine feedback → Next state*) and check the click budget before writing code.
2. **Update the interaction graph**: Declare screens, capabilities, actions, temporal ordering, and invariants in [docs/ui-graph.json](./ui-graph.json).
3. **Implement with `.agents/skills/cncdeck-ui/SKILL.md`**: Apply CNCdeck craft, strict CSP, temporal hierarchy, and accessibility checks.
4. **Run automated verification**: Execute `./scripts/validate-offline.sh` (which runs `scripts/verify-ui-graph.py --live` including active-job and tool-change live-state checks + Playwright E2E) and `tests/ux_storyboard.py`.
5. **Comprehensive 4-lens review (iterate until clean)**: For any substantial UI change (new views, multi-panel refactors, or workflow restructuring), run all four review lenses — (1) `verify-ui-graph.py --live`, (2) independent Interaction Architect audit, (3) independent Cold-Start Operator Playwright audit on a fresh simulator database with no pre-seeded profile, and (4) independent Visual Craft & Shop-Tablet inspection of all storyboard PNGs (`1440×900` and `1024×768`, including active-job, tool-change, and populated-history frames). Fix all P0 and P1 findings and re-run until the review comes back clean before shipping or hardware testing.
