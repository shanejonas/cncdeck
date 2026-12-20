# CNCdeck

**[MIT License](LICENSE)** · **[@timbot on X](https://x.com/timbot)**

**CNCdeck** is a single-binary Go controller daemon, embedded web UI, CLI, MCP server, and physics-aware Digital Twin simulator for desktop CNC mills—currently built and validated for the **Makera Carvera Air** (community firmware `2.2.0c` framed protocol and legacy text protocol).

Hardware access is **stationary by default**. Motion, fixed-jaw indication, live jobs, and firmware updates require explicit opt-in flags (`--live-indication`, `--live-jobs`, `--firmware-updates`).

![CNCdeck 3D Cut Simulation and CAD Target Diff](docs/images/prepare-cut-sim.png)

## Highlights

- **Single binary, zero runtime dependencies:** Pure Go (`CGO_ENABLED=0`) with embedded SQLite (`modernc.org/sqlite`) and an embedded strict-CSP web interface (Three.js + `occt-import-js` WebAssembly STEP/STL loader). No Node.js, C compiler, or external CDNs required.
- **3D Workspace, Workholding & Probing:** Parametric fixture plate and modular vise modeling, 5-step fixed-jaw indication, automated 3D touch-probe routines (`z_surface`, `xy_corner`, `bore_center`, `boss_center`, `web_pocket`, stock skew angle, and Z surface heightmaps), and non-destructive G-code XY rotation / Z-warping.
- **3D Dexel Cut Simulation, Physics & Optimization:** Material-removal simulation with CAD target diff heatmaps, Kienzle cutting force / cantilever deflection / spindle power modeling, OptiPath feed shaping, 7-scenario Adversarial Gauntlet stress-testing, analytical chatter stability lobes, and 4-strategy Pareto CAM optimization.
- **Live Operations, Telemetry & Flight Replay:** Shop-tablet pendant & gamepad jogging, EXT-port SSR shop-vacuum automation, real-time spindle RPM/load/thermal watchdog, daemon-side acoustic chatter FFT with live feed auto-nudge, synchronized A/V flight recordings with vacuum-noise spectral filtering, mid-job Restart-from-Line, and staged First-Article Inspection (FAI) with Virtual FAI predictions.
- **Agent-Native MCP Server:** Built-in JSON-RPC 2.0 MCP server (`POST /mcp` and `cncdeck mcp` over stdio) with configurable autonomy levels (`observe`, `propose`, `supervised_probe`, `supervised_run`, `autonomous_sim`), a human-in-the-loop approval drawer, and Follow Mode UI tracking.
- **Full-Fidelity Digital Twin Simulator:** Run `cncdeck serve` with no machine target to test every workflow—including probing, multi-tool jobs, synthetic camera/audio streams, and fault injection—without touching physical hardware.

## Screenshots

| Control & Pendant | 3D Setup & Workholding |
| --- | --- |
| ![Control & pendant](docs/images/control-pendant.png) | ![Setup & stock 3D workspace](docs/images/setup-workspace-3d.png) |

| 3D Probe Grid & Z Height Heatmap | Live Telemetry & Shadow Twin |
| --- | --- |
| ![3D probe grid and Z height heatmap](docs/images/probe-surface-heatmap.png) | ![Live telemetry and Shadow Twin](docs/images/run-live-telemetry.png) |

| Staged Metrology & First-Article Inspection | Tool Library & 3D Probe Calibration |
| --- | --- |
| ![Metrology and FAI plans](docs/images/inspect-metrology-fai.png) | ![Tool library and 3D probe calibration](docs/images/tool-library.png) |

---

Requires Go 1.26 or newer. macOS and Linux are supported. SQLite uses a pure Go
driver; building does not require a C compiler. This repository independently
implements the protocol; it contains no CNC-Proxy or QuickLZ code.

The project name is **CNCdeck**; its command and Go module are `cncdeck`.
The project domain is `cncdeck.com`. The application runs locally and does not
depend on that domain.

A profiled Carvera Air running `2.2.0c` can use `--live-jobs` to indicate a fixed jaw, locate stock, set G54, prepare tools, and run reviewed programs. `--live-indication` enables just the fixed-jaw workflow. Firmware installation is a separate opt-in maintenance operation: its reset may trigger automatic homing or startup G-code.

## Local data

CNCdeck stores its SQLite database, configuration backups, and firmware cache
under `.cncdeck/` by default. Set `CNCDECK_DATA_DIR` to use another directory.
The `--db`, `--config-directory`, and `--firmware-directory` flags override
individual paths. The model cache defaults to a directory beside the selected
database. Use `--model-directory` to select another cache.

To reuse an existing data directory, set `CNCDECK_DATA_DIR` to that directory
and pass the saved machine profile with `--profile`. Keep saved configuration
backups at their recorded paths.

## Build and try it

```sh
go build -o bin/cncdeck ./cmd/cncdeck
./bin/cncdeck demo
```

The demo creates its own loopback simulator, uploads and verifies a job, starts
it, pauses/resumes it, observes completion, and performs a simulated Z probe.
`demo` accepts no machine address.

```sh
# Terminal 1: no target means an embedded simulator.
./bin/cncdeck serve

# Terminal 2: clients talk to the daemon, never directly to the machine.
./bin/cncdeck status
./bin/cncdeck identity
./bin/cncdeck events
```

Open **http://127.0.0.1:8080** locally, or **http://HOST_LAN_IP:8080** from
another device, for the web interface. It is embedded in the Go
binary; no frontend build, Node installation, or external asset service is
needed. The dashboard covers live position/readiness, TLO and input checks,
configuration backups/profiles/diffs, G-code inspection, files and job history,
and firmware checks/downloads. See [web and CLI usage](docs/INTERFACES.md).

The [2D/3D workspace](docs/WORKSPACE.md) adds editable SMW fixtures and rough
stock, local vendor CAD downloads/imports, simulated contact measurements, and
supported individual-move preflight. SMW mounting uses actual nominal M6 hole IDs,
bolt/pin/slot patterns, smooth inserts and independent fixed/adjustable jaw placement.
A five-step fixed-jaw setup and a shorter stock-replacement flow derive stock
placement from the reference face and built-in parallels. Simulated
fixed-face indication persists across stock changes; explicit stock seating and
clamp state prevent stock from following moved jaws. Both-jaw planning previews
ranked mounting alternatives and saves a separate intended setup. Physical
installation and missing geometry remain unverified. Live fixed-jaw readings use a separately reviewed machine-coordinate sweep. Vendor models
are cached locally rather than bundled; see [library notices](docs/THIRD_PARTY.md).

CLI output is readable by default, including when redirected. Scripts should
request JSON explicitly:

```sh
./bin/cncdeck status
./bin/cncdeck status --json
./bin/cncdeck --json config list
./bin/cncdeck inspect part.nc --json
./bin/cncdeck --help
```

Options can appear before or after filenames and IDs. Saved profile/report
files and the HTTP API retain their JSON format. `events --json` emits JSON
Lines; the HTTP `/events` endpoint remains SSE. `serve --json` selects structured
daemon logs. Use `serve --disable-web-ui` for an API-only daemon.

HTTP defaults to `0.0.0.0:8080` (all interfaces) without token authentication.
Use `--listen 127.0.0.1:8080` for local-only access. To require a token:

```sh
export CNCDECK_API_TOKEN='your-private-token'
cncdeck serve --require-api-token
```

Set the same variable for CLI clients and enter it at the web login. Both the
flag and the variable are required to enable authentication. Client URLs
default to `http://127.0.0.1:8080`.

The state database defaults to `.cncdeck/state.db`.
Use `--db` to select a separate store. The simulator's files are ephemeral; its
SQLite records survive, but previously prepared files must be prepared again
after restarting the simulator. Incomplete operations become `unknown` on
restart. Nothing automatically replays a job, probe, or firmware installation.

Both simulator wire formats are available: `serve --protocol legacy` starts
the text simulator when no target is supplied.

## Stationary hardware checks

This machine now runs community **2.2.0c** and responds over the **framed** TCP
protocol. The earlier 2.0.0c installation used `legacy`.

First disconnect the official controller. To find the machine on the local LAN:

```sh
./bin/cncdeck discover --duration 5s
```

Discovery passively listens on UDP port 3333. It sends no packets and never
connects automatically. Results include the advertised address, TCP port, and
whether another controller is connected. Advertisements are claims, not verified
identity; check `source_matches_address` and use the returned `target` for typed
inspection. Broadcasts usually stay within one subnet/VLAN; an empty result does
not establish that the machine is offline. Startup does not run discovery.

Supply the resulting machine address for stationary checks. TCP avoids
serial-port DTR/reset behavior.

```sh
./bin/cncdeck stationary-check --target MACHINE_IP:2222
```

Use `--protocol legacy` only for an installation confirmed to use text, such as
the earlier `2.0.0c` installation:

```sh
./bin/cncdeck stationary-check --target MACHINE_IP:2222 --protocol legacy
```

This sends only status (`?`), `model`, `version`, and `diagnose` queries, then
closes/reopens TCP and queries status again. It saves `summary.json`, a wire/event
capture in `events.jsonl`, and a SQLite ownership store beneath a new timestamped
`.cncdeck/capture-*` directory. Unsupported responses fail or are reported; the
checker never tries homing, reset, unlock, calibration, or tool selection.
For an identified community `2.2.0c`, readiness also sends `G28.6`, which reads
homing flags without changing them. Other versions retain unknown homing state.

To also test storage while freshly idle:

```sh
./bin/cncdeck stationary-check --target MACHINE_IP:2222 --storage
# Current protocol after the 2.2.0c update:
./bin/cncdeck stationary-check --target MACHINE_IP:2222 --protocol framed --storage
```

The checker creates `/sd/headless-tests` if needed, uploads a uniquely named
`.txt` file, downloads and compares every byte, lists it, and removes that file.
It leaves the directory in place. It never executes the file. On an interrupted
check, retain the capture's database: it records ownership of any uncertain
artifact. A firmware-returned MD5 is treated as metadata, not proof of integrity.

After updating firmware, repeat inspection and then test multiple file sizes:

```sh
./bin/cncdeck stationary-check --target MACHINE_IP:2222 --protocol framed \
  --storage --storage-sizes 76,128,129,8192,8193,2097281
```

Select the protocol actually configured on the machine. These sizes exercise
short packets, full packets and the text protocol's sequence-number wrap.
Each file is read back and deleted before the next test. Partial summaries and
ownership records are retained if a check fails. All six framed storage tests
passed on the physical 2.2.0c machine, including exact readback and deletion.

For continuous monitoring:

```sh
./bin/cncdeck serve --target MACHINE_IP:2222
# Opt in to storage operations in the dedicated directory:
./bin/cncdeck serve --target MACHINE_IP:2222 --storage
# This Carvera Air now uses the framed protocol:
./bin/cncdeck serve --target MACHINE_IP:2222 --protocol framed --storage
```

The status response identifies the target and capability. A daemon started with
`--profile FILE --live-indication` can run the fixed-jaw sweep from the Indicate step. Firmware maintenance can
reset the machine, which may move during startup. The capability check is
in the core dispatcher, so HTTP, CLI, and library callers have the same boundary.

## Machine controls

In **Machine** with `--live-jobs`, use **Jog step** and the six XYZ buttons for individual moves in machine coordinates. **Home** runs the firmware homing cycle, **Clear alarm** unlocks a stopped machine after the E-stop input is released, and **Halt** stops an active operation. The Tool panel offers **Probe** (wired Z probe), **3D Probe**, tools **1–6**, and a custom cutter number from **1–99**. **Calibrate probe** or **Calibrate cutter** measures the installed tool. **EXT** switches the firmware's external output and reports the state read from the controller. [Makera EXT documentation](https://wiki.makera.com/en/Air/Manual/toolkit).

## Run a job from the web interface

```sh
cncdeck serve --profile PATH_TO_AIR_PROFILE --db PATH_TO_EXISTING_DB --live-jobs
```

1. In **Workspace**, indicate the fixed jaw if its mount has changed. Enter the rough stock dimensions, select an adjustable-jaw position, and physically clamp the stock.
2. In **Locate stock**, use the calibrated XYZ probe to touch the top and the −X, −Y and +Y faces. The two Y contacts give the measured span along machine Y. When the registered fixed jaw backs the +X edge, its face supplies the right edge. Choose **Set G54** to write and read back the origin at the stock's top corner.
3. In **Files & jobs**, select or drop the program, then choose **Upload program**. Prepare the requested CAM cutter, check the saved G54 in **Setup**, and choose **Review start**. Confirm **Start job** when ready. **Current job** shows progress and offers **Pause**, **Resume**, **Cancel job** and **Halt** as applicable.

The program must be XYZ in millimeters with G54 at the probed corner, start with a Z-only move ending at least 3 mm above the stock, and include M5 before every M6 and after the last spindle start. CNCdeck strips only the initial `Tn M6` when that cutter is already loaded and leaves subsequent `M6 Tn` lines for Carvera Air manual tool-change pauses. The review uses live G54, TLO, travel limits, and saved Tool Library cutter/holder envelopes to check straight moves and G2/G3 arcs/helices against modeled fixtures and stock. Always verify physical setup at the mill. See [Workspace](docs/WORKSPACE.md#locate-stock-and-set-g54).

## Agentic control, MCP, and machining CLI

CNCdeck includes a JSON-RPC 2.0 MCP server (`POST /mcp` and `cncdeck mcp` over stdio), a five-level agent autonomy policy (`observe`, `propose`, `supervised_probe`, `supervised_run`, `autonomous_sim`), a human-in-the-loop approval queue, a persistent Tool Library (`tool-library` / `crib`), general probing routines (`z_surface`, `xy_corner`, `bore_center`, `boss_center`, `web_pocket`), live feed/spindle overrides, single-line MDI, multi-operation setup sheets, and shop camera snapshot proxying (`--camera-url`).

```sh
# Start with an explicit autonomy level and optional Frigate/HTTP camera snapshot URL:
cncdeck serve --profile PATH/air.json --live-jobs --autonomy propose \
  --camera-url http://CAMERA_HOST:5000/api/enclosure/latest.jpg

# Bridge an MCP stdio client to the running daemon (or use --simulator standalone):
cncdeck mcp --url http://127.0.0.1:8080
cncdeck mcp --simulator --autonomy autonomous_sim

# Review and decide pending agent proposals, manage tools, or drive machining from CLI:
cncdeck approvals list --state pending
cncdeck approvals approve --by alice PROPOSAL_ID
cncdeck tool-library list
cncdeck setup-sheets list
cncdeck machining setup
```

See [Agentic Control, MCP, and Machining CLI](docs/AGENTIC.md) for the autonomy permission matrix, MCP client setup, approval workflow, probing specs, overrides, MDI rules, and full CLI reference.

## Configuration, tools, inputs and preflight

```sh
./bin/cncdeck config backup
./bin/cncdeck profile save --out .cncdeck/air.json BACKUP_ID
./bin/cncdeck tools
./bin/cncdeck tool-check --tool 3 --tlo=-20.734
./bin/cncdeck inputs verify cover
./bin/cncdeck inputs verify probe
./bin/cncdeck probe-check --tool 3 --probe-type wired-touchplate
./bin/cncdeck inspect examples/demo.nc
./bin/cncdeck preflight examples/demo.nc
```

These work without motion permissions. Backups are private; public configuration
diffs and profiles omit credentials. Interactive input checks require physical
operator actions. `tools` reports TLO, offsets, setter measurements and probe
inputs; checks compare expectations without changing them. `inspect` is entirely
offline, while `preflight` combines the program with current read-only machine
observations and saved limits. Neither uploads or executes the program.

For a saved Makera Z1 project, run `cncdeck inspect part.mks` or add `--json`.
This reads stock, tools, depths, tab counts and Studio's saved times in seconds.
It supports metric Custom 3-Axis projects with a single top setup, rectangular
stock and calculated pockets or inside/outside contours. A grouped operation
can understate the time for multiple features. Check the warnings before using
the total. The reader inspects `makera.prj` only. It cannot confirm that the
binary geometry matches, regenerate paths, predict real cycle time or control
a Z1. Use `--setup` only with G-code.

For an exported program, `cncdeck inspect --z1 part.nc --json` adds a `z1`
time check to the normal inspection. It compares the Studio header with the
subtotal for known G1 moves at their programmed feeds. A separate pass assumes
G54 and G17 and resumes work coordinates after manual tool changes. It excludes
rapids, arcs, tool changes, acceleration and moves with unknown endpoints. The
ordinary report keeps its original setup and issues. A time discrepancy can
flag an underestimate. Agreement does not predict actual cycle time.

Use `cncdeck inspect --z1-log studio.txt` to read a local Studio debug log
without opening the app. Add `--json` for scripts. It needs a Z1 model message
before Play. It lists program byte counts when present, operator tool
confirmations and the time from Play to the first probe completion and first
clearance message. Each new Play starts another row. Times include waits.
Clearance can occur before the end of a job. A row cannot verify completion,
the exact file or a billable cycle. Keep the original log private. The report
omits names, absolute times, device details and raw messages. The reader
accepts the English log format up to 128 MiB, 64 KiB per line and 1,000 plays.

See [stationary setup commands and limitations](docs/SETUP.md) for all four input
checks, configuration diffs, connection profiles, TLO/probe checks, and inspection
coverage. The software does not provide a “safe to run” verdict.

## Readiness and individual moves

`cncdeck readiness` queries identity, status, diagnostics and, on community
2.2.0c, XYZ homing flags. It reports spindle enable separately from measured RPM,
laser enable, probe/calibration inputs, emergency-stop input and raw endstop
levels. Limit ordering and cover polarity depend on configuration. Physical lid
position remains unknown until an operator completes the cover input check;
individual raw endstop levels are not mapped to axis limits.
Unsupported or missing values remain unknown. An identity/version change during
a service session revokes the simulated motion permission and requires a restart.

The CLI home and move commands use the simulator motion API:

```sh
./bin/cncdeck readiness
./bin/cncdeck home-plan
./bin/cncdeck move-plan examples/move.json
./bin/cncdeck arm
./bin/cncdeck home --key home-1
# Wait for the returned operation to complete.
./bin/cncdeck move --key move-1 examples/move.json
```

The move specifies one axis, 0.001–5 mm of travel, 1–300 mm/min feed, millimeter
units, machine coordinates, and explicit minimum/maximum machine positions.
The preview shows the destination and exact commands; execution recomputes them
from fresh status. Supplied travel limits are not a collision model. The sequence
uses G53/G1, waits for M400 and fresh Idle, and checks the reported destination.
Homing checks the resulting XYZ flags. Neither operation starts the spindle.
These operations require `arm`, which lasts ten minutes and expires on halt,
disconnect, restart or identity change. Unconfirmed operations revoke it too.
Job, probe and arbitrary-command simulation remains available without this
additional permission. Direct hardware execution remains disabled; firmware
installation is the separate reset exception described below.

## Firmware updates

Community releases are the default; select `--source official` for Makera releases.
Checks query the installed version and the selected project's latest stable GitHub
release. Cross-family results say `source_change`, since the projects have separate
version histories. Checking and downloading never install or reset anything.

```sh
./bin/cncdeck firmware check
./bin/cncdeck firmware check --source official
./bin/cncdeck firmware download                         # latest community
./bin/cncdeck firmware download --version 2.2.0c
./bin/cncdeck firmware download --source official       # latest official
```

Downloads are stored on the **daemon host**, by default in `.cncdeck/firmware`.
The response includes an artifact ID (SHA-256), source, release URL, size and
publisher-digest verification. Stable releases only; Z1 assets are excluded.
Older releases without a GitHub SHA-256 digest can be downloaded, but this
installer will not install them. A digest detects changes; it is not a firmware
signature. See [firmware behavior and recovery](docs/FIRMWARE.md).

**Installation is outside stationary testing. Reset can home axes or run startup
G-code.** When an operator is ready for that, start the daemon with the explicit
maintenance capability, using the machine's current protocol:

```sh
./bin/cncdeck serve --target MACHINE_IP:2222 --protocol legacy --firmware-updates
```

Then install an already downloaded artifact, naming the current version and the
protocol expected after reboot. Flags precede the artifact ID:

```sh
./bin/cncdeck firmware install --key upgrade-1 --from-version 2.0.0c \
  --after-protocol framed --allow-startup-motion ARTIFACT_SHA256
./bin/cncdeck operation OPERATION_ID
./bin/cncdeck firmware operations
```

The installer backs up selected configuration files, uploads to a unique staging
path, verifies every byte, moves the image to `/sd/firmware.bin`, verifies again,
then sends `reset` once. It refuses an existing boot image. Completion requires a
new connection reporting the expected model and firmware version. Startup motion
or configuration migration is not verified by that result. Reinspect readiness
and restart the daemon with the resulting protocol after the update.

Same-key retries return the existing operation. Interrupted installations become
`unknown` and prevent another installation. `cncdeck firmware verify OPERATION_ID`
inspects the result without repeating installation or reset. Keep the database
and private backups when recovering. The first physical update, 2.0.0c to 2.2.0c,
succeeded; it required switching the host from legacy to framed after reset.

## Jobs, controls, and probes

These examples use the simulator daemon. Flags precede positional arguments.

```sh
./bin/cncdeck prepare --key prepare-example examples/demo.nc
# Response contains an operation id and job_id; wait for the operation to complete.
./bin/cncdeck operation OPERATION_ID
./bin/cncdeck job JOB_ID
./bin/cncdeck start --key start-example JOB_ID
./bin/cncdeck pause JOB_ID
./bin/cncdeck resume JOB_ID
./bin/cncdeck cancel JOB_ID

# Distinct from job pause/resume/cancel:
./bin/cncdeck hold
./bin/cncdeck feed-resume
./bin/cncdeck halt

# Planning is offline and is also allowed in stationary sessions.
./bin/cncdeck probe-plan examples/probe.json
./bin/cncdeck probe --key probe-example examples/probe.json
```

Preparation and start have separate idempotency keys. Retrying a request with
the same key and input returns the original operation. Changed input with the
same key is rejected. A job with an uncertain start cannot be started again.
HTTP acceptance, transmission, firmware acceptance, and observed completion are
separate states. An early Idle report cannot finish a deferred start.

Job cancellation requests firmware `abort`, which may drain queued motion.
Realtime halt bypasses the ordinary transaction lock, but its response says only
that the frame was transmitted. `stopped_confirmed: false` is intentional.
Halt has a 200 ms host write deadline, including waiting for other writers. A
stalled write closes that connection and leaves the stop unconfirmed; no halt is
retried on reconnect. During a text file transfer, the service closes TCP and
reports that halt was not transmitted, since that byte is not a transfer control.
Actual hardware stop behavior, particularly during a file transfer, is unverified.

Probe plans require an explicit axis, direction, millimeter units, G54 coordinate
frame, probe/tool type, search distance, feed, and retract. The reported contact
position is in machine coordinates. An optional `origin` specifies the desired
G54 coordinate at contact (for example plate thickness). Omitting it performs
measurement without changing the work origin. The sequence retains exclusive
ownership through contact, retract, planner acknowledgement, and fresh Idle.
G38.2 uses the firmware probe input (diagnostic P[0]); it must be known and clear
before the search. A wireless probe requires an expected tool number of 9999 or
999990–999999, checked against the current tool; no tool change is sent. Tool 0
needs configuration verification and is not accepted as a wireless probe yet.
The operation deadline is 1.5 times the planned search plus retract time, plus
10 seconds. Retract uses G1 at the specified feed. Failed or uncertain contact
never triggers an automatic retract. Halt interrupts
the sequence and prevents later sequence commands from being dispatched.

`command '…'` is simulator-only. It accepts one line without command chaining.
Because an arbitrary command may not acknowledge, its result records transmission
only and its TCP stream is closed to isolate any late reply. Reconnection does
not retransmit it.

## Files and HTTP

```sh
./bin/cncdeck upload examples/demo.nc
./bin/cncdeck files
./bin/cncdeck download --out recovered.nc /sd/headless-tests/RETURNED_NAME.nc
./bin/cncdeck delete /sd/headless-tests/RETURNED_NAME.nc
```

Uploads are limited to 32 MiB, never overwrite an existing name, and are verified
by readback. Downloads and deletions are limited to files recorded as created by
this service, under the configured dedicated directory. Compressed `.lz` paths
are refused. The local download command also refuses to overwrite a local file.
Remote names contain a random identifier and the supplied filename extension.
Created legacy paths are limited to 63 characters because this firmware shortened
a longer test filename and rejected deletion using the original name.

| HTTP route | Purpose |
| --- | --- |
| `GET /firmware/updates?source=community` | Latest stable release, comparison and pending installations |
| `POST /firmware/downloads` | Cache a release; JSON `source` and optional `version` |
| `POST /firmware/installations` | Explicit maintenance install; requires `Idempotency-Key` |
| `GET /firmware/operations` | Installation history and uncertain outcomes |
| `POST /firmware/installations/{id}/verify` | Inspect an uncertain installation without replay |
| `GET /status?refresh=true` | Fresh status; omit refresh for the cached snapshot |
| `GET /identity`, `GET /diagnostic` | Typed inspection queries |
| `GET /readiness` | Fresh identity, homing and input observations, with reasons motion is unavailable |
| `GET /configuration`, `POST /configuration` | List snapshots or take a private configuration backup |
| `GET /configuration/{id}`, `GET /configuration/diff?before=ID&after=ID` | Snapshot metadata and selected-setting differences |
| `GET /profile`, `POST /profile` | Read profile or save one from JSON `configuration_id` |
| `GET /tools` | Modal state, offsets, TLO, setter and probe observations |
| `POST /tools/check`, `POST /probes/check` | Expected-tool/TLO and probe checks; no machine changes |
| `POST /input-checks`, `GET /input-checks/{id}` | Begin an operator input check or read its record |
| `POST /input-checks/{id}/samples` | Record an operator-confirmed physical state |
| `POST /gcode/inspect`, `POST /gcode/preflight` | Inspect raw program bytes offline or against current setup |
| `GET /motion/home/plan`, `POST /motion/move/plan` | Preview commands |
| `POST /motion/arm` | Enable home/move in the simulator for this connection |
| `POST /motion/home`, `POST /motion/move` | Simulated execution; requires `Idempotency-Key` |
| `GET /events` | SSE; reconnect with `Last-Event-ID` |
| `GET /files` | List the dedicated directory |
| `POST /files?name=part.nc` | Upload raw request bytes and verify them |
| `GET /files/content?path=...`, `DELETE /files?path=...` | Owned file access |
| `POST /jobs?name=part.nc` | Prepare raw request bytes; requires `Idempotency-Key` |
| `GET /jobs`, `GET /jobs/{id}` | Durable job state |
| `POST /jobs/{id}/start` | Start a simulator job with an `Idempotency-Key` |
| `GET /machining/setup` | Latest stock measurement, G54 write and tool-change record |
| `POST /machining/stock/review`, `/probe`, `/set-origin`, `/replace` | Review and run stock probing, set G54 or invalidate data for replacement stock |
| `POST /machining/probe-tool`, `/machining/cutter`, `/machining/cutter/continue` | Start the native Air tool-change or length cycle and confirm installation |
| `POST /machining/jobs/{id}/review`, `/start` | Review against live setup and start with `Idempotency-Key` and review ID |
| `POST /machining/probe-routines/review`, `/run` | Review and execute composable probing routines across G54–G59 |
| `POST /machining/overrides/feed`, `/spindle` | Set live feed (10–200%) or spindle (50–150%) override with status readback |
| `POST /machining/mdi` | Execute a single validated G-code line with audit logging |
| `GET /tool-library`, `GET/PUT/DELETE /tool-library/{number}` | Manage persistent cutter and probe definitions |
| `GET/PUT /autonomy`, `POST /autonomy/evaluate` | Inspect, update, or evaluate the agent autonomy policy |
| `GET/POST /approvals`, `GET /approvals/{id}`, `/approve`, `/reject` | Inspect and decide human-in-the-loop agent proposals |
| `GET/POST /setup-sheets`, `GET/PUT/DELETE /setup-sheets/{id}`, `/operations/{opId}` | Manage multi-operation machining setup sheets |
| `GET /camera/status`, `GET /camera/snapshot` | Shop camera configuration status and proxied JPEG/PNG/WebP snapshot |
| `POST /mcp` | Streamable HTTP JSON-RPC 2.0 MCP endpoint |
| `POST /jobs/{id}/pause`, `/resume`, `/cancel` | Job controls |
| `POST /control/hold`, `/resume`, `/halt` | Realtime controls |
| `POST /commands` | JSON `{"command":"..."}` |
| `POST /probes/plan`, `POST /probes` | JSON probe specification; execution requires `Idempotency-Key` |
| `GET /operations/{id}` | Asynchronous progress and outcome |

`POST /jobs`, job start, and probe execution return HTTP 202 and a `Location`
header. SSE retains the latest 256 events; a gap returns HTTP 409 and requires a
fresh status fetch. Slow subscribers are disconnected without blocking the reader.
Raw frame data in events is base64-encoded JSON bytes.
The default CLI event display omits wire traffic and repeated unchanged status;
`cncdeck events --json` includes all events as JSON Lines. Stationary captures
still retain their full event records.

Daemon clients accept `--url`; offline `inspect` does not need one. Use `serve --require-api-token` and set `CNCDECK_API_TOKEN` on daemon and CLI
to require bearer authentication; otherwise no token is required. The
daemon permits its own web interface and rejects cross-origin requests; it does
not enable CORS. The web login accepts the API token and keeps it only in memory.
Loopback listeners also reject unexpected Host headers. Remote deployment
and TLS termination are outside the current scope.

## Development and current validation

Run the unified offline validation pipeline (Go build, `go vet`, `go test -race`, frontend JS syntax check, strict CSP audit, plain-language audit, and the 6-scenario Playwright E2E suite against local simulators):

```sh
./scripts/validate-offline.sh
```

Or run individual checks directly:

```sh
go test -race ./...
go vet ./...
go test ./protocol -run '^$' -fuzz FuzzDecoder -fuzztime 5s
CGO_ENABLED=0 go build -o bin/cncdeck ./cmd/cncdeck
# Unified Playwright E2E suite (supports --only SCENARIO and --list):
uv run --with playwright playwright install chromium
uv run --with playwright python3 tests/e2e_suite.py
```

Behavioral coverage includes framing corruption/fragmentation, arbitrary binary
file contents, partial writes, serialized transactions, delayed replies, stale
Idle, reconnect, file retries/readback mismatch, transfer loss, idempotent starts,
manual tool-change waits, pause/resume/cancel/halt, probe failure and halt, SQLite
restart reconciliation, HTTP boundaries, and the complete stationary capture path
against the simulator. See [protocol notes](docs/PROTOCOL.md) and the
[hardware validation checklist](docs/HARDWARE.md).

Stationary checks passed on a physical Carvera Air
reporting firmware `2.0.0c`, using `--protocol legacy`: discovery, identity,
status/diagnostics, reconnect, and a 76-byte file upload/readback/list/delete cycle.
Reported positions stayed unchanged and measured spindle speed stayed at zero.
The machine was subsequently updated to 2.2.0c on 2026-10-24. Framed identity,
status, diagnostics, reconnect and G28.6 homing-state queries passed. Framed file
tests through 2097281 bytes, configuration backups, profile reconnect, TLO checks
and read-only preflight also passed. Real report fixtures are included for both
versions. Fixed-jaw indication and four-contact stock probing have also run on
the Carvera Air with the physical XYZ probe. The browser job workflow is tested
in the simulator. See [hardware validation](docs/HARDWARE.md) for the scope of
the recorded physical checks.

## Contributing

Please read [CONTRIBUTING.md](CONTRIBUTING.md) before opening an issue or pull request.

- **New machine / controller support is welcome** if you own the physical hardware and can test against it.
- **Bug reports must be paired with a fix PR.** Standalone issues without a corresponding PR are generally not worked on.
- **AI-generated spam** (including automated "CVE" / security slop reports and low-effort drive-by PRs) will be closed immediately without review. See [SECURITY.md](SECURITY.md).

## License

CNCdeck is released under the [MIT License](LICENSE). See [docs/THIRD_PARTY.md](docs/THIRD_PARTY.md) for Go module and embedded browser dependency licenses (including MIT, BSD-3-Clause, and LGPL-2.1 notices for `occt-import-js` / OpenCASCADE).

## Author

Built by Tim Smith ([@timbot on X](https://x.com/timbot)).
