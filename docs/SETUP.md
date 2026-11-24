# Stationary setup and program inspection

These features support Carvera Air community 2.2.0c. They work with the default
read-only daemon. They read configuration, tool state, and inputs; they do not
select tools, set offsets, run a probing cycle, reset, unlock, or execute G-code.

## Configuration backups and profiles

```sh
./bin/cncdeck config backup
./bin/cncdeck config list
./bin/cncdeck config show BACKUP_ID
./bin/cncdeck config diff BEFORE_ID AFTER_ID
./bin/cncdeck profile save --out .cncdeck/air.json BACKUP_ID
./bin/cncdeck profile show
```

Backups save the available selected SD files to `.cncdeck/configuration/ID/`,
with a SHA-256 manifest, directory mode 0700 and file mode 0600. Raw files can
contain network credentials. The API, profiles, diffs and events expose only
selected settings and metadata; file payloads are suppressed in wire events for
the rest of that connection. No EEPROM backup or restore is implemented.
Compressed configuration is preserved as opaque bytes rather than decoded.

The public settings are explicit `config.txt` values. Missing values remain
unknown; configuration defaults and EEPROM overrides are not inferred. The diff
compares the whole `config.txt` hash and selected settings, without displaying
credentials. It does not compare other backed-up files. No configuration writes
are provided.

A profile saves the target, protocol, model/device identity, firmware, selected
settings, and explicit XYZ travel/feed limits. A newer backup with a different
`config.txt` hash invalidates saved input checks and requires saving a new profile.
Take a new backup after changing firmware or configuration through another tool.
Changes made outside this service are not detected until queried.

After stopping the existing daemon, reconnect with the exported profile:

```sh
./bin/cncdeck serve --profile .cncdeck/air.json
```

Startup checks exact model/device identity and firmware. The profile supplies
connection settings; configuration history and input verifications remain in
the daemon's SQLite database. Use the same `--db`, or take a new backup and save
a profile in the new database. Profile files never grant storage, firmware
maintenance, or motion permissions. `--out` refuses to overwrite an existing file.

## TLO and probe checks

```sh
./bin/cncdeck tools
./bin/cncdeck tlo
./bin/cncdeck tool-check --tool 3 --tlo=-20.734 --tolerance 0.002
./bin/cncdeck probe-check --tool 3 --probe-type wired-touchplate
```

`tools` and its `tlo` alias query modal state (`$G`), coordinate offsets (`$#`),
tool measurements/setter position (`M493.4`), status and diagnostics. They report
the active and target tools, WCS/G92 offsets, current/reference measurements,
active TLO, setter position, and last probe result. XYZ distances are normalized
to millimeters; WCS rotations and rotary axes remain degrees. The raw responses
are included for inspection.

Active tool and TLO come from status `T` fields. The `$G` modal tool can differ.
Status and `$#` TLO must agree within 0.002 mm to pass consistency checks. The
firmware spells its offset report `[TL0:...]` with a zero; both `TL0` and `TLO`
are accepted. Current/reference tool measurements are preserved separately:
subtracting them does not always reproduce the active TLO. Last probe coordinates
may be old or come from homing.

`tool-check` requires an expected tool and optionally compares an expected TLO
with a tolerance (default 0.002 mm). The CLI summarizes the result; use `--json`
to inspect `passed` and `problems` in scripts.
A successful HTTP/CLI request alone does not mean the checks passed. A matching
offset is not proof that the installed tool was physically measured correctly.

`probe-check` also requires the probe and tool-setter inputs to be clear, an Idle
machine with spindle/laser off, and a completed manual probe input check for the
current profile, tool and TLO. Supported types are `wired-touchplate` and
`wireless-probe`. Wireless checks require expected tool 9999 or 999990–999999;
they never select that tool. Tool 0 needs additional configuration verification
and is not accepted as a wireless probe here. No automatic TLO calibration or
probing movement occurs.

## Physical input verification

An operator must be at the stopped machine. Run each check when its physical
input is accessible without moving an axis or changing a tool:

```sh
./bin/cncdeck inputs verify cover
./bin/cncdeck inputs verify probe
./bin/cncdeck inputs verify toolsetter
./bin/cncdeck inputs verify estop
```

The CLI asks for closed/open/closed for the cover and released/pressed/released
for the others. For the probe, make and release contact with the installed probe
or touchplate arrangement. For the tool setter, press and release its contact.
Keep the requested state steady, then press Enter. Each step requires three
stable diagnostic readings; a constant input cannot pass. EOF never confirms a
step. Input changes are entirely manual.

The cover check records the actual closed/open mapping. Probe, setter and E-stop
must report logical clear/active/clear; inverted wiring is reported, not silently
reinterpreted. Pressing E-stop may leave the controller in Alarm after release.
This software does not unlock it. Do the E-stop check last.

Checks expire after ten minutes and fail on disconnect, changed identity/profile,
position, tool or TLO. Starting a replacement check retires the previous one even
if the replacement fails. Completed checks persist in the database. A probe check
must be repeated after a tool or TLO change. Recheck after wiring/setup changes.

For separate operator confirmations, the same workflow is available as:

```sh
./bin/cncdeck inputs begin cover
./bin/cncdeck inputs sample --state closed CHECK_ID
# Physically open the cover before the next sample.
./bin/cncdeck inputs sample --state open CHECK_ID
# Physically close the cover before the next sample.
./bin/cncdeck inputs sample --state closed CHECK_ID
./bin/cncdeck inputs show CHECK_ID
```

## Inspecting a program without execution

```sh
# Entirely offline; no daemon or machine connection.
./bin/cncdeck inspect part.nc
./bin/cncdeck inspect --setup examples/inspection-setup.json part.nc

# Read-only machine queries plus saved profile settings; no program upload.
./bin/cncdeck preflight part.nc
```

Reports include a program hash, requested tools and actions, feed/spindle command
ranges, work/machine coordinate extents, and line-specific issues. The inspector
tracks units, absolute/incremental positioning, WCS changes, G92/TLO supplied by
setup, linear motion, G53, and XY arcs with I/J or R. Arc extrema include quadrant
crossings. Known minimum and maximum limits are checked independently; missing
limits are reported. Feed comparisons are conservative per-axis checks, not a
trajectory timing model.

The example setup is synthetic. Replace its values with independently checked
setup information; it is not the configuration of this Carvera. Without setup,
unknown initial positions, offsets and TLO prevent complete machine geometry.

Macros, expressions, canned cycles, rotary motion, non-XY arcs, unsupported codes,
and tool/offset changes are reported as incomplete. After commands with unknown
effects, subsequent geometry is not estimated. `geometry_complete` describes
geometry coverage only. Review `issues` and preflight `setup_problems` separately;
there is no “safe to run” result or collision model. Reports are snapshots and do
not authorize execution. Physical job execution remains disabled.

The fixed read-only commands were checked against community firmware commit
[`2c97111`](https://github.com/Carvera-Community/Carvera_Community_Firmware/tree/2c97111cb0bbd6d3edfac2c138963c0255248865),
particularly SimpleShell, Robot, Kernel and ATCHandler. Captured 2.2.0c responses
are in `carvera/testdata/community-2.2.0c-tools.json`.
