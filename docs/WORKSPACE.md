# Workspace

Use Workspace to set up the fixed jaw, place stock and find adjustable-jaw mounting holes. With `--live-jobs`, use the same setup to probe the installed jaw and clamped stock.


## Indicate the installed fixed jaw

Start the daemon with a saved framed Air 2.2.0c profile and `--live-jobs` or `--live-indication`. Use the same database as the saved setup. Save the fixed jaw on its actual holes, select the XYZ probe and smooth insert, and record the stock as removed. The stationary daemon remains the default.

1. Open **Workspace → Indicate → Review approach** with the machine homed and at its configured clearance Z. Compare the displayed holes to the installed jaw and check the straight XY path for the probe, holder and cable. Stay at the machine stop. **Move above insert** positions in XY at 300 mm/min and stops at clearance.
2. Look through the lid. The ball should be over solid metal at the middle of the fixed smooth insert, between its fasteners. If it is elsewhere, stop here and correct the setup. The approach uses saved plate-to-machine XY if available. With the SMW Air Rev 2 plate and original 15 mm anchor it can also estimate XY from the machine's Anchor 1 settings and the plate's stock dowel centerlines. That estimate depends on how the plate was installed. [SMW plate drawing and model](https://saundersmachineworks.com/products/makera-carvera-air-fixture-tooling-plate)
3. Choose **Review jaw probe** to open the plan. Opening or closing the review keeps the mill stationary. On reopening Indicate or reconnecting, CNCdeck compares the current machine XYZ with the overhead target. When they match, the face review is the primary button. Check that the full strip clears the installed adjustable jaw, fasteners and probe holder. Tick the confirmation and choose **Find and measure fixed jaw** to start. The cycle first touches the insert top at 90 mm/min. The maximum search is the lesser of 85 mm and the distance down to the current tool setter trigger Z. CNCdeck retracts vertically to clearance, traverses to the first station and descends just outside the face while monitoring the probe. Unexpected contact on that descent stops the sequence.
4. CNCdeck seeks the face at 30 mm/min with up to 6 mm of travel. A contact 2.5–5.5 mm from the nominal start establishes the first station. CNCdeck backs off 1 mm and takes five fine contacts at the measured height. After the fifth contact it backs off the face and returns vertically to the starting clearance Z. A missed contact, invalid report or failed position check stops further commands. Inspect the machine before recovery. The physical machine stop works independently of Wi-Fi.
5. Read the angle, change across the span, fit residual and estimated machine XY face midpoint. The estimate uses the configured ball radius. Probe pretravel and runout affect accuracy. Adjust the jaw physically if needed. Use **Measure again** to start another measurement.

Reviews expire after two minutes. Changing the saved setup, moving the probe, reconnecting, or halting requires a fresh review. CNCdeck checks the reported probe tool, TLO, feed override, homing, spindle, probe input, configured travel and modeled fixture envelopes. The operator checks physical clearance. TLO measures tool length. Lateral probe calibration and measured plate datums are separate.

Readings are saved against the machine, fixed mount and probe setup. Replacing stock preserves them. A remount retires the previous result. A single face measures angle and normal position. Stock placement uses the plate reference. The live stock probe uses the measured jaw face and top to refine the probe stations. Indication leaves work offsets alone. For jog controls see the [Makera Air controller manual](https://wiki.makera.com/en/Air/Manual/Air-software). For the contact report see the [2.2.0c probe implementation](https://github.com/Carvera-Community/Carvera_Community_Firmware/blob/2c97111cb0bbd6d3edfac2c138963c0255248865/src/modules/tools/zprobe/ZProbe.cpp#L806-L897).

## Locate stock and set G54

Use the SMW smooth inserts, the saved fixed-jaw top and face measurement, rectangular stock aligned with X and Y, and the calibrated XYZ probe. In **Locate stock**, choose **Probe stock** after clamping the stock. Set the Y search buffer in the review. It defaults to 10 mm per side and changes where the front and back searches start and end. The probe meets the top near its center, then approaches the −X, −Y and +Y faces near their centers. The ball needs room to descend beside the stock at each side, with the stem and holder clear. CNCdeck checks the side stations against the measured top height before descending. A failed contact stops the cycle. When starting below clearance, the review can include a straight-up retract if the modeled path clears the stock and fixtures. The cycle verifies clearance Z before the first XY move.

**Set G54** writes the two measured minimum edges and top surface as the work origin. XY uses the configured probe ball radius. Z uses the probe's measured length. CNCdeck reads back G54 from the firmware before allowing a job review. The two Y contacts give the measured Y span after correcting for the ball diameter. When stock seats against the registered fixed jaw on +X, CNCdeck also calculates the X span using that face at the Y of the left contact, within the indicated span. CNCdeck displays both results alongside G54 and keeps the rough dimensions in Setup. Thickness and underside Z require separate information. [Carvera Community Firmware 2.2.0c G10 implementation](https://github.com/Carvera-Community/Carvera_Community_Firmware/blob/2c97111cb0bbd6d3edfac2c138963c0255248865/src/modules/robot/Robot.cpp#L644-L733).

Use **Prepare XYZ probe** if coming from a cutter. The tool change and cutter length routine use the Air's native parking and setter cycle. Confirm when the new tool is installed. An uploaded job still needs a start review with the measured G54 and the tool specified by CAM. [Air tool and probing workflow](https://wiki.makera.com/en/Air/Manual/Air-software).

## Open the workspace

Open `/#workspace` on a daemon built with workspace support. To work separately
from an already connected hardware daemon, start an independent simulator:

```sh
cncdeck serve --listen 0.0.0.0:8081 --db .cncdeck/workspace-preview/state.db
```

Open `http://HOST_LAN_IP:8081/#workspace` from another device. No token is required
by default. Add `--require-api-token` and set `CNCDECK_API_TOKEN` to enable login.
Use `--listen 127.0.0.1:8081` if the preview should be local-only.

This command has no `--target` or hardware profile. It starts its own simulator.
Do not restart the hardware daemon just to inspect a workspace preview.
If an existing preview uses `.carvera/workspace-preview/state.db`, continue to
pass that exact path; its saved setup and model cache remain valid. See the
[rename compatibility notes](../README.md#existing-installations).

The initial setup contains an SMW Carvera Air M6 plate, one Gen3 Hobby Mod Vise,
and **example** 120 × 80 × 20 mm stock. Edit dimensions, bottom-center position,
XY angle, independent jaw mounts, supports, probe envelope and planned work origin. Save
explicitly. Editing or saving never writes G54 or changes a physical fixture.
Setup revisions and simulation records are stored in the daemon's SQLite database,
scoped to its target. Concurrent edits and old measurement plans are rejected.

## Frames and geometry

All setup dimensions use millimeters and Z up. The plate frame starts at the
lower-left corner of its bottom surface. Each jaw frame starts at its own CAD ledge tip at base-bottom Z. Fixed and
adjustable components retain the source CAD XY directions; their bases sit on the
plate top. Support height is relative to that base. Legacy coupled pose/opening
fields remain migration metadata and no longer drive the assembly. Stock
position is its bottom center. Work origin and XY rotation define a *planned*
G54 frame relative to the plate. It is not the machine's live G54.

`machine_from_plate` is optional metadata. Machine registration remains unverified;
live probe planning uses it when provided. The scene displays planned geometry.
Unknown probe hardware is permitted. All probe envelopes are unverified assumptions,
and the workspace cannot mark a probe as physically verified.

The plate catalog contains **281 actual nominal M6 XY positions** extracted from
SMW's Rev 2 STEP, dated 2025-04-02. It includes omissions around other mounting
features; it is not a filled regular grid. Stable IDs encode plate coordinates
(e.g. `M6-X073-Y171`). Plate size is 306 × 222 × 17.78 mm in CAD, rounded to
17.8 mm in the published drawing and existing setups. Both are accepted.
Fallback cutout shading remains approximate; other mounting/accessory bores are
not selectable M6 fixture holes. Physical plate revision is unverified.

The pinned Hobby Gen3 metric STEP (2025-03-12) establishes fixed-base bolts
120 mm apart, locating pins 20 mm behind the bolts, and two adjustable slots
with 20 mm center travel. The four component extents are extracted in assembly
coordinates. The actual CAD base width is 133.71576 mm; the drawing's
`5.04 in [133.7 mm]` pair is inconsistent. Published support height is
25.400 ± 0.038 mm. These are nominal dimensions, not installation measurements.

### Setup journeys

The live workspace resumes from the saved mount, indication and stock setup. The simulator has its own indication and stock measurement controls.

**Set up fixed jaw** is the occasional five-step journey:

1. **Fixed jaw:** choose the orientation with **Rotate setup 90°**, then choose a
   real left bolt hole from the list or select it in top view. Rotation is also
   available after mounting. The other bolt and locating pins must match the plate. Select the smooth
   insert profile or retain custom geometry. Invalid mounts cannot be saved.
2. **Indicate:** for a live sweep, remove stock and choose **Record stock removed**
   if the setup still shows stock. CNCdeck checks for an XYZ probe and smooth
   inserts before offering the motion review. In the simulator, hide stock from
   the preview, plan five contacts and simulate a face measurement. Alignment error and normal offset are shown; re-measurement
   is explicit. Only physical adjustment aligns a jaw. The fit does not determine
   along-face origin, support height or out-of-plane tilt. It never becomes a
   hardware-verified reference. Continuing with the nominal face is also possible.
3. **Stock:** enter rough length, width and height, choose built-in parallels or a
   custom support height, and set the along-face offset. **Place stock & continue**
   derives position and orientation from the reference and support, saves the local
   setup, then opens adjustable-jaw placement. To retain manual XYZ, enter the
   coordinates and use **Save setup**. The normal placement action recalculates XYZ.
4. **Adjustable jaw:** find mounting positions for this stock without moving the
   fixed reference. Search immediately previews the first result and shows the number of alternatives.
   Select another preview and use a candidate, or choose holes and slot adjustment
   manually. Searches leave the saved setup unchanged and show no-fit reasons. Fine adjustment uses the actual 20 mm slot travel (−10 to +10 mm).
5. **Locate stock:** probe the clamped stock and set G54. In the simulator the last step is **Check**, which exercises stock contacts with virtual geometry.

**Replace stock** starts at Stock and has only the last three steps. It retains
fixed-jaw registration across stock changes and adjustable-jaw moves. When the
live workspace reopens, it uses the saved mount, indication and stock state to
open Indicate, Stock, Adjustable jaw or Locate stock. Selecting **Place stock & continue** retires the old stock measurement even if the new stock has identical dimensions. Older setups with an operator clamp report can be edited after releasing the stock and choosing **Stock released**. Continuing between steps saves local edits; **Save
setup** remains available for changes made without advancing. Save buttons are
disabled when the draft matches the saved setup. Repeating an unchanged API save
keeps the revision, timestamp and history unchanged; stale revisions still fail.

The view labels the **Fixed jaw** in orange and the **Adjustable jaw** in blue-gray;
labels follow their components when rotating the setup or orbiting the camera.

**Rotate setup 90°** explicitly creates a rigid draft of the selected fixed jaw,
adjustable jaw and associated stock. It centers the combined footprint of both
jaws on the plate. With mounting holes selected, it chooses the valid pattern
closest to center. With free jaws, it leaves the holes unassigned. Offset stock
can limit how closely the jaws can be centered. Rotation requires the jaws and
associated stock to fit inside the modeled rectangular plate boundary. Relative placement and
slot adjustment are preserved. Saving requires physical repositioning and renewed
fixed-face indication/seating/clamping review. A physically clamped setup cannot
be rotated. Changing the fixed mounting hole also carries the adjustable jaw and associated
stock by the same transform in the draft. Its real hole IDs are recomputed and
invalid patterns are reported. Adjustable-only changes retain stock position.
Canvas dragging orbits the camera; hole selection places jaws. Advancing or
switching steps exits hole selection.

Moving or remounting the fixed jaw, even on the same holes, or changing its
reference geometry makes registration stale. Dependent stock seating, clamping,
measurement and clearance results require review. Old measurements remain history;
up to 20 prior face fits are retained. The ±0.02° indication review threshold and
±0.1 mm contact-gap comparison are software thresholds, not acceptance specifications.

### Smooth inserts and built-in parallels

The separately published SMW S1822 Gen3 M5 insert model establishes a
95.504 × 12.7 × 8.6995 mm bar. Its four M5 holes match the vise's CAD axes; the
slot floor and bar height put its top at 29.5275 mm above the jaw base. Stock rests
on the 25.4 mm built-in parallels, leaving 4.1275 mm of nominal clamping face.
The contact plane is 1.905 mm behind the ledge tip. This assembly relationship is
inferred from matching vendor geometry, not measured hardware. Source hashes,
entity references and dimensions are in `workspace/smw_smooth_insert_s1822.json`.

New setups use this nominal profile. Existing saved setups keep their original
custom/unknown offsets and stock positions; choose **SMW smooth inserts · M5**
explicitly to adopt it. Adoption invalidates the old reference and dependent results
without moving stock. The profile has fixed nominal contact offsets; choose custom
geometry to edit them. Indication height (default 28.4 mm) and sample span (60 mm)
remain configurable planning assumptions.

The scene shows cached insert CAD when available and a dimensioned fallback when
not. Clearance includes insert envelopes. Actual seating, fasteners, tightening,
clamp force, physical plate revision and probe calibration remain unverified.
A visual mesh or successful simulation does not establish collision safety.

### Planning relocation of both jaws

**Plan both jaws** complements the normal fixed-reference workflow. Enter proposed stock
XYZ and search real fixed bolt/pin positions and adjustable slot-bolt pairs. The
search checks right-angle mounting, slot travel, stock/contact/support assumptions,
plate outline, shared holes, component overlaps and stock against other fixtures.
Candidates put aligned jaws first, then the smallest lateral offset along the
fixed face. For equal alignment they favor preserving the fixed jaw, then shorter
weighted translation and rotation. Alignment is measured in the jaw frame, so it
works for both side-by-side and top-and-bottom arrangements. The UI labels mounts
**Aligned** or gives their offset in millimeters. If no aligned mount fits, offset
alternatives are explicitly identified. The JSON `reposition_score` remains a
movement metric for compatibility, not the overall ordering; `jaw_offset_mm`
reports the signed lateral offset (zero means aligned). Up to 24 alternatives are returned, with rejected-constraint counts and
no-fit explanations. A selector presents one candidate at a time with nominal lateral overlap at each jaw;
this is not a clamping-force calculation. Rectangular plate/fixture envelopes can reject usable placements;
plate cutouts, installed insert contact and machine enclosure clearance are incomplete.

**Preview** changes only the scene. It leaves the installed setup and
registration unchanged. **Save intended setup** saves a separate `intended_setup`
record with moved-jaw flags and physical repositioning/reverification requirements.
It also leaves installed jaws, stock and physical-clamp records unchanged. The
intended stock needs seating/clamping review; moved fixed jaws require a new
indication, while an unchanged fixed jaw retains its existing certainty level.
Candidates are checked again at commit, and stale or edited candidates are rejected.
There is no physical execution or automatic adoption endpoint. Carrying out the
intended setup remains separately authorized physical work.

Schema 1/2 setups migrate to schema 3 in memory without writing on read. Separate
jaw poses are derived from the former coupled pose/opening, preserving nominal
component locations, hole identities, original legacy fields and stock coordinates.
No registration or physical seating/clamping is inferred. Previously free placements
remain unmounted until explicitly assigned holes. Save persists a normal history
revision. Database paths, model caches and hardware connections are unchanged.

`workspace/smw_air_m6_rev2.json` records source URLs, SHA-256 hashes, STEP entity
IDs, component extents and frame notes. Reproduce it from locally downloaded
originals (not bundled CAD):

```sh
python3 scripts/extract_smw_geometry.py /path/to/workspace-models /tmp/smw.json
cmp workspace/smw_air_m6_rev2.json /tmp/smw.json
python3 scripts/extract_smw_insert.py /path/to/insert.step /path/to/vise.step /tmp/insert.json
cmp workspace/smw_smooth_insert_s1822.json /tmp/insert.json
```

The extractor rejects changed source hashes; a different vendor revision requires
review. It converts STEP inches by 25.4 and translates plate XY by (+153,+111).
Do not infer installed clearance or accuracy from nominal metadata or a mesh.

Sources:

- [SMW Air plate and STEP/drawing downloads](https://saundersmachineworks.com/products/makera-carvera-air-fixture-tooling-plate)
- [Gen3 Hobby Mod Vise and STEP/drawing downloads](https://saundersmachineworks.com/products/modular-vise-system-hobby-gen3)
- [Vise tolerance drawing](https://saundersmachineworks.com/cdn/shop/files/Gen3_Hobby_Modular_Vise_Tolerances.pdf)
- [Smooth inserts, STEP and drawing](https://saundersmachineworks.com/products/smooth-jaw-insert-for-modular-vise)
- [SMW terms](https://saundersmachineworks.com/policies/terms-of-service)

## Vendor CAD and imports

No vendor CAD or derived vendor meshes are bundled. The three catalog download
buttons fetch STEP files directly from SMW on request. Existing verified cache
entries are reused; this is not a vendor-update detector. A catalog uses fixed
HTTPS URLs and rejects redirects outside the vendor host. Arbitrary URL fetching
is not exposed.

Import accepts STEP/STP and STL files up to 32 MiB. The cache records source URL
(or local import), original filename, size, date, and SHA-256. Original bytes are
verified before conversion. It is stored in `workspace-models` beside the daemon
database, or in `--model-directory`. Keep this directory out of version control.

STEP is tessellated locally in a browser worker with occt-import-js, using a
0.15 mm linear deflection. STEP units are converted to millimeters. **STL has no
unit metadata and is assumed to use millimeters.** The converted mesh is saved
in the local cache and works offline. Conversion has a 45-second limit. Meshes
are limited to 500,000 vertices and 1,000,000 triangles. No mesh URLs, textures,
or executable model content are accepted by the cache API.

`View cached CAD` shows source geometry separately from the installed setup.
For the SMW plate, `Use CAD minimum as plate origin` explicitly translates its
minimum XYZ corner to the local plate origin. Translation and XYZ rotation can
then be edited in Settings. This is only visual registration. It does not replace
the nominal plate envelope used for planning. If a cached mesh is missing,
simplified geometry remains available with a message.

When the pinned Gen3 STEP has been downloaded and converted locally, its four
base/jaw meshes follow their independent nominal mounting transforms in the assembled
workspace. With no cached conversion, CAD component boxes provide a fallback.
Unrecognized revisions and arbitrary imported models remain source previews;
they are not silently assigned the pinned mounting pattern. The separately cached
smooth-insert model follows the selected nominal insert profile. No vendor models
are distributed. Legacy free placements retain their derived nominal jaw poses and are explicitly
unmounted until attached to catalog holes.

## Measurement previews

- **Top plane:** three non-collinear top contacts; estimates top elevation.
- **Corner + top:** one contact on each of two adjacent sides, plus top contacts.
  Length, width and XY angle remain assumed.
- **Sides + top:** two contacts on each opposing side, plus top contacts. The
  synthetic rectangular-stock fit estimates center, width, length and XY angle.

Thickness is reported only when a support plane is independently declared known;
it still depends on the stock being seated on that plane. Otherwise the visual
fit uses estimated thickness and labels the inferred bottom elevation.

Search distances, feeds and clearance are configurable for previews. Routes include
approach, search, retract, lift and traverse segments. Checks include approximate
plate/jaw envelopes and the configured probe ball, stem and body, plus stock
placement uncertainty during travel. An intersecting route prevents simulation.
The initial position is hypothetical, not the live spindle position.

The simulator intersects planned searches with a synthetic rectangular stock solid.
The UI example changes position by (+0.6, −0.4, +0.3) mm and size by
(+0.4, −0.2, +0.1) mm. API requests can change those values and XY angle. It models
ideal contact with no trigger pretravel, runout, compliance, noise, or stopping
delay. It is not a mechanical clamping or material simulation.

No-contact, already-triggered and interrupted scenarios preserve failure/partial
records without producing a stock fit. Every result is explicitly simulated and
tied to a setup revision. Cyan fit outlines are separate from estimated stock;
they do not overwrite the saved setup or any machine offsets.

Physical implementation still requires probe identification, polarity/input checks,
tip and TLO calibration, machine registration and limits, measured stopping/overtravel
allowances, tool-holder/spindle/cable clearance, and separately authorized commissioning.

## Setup preflight

This offline preview accepts G-code in the planned G54 frame and transforms its
extents into plate coordinates, including the planned XY rotation. It reports
possible overlap with approximate fixture envelopes. G53 and unmapped work systems
are explicitly unsupported. Unknown initial position, unsupported commands and
other incomplete geometry remain visible.

The `move_clearance` result also checks individual **G0/G1** segments in planned
G54 coordinates against oriented component boxes. With no tool dimensions, it
checks only the tool-tip centerline. The optional **Assumed tool & initial position**
controls supply maximum exposed diameter/stickout and holder diameter/length.
Checks sweep those vertical envelopes analytically; rendered meshes play no role.
The UI draws checked segments orange, possible overlaps red, and lists line numbers.
Rapid/holder overlap with estimated stock plus placement uncertainty is reported; cutting/material removal is
not simulated. A rapid is assumed straight; firmware rapid trajectories remain
unverified. Results are local previews, not physical clearance approval.

Initial XYZ is unknown unless explicitly supplied as a software assumption in
planned G54 millimeters. A first absolute XYZ move can establish the endpoint
for subsequent moves but its own unknown start remains skipped. Arcs/helices,
G53, unmapped work systems, unknown modal state and unsupported commands remain
explicitly skipped/incomplete. At most 10,000 interpreted moves are retained;
truncation and unrecorded motion counts remain visible. Later paths after commands
that invalidate interpretation are not guessed.

`path_coverage_complete` describes only supported interpreted paths;
`assembly_geometry_complete` remains false. Unmodeled fasteners, spindle,
cables/enclosure, physical registration, real tool dimensions and live offsets
prevent a collision-safety claim. Component boxes and expanded corners can
report false positives. The existing `/gcode/preflight` retains its separate
machine-inspection behavior. Workspace API options are `tool` (diameter_mm,
stickout_mm, holder_diameter_mm, holder_length_mm) and optional
`initial_work_position_mm: [X,Y,Z]`; CLI uses the centerline-only default.

## CLI and API

```sh
cncdeck workspace --url http://127.0.0.1:8081
cncdeck workspace show --url http://127.0.0.1:8081 --out setup.json
cncdeck workspace save setup.json --url http://127.0.0.1:8081
cncdeck workspace download smw-air-m6 --url http://127.0.0.1:8081
cncdeck workspace download smw-hobby-gen3-m6 --url http://127.0.0.1:8081
cncdeck workspace download smw-smooth-insert-m5 --url http://127.0.0.1:8081
cncdeck workspace import my-fixture.step --url http://127.0.0.1:8081
cncdeck workspace plan rectangle --url http://127.0.0.1:8081
cncdeck workspace simulate PLAN_ID --dx 0.6 --dy -0.4 --url http://127.0.0.1:8081
cncdeck workspace preflight part.nc --url http://127.0.0.1:8081
cncdeck workspace measurements --url http://127.0.0.1:8081 --json
cncdeck workspace jaws show --url http://127.0.0.1:8081
cncdeck workspace jaws mount --jaw fixed --hole M6-X073-Y171 --save --url http://127.0.0.1:8081
cncdeck workspace jaws smooth-inserts --save --url http://127.0.0.1:8081
cncdeck workspace jaws rotate-setup --rotation 90 --url http://127.0.0.1:8081
cncdeck workspace jaws plan-face --url http://127.0.0.1:8081
cncdeck workspace jaws simulate-face --error-mm 0.15 --error-degrees 0.12 --save --url http://127.0.0.1:8081
cncdeck workspace jaws place-stock --support 25.4 --along 0 --save --url http://127.0.0.1:8081
cncdeck workspace jaws search --mode adjustable --out adjustable.json --url http://127.0.0.1:8081
cncdeck workspace jaws search --mode both --stock-x 110 --stock-y 130 --stock-z 20 --out candidates.json --url http://127.0.0.1:8081
cncdeck workspace jaws commit --candidates candidates.json --index 1 --url http://127.0.0.1:8081
```

Jaw mount/stock/simulation commands preview by default; `--save` writes local
records only. Candidate `commit` explicitly writes a separate intended setup.
Edit `removed_for_setup` and reference assumptions through the workspace editor or
setup JSON when planning a face obstructed by stock. `report-clamped` and
`report-released` require `--operator-reported`; they record observations only.

CLI output is readable by default; `--json` preserves full data. CLI model downloads
cache originals. Conversion happens when a browser requests a CAD view.

| Endpoint | Operation |
|---|---|
| `GET /workspace`, `PUT /workspace` | Read/save setup with revision comparison |
| `GET /workspace/catalog`, `/workspace/history` | Sources and setup history |
| `GET /workspace/fixtures` | Pinned nominal hole/mounting catalog |
| `POST /workspace/fixtures/preview` | Read-only legacy mounting status; coupled mutations rejected |
| `POST /workspace/jaws/preview` | Draft independent mounting, explicit stock placement, simulated clamp and checks |
| `POST /workspace/jaws/indication/plan`, `/simulate` | Five-contact reference plan / simulated face fit |
| `GET /workspace/jaws/indication/position` | Compare current machine XYZ with the saved insert target and clearance Z. Opening a tab preserves an existing motion review. |
| `POST /workspace/jaws/indication/review`, `/run` | Review an overhead approach, top and face search, or staged sweep. Execute one reviewed move or cycle with explicit confirmation. |
| `POST /workspace/jaws/search` | Separate adjustable-only or both-jaw candidate search |
| `POST /workspace/jaws/commit` | Persist intended setup; installed geometry remains unchanged |
| `POST /workspace/jaws/clamp-report` | Record explicit operator clamp/release observation; no hardware command |
| `GET /workspace/models` | Local cached-model metadata |
| `POST /workspace/models/download` | Download a known catalog entry |
| `POST /workspace/models/import?name=FILE` | Import raw STEP/STL bytes |
| `GET /workspace/models/{id}/original` | Verified original bytes |
| `GET`, `PUT /workspace/models/{id}/mesh` | Read/save validated converted geometry |
| `POST /workspace/plans` | Create and persist a software-only contact plan |
| `POST /workspace/measurements/simulate` | Record synthetic contacts and fit |
| `GET /workspace/measurements` | Simulation history |
| `POST /workspace/preflight` | Offline extents and supported individual-move checks |

There is no workspace endpoint for physical execution or applying a work origin.

## Verification

`go test -race ./...` covers coordinates, measurement observability, rotated stock,
fixture/probe collisions, failure cases, model checksums, mesh validation, revisions,
and zero workspace wire commands on a read-only connection. `go vet ./...` checks Go.

`tests/workspace_smoke.cjs` starts its own temporary simulator. It uses Playwright
and an installed Chromium, checks authentication, editing, simulation, STL import,
view lifecycle and mobile layout, and does not accept a hardware URL.

```sh
CNCDECK_PLAYWRIGHT_MODULE=/path/to/node_modules/playwright \
CNCDECK_TEST_BROWSER='/Applications/Google Chrome.app/Contents/MacOS/Google Chrome' \
node tests/workspace_smoke.cjs
```

`tests/jaws_smoke.cjs` (also available through `tests/fixtures_smoke.cjs`) starts
its own simulator and verifies real canvas hole picking, indication/re-measurement,
independent adjustable selection, explicit stock placement, simulated clamping and
stock probing, invalidation, both-jaw preview/commit isolation, physical-clamp locks,
save/reload, the fixed-first and recurring-stock journeys, smooth inserts, grouped
rotation, expanded workspace height, clearance-panel spacing, the orange theme and
narrow-screen layout. Run it with the same browser
variables. Go tests additionally cover all four mounting rotations, slot limits,
no-fit constraints, stale/tampered candidates, migration and persistent history.
