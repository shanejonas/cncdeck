# End-to-End Testing Guide

CNCdeck controls real machine motion, probing, and multi-tool cutting programs.
Unit tests inside individual Go packages verify math and state machines, but
they do not exercise the compiled binary, HTTP routing, JSON serialization,
SQLite persistence, embedded frontend assets, or multi-megabyte real CAM
programs end to end.

This document defines the 4-tier E2E testing ladder, what each tier proves,
the invariants every E2E test must enforce, and how to maintain the real-part
fixture corpus under `testdata/e2e_parts/`.

## 1. The 4-Tier Testing Ladder

| Tier | Entrypoint | Runs Against | What It Proves | What It Does Not Prove |
| --- | --- | --- | --- | --- |
| **1. Go Package Integration** | `go test -race ./...` (incl. `workspace/e2e_fixture_integration_test.go`, `carvera/job_review_test.go`) | In-process Go packages + in-process simulator with injected probe triggers | Cutting physics, dexel CAD diff, OptiPath feed clamping, Op 2 breakthrough, and post-probe job-review gates under `-race` | Compiled binary startup, HTTP routing/auth/CSRF, JSON field wiring, browser UI |
| **2. Live Daemon Real-Part API E2E** | `python3 tests/e2e_real_parts.py` (step 9 of `./scripts/validate-offline.sh`) | Compiled `bin/cncdeck serve` process + temp SQLite DB + `testdata/e2e_parts/` | Full HTTP pipeline on real 25k–115k-line SolidCraft + CamCraft jobs: tool import, CamCraft export round-trip, STL auto-mesh import, CutSim + CAD diff, OptiPath + negative plunge-clamp check, XY rotation, Op 2 breakthrough, setup sheets, async job upload | Browser rendering, live hardware motion, virtual probe-contact triggers |
| **3. Live Browser UI E2E** | `scripts/verify-ui-graph.py --live`, `tests/e2e_suite.py`, `tests/ux_storyboard.py` | Compiled `bin/cncdeck serve` process + headless Chrome | Cold-start onboarding, UI graph invariants, strict CSP, responsive `1440×900` and `1024×768` layouts, 3D workspace, pendant/gamepad, and operator journeys | Full 100k-line CAM payloads (uses compact synthetic G-code for speed) |
| **4. Hardware-in-the-Loop (HITL)** | `docs/HITL_COMMISSIONING.md` | Physical Carvera Air connected to a local CNCdeck host | Physical homing, continuous jogging, 3D probing, jaw indication, tool changes, spindle/vacuum interlocks, actual metal cutting | Automated CI regression (operator-supervised) |

### Core Rule: Package Tests Alone Do Not Verify Daemon Behavior

Whenever you change G-code parsing, CutSim, OptiPath, tool library import/export,
CamCraft bundle export, workspace transforms, job queue handling, or HTTP API
handlers, you must verify the change against the **compiled `bin/cncdeck`
binary** via `./scripts/validate-offline.sh` (which builds `bin/cncdeck` and
runs Tiers 1, 2, and 3 automatically).

## 2. Invariants Every E2E Test Must Enforce

1. **Check untruncated counters, not just capped detail lists.**
   Large 3D programs can emit thousands of physics warnings. CutSim caps
   `warnings` details at 250 entries per warning code (2,000 total), while
   `warning_counts` reports exact totals across every line in the program.
   E2E assertions must always check `warning_counts` in addition to inspecting
   sample `warnings` entries.
2. **Strive for zero errors and warnings; pair clean fixtures with negative regression tests.**
   Treat "expected warnings" as an anti-pattern. When real CAM fixtures emit
   CutSim or preflight warnings, investigate whether the root cause is an
   over-aggressive CAM parameter or a simulator physics/discretization bug and
   fix it rather than normalizing warning noise. Every safety or physics limit
   must be tested in both directions against the live daemon:
   - *Positive check*: Clean CamCraft fixtures produce `0` CAD gouges, `0`
     post-OptiPath `spindle_power_limit`, `excessive_mrr`,
     `excessive_depth_of_cut`, `excessive_deflection`, `excessive_plunge_rate`,
     `excessive_chip_load`, `depth_exceeds_flute_length`, `rapid_in_stock`, and
     `through_cut_into_parallels` warnings, `<= 180 W` peak spindle power, and
     exact Op 2 finished part thickness.
   - *Negative check*: Deliberately unsafe G-code (for example, a `240 mm/min`
     vertical plunge in `6061-T6`) is flagged before optimization (`>= 1`
     `excessive_plunge_rate` warning) and clamped cleanly by
     `POST /workspace/optimize-feed` (`0` warnings after optimization).
3. **Use zero external or machine-specific paths.**
   All tracked E2E scripts (`tests/e2e_real_parts.py`, `tests/e2e_suite.py`,
   `scripts/verify-ui-graph.py`) must read only from files tracked in this
   repository (`testdata/`, `docs/`, `bin/cncdeck`) and write transient state
   exclusively into a temporary directory deleted on exit.
4. **Verify async operations to completion.**
   Endpoints that return HTTP `202 Accepted` (such as `POST /jobs` or tool
   changes) must be polled via `GET /operations/{id}` until reaching a terminal
   state (`completed`, `failed`, or `cancelled`) before asserting downstream
   state.

## 3. Real-Part Fixture Corpus (`testdata/e2e_parts/`)

Each fixture directory under `testdata/e2e_parts/<part_id>/` represents a real
two-setup (`Op 1 G54` + `Op 2 G55`) `6061-T6` billet aluminum project generated
with SolidCraft CAD and CamCraft CAM (`Makera Carvera` post-processor,
`76.5 × 64.0 × 28.15 mm` stock, SMW Mod Vise):

```text
testdata/e2e_parts/
  metrology_block/
    metrology_block.stl     # Binary STL target part
    op1_g54.nc              # Multi-tool Op 1 (T11, T1, T40, T50, T51, T52)
    op2_g55.nc              # Op 2 hat facing (T11) -> 18.50 mm thickness
  machinist_valet/
    machinist_valet.stl     # Binary STL target part
    op1_g54.nc              # Multi-tool Op 1 (T11, T1, T52)
    op2_g55.nc              # Op 2 hat facing + magnet pocket (T11, T1) -> 18.50 mm
  smw_workstop/
    smw_workstop.stl        # Binary STL target part
    op1_g54.nc              # Multi-tool Op 1 (T11, T1, T52)
    op2_g55.nc              # Op 2 hat facing (T11) -> 18.50 mm
  wave_showpiece/
    wave_showpiece.stl      # Binary STL sculpted 3D surface target
    op2_cradle.stl          # Binary STL 3D-printed Op 2 soft-jaw cradle
    op1_g54.nc              # Multi-tool 3D surfacing Op 1 (T11, T1, T20, ~115k lines)
    op2_g55.nc              # Op 2 hat facing (T11) -> 18.93 mm
```

### Adding or Refreshing a Fixture

1. Export the tool library (`GET /camcraft/tools.camtools`), machine definition
   (`GET /camcraft/machine.mch`), and fixture STL (`GET /camcraft/fixtures.stl`)
   from CNCdeck so CAM uses the exact shop tool crib and Carvera Air envelope.
2. Verify in CamCraft (`verify` returns `gate.ok = true`, `0` findings) with
   `plunge_feed <= 120 mm/min`, full-stock facing (`source: "stock"`), and
   gentle helical/ramp entries (`helix_angle: 3`, `helix_pitch: 0.4`,
   `ramp_feed: 150`) on 3D pocket operations.
3. Post separate `G54` and `G55` files using the `Makera Carvera` post into
   `testdata/e2e_parts/<part_id>/op1_g54.nc` and `op2_g55.nc`, alongside the
   binary STL(s).
4. Register the part metadata and expected assertions in both
   `workspace/e2e_fixture_integration_test.go` and `tests/e2e_real_parts.py`.
5. Run `./scripts/validate-offline.sh` to confirm all tiers pass.

*Corpus size policy*: The initial four-part corpus is ~13 MB and stays tracked
in git so offline validation works with zero network setup. If the corpus grows
materially larger (e.g., >50 MB), move binary fixtures to a versioned release
asset or separate fixture repository with a checksum-verified fetch script.

## 4. Simulator Scope and Known Boundaries

When `bin/cncdeck serve` runs without `--target`, it starts the built-in
Carvera Air simulator automatically. The standalone CLI simulator exercises
framing, telemetry polling, tool changes, continuous/step jogging, SD uploads,
and all workspace/CAM/OptiPath APIs.

Currently, the standalone CLI simulator does **not** simulate virtual stock or
vise contact surfaces for 3D probe triggers (`G38.2`). As a result:

- `tests/e2e_real_parts.py` verifies job upload (`POST /jobs` -> `completed`)
  and confirms that `POST /machining/jobs/{id}/review` enforces its pre-probe
  workholding safety gate when no vise/stock has been indicated.
- Post-probe job review, shifted-WCS invalidation, and surface-map probing are
  verified with injected probe triggers in `carvera/job_review_test.go` and
  `carvera/*_test.go` (Tier 1) and on real hardware in
  `docs/HITL_COMMISSIONING.md` (Tier 4).

Future improvement: wiring virtual vise and stock contact geometry into the
CLI simulator will allow `tests/e2e_real_parts.py` to also execute live jaw
indication, 3D corner probing, Z surface mapping, and full post-probe job
review + simulated run execution end to end.
