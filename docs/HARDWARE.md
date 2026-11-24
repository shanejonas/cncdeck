# Hardware validation status

Stationary validation completed on 2026-10-23 local time (2026-10-24 UTC):

- Passive discovery found a Carvera Air with no controller connected. UDP
  advertisements came from port 4444 to port 3333.
- Model query returned `CA1`; version query returned `2.0.0c`.
- That firmware installation used the legacy text protocol, not the newer frame
  format. Select it explicitly with `--protocol legacy`.
- Status, diagnostics and TCP reconnect passed. The machine reported Idle,
  unchanged machine/work coordinates, and zero measured spindle speed.
- A 76-byte text file was uploaded, downloaded, compared exactly, listed with
  matching name/size, deleted, and confirmed absent from the directory.
- No motion, spindle, probe, home, unlock, reset, tool-change, or execution
  command was sent. The service disconnected after the checks.

The final local capture is
`.carvera/capture-legacy-storage-shortnames-20261024T0340Z/summary.json` and its
`events.jsonl`. Capture directory names identify runs; timestamps inside the
records are the measured times. An anonymized text-response fixture is included
at `protocol/testdata/community-2.0.0c.json`.

An initial test used a longer filename. The firmware listed a shortened name
and rejected deletion with the original name. Readback under the listed name
matched the same SHA-256, then deletion succeeded and the directory was empty.
That recovery is recorded in the earlier capture's `cleanup.json`. Generated
filenames now use 24 random hex characters plus an extension; created legacy
paths must fit in 63 characters. No test file remains. The dedicated directory
and firmware-managed metadata directories remain in place.

## Ready to run without motion

1. Disconnect the official controller and run `cncdeck discover` if needed.
2. Run `cncdeck stationary-check --target HOST:2222 --protocol framed` for this machine after its 2.2.0c update.
3. Review identity, raw status/diagnostic fields, freshness, and reconnect results.
4. Run the same check with `--storage` while freshly Idle. Review exact-byte
   verification, listing, and successful removal of the uniquely created file.
5. Add anonymized received frames as fixtures, recording firmware version,
   capture time, source, and the commands that produced them. Keep simulator
   fixtures distinct from hardware captures.

The checker creates a new capture directory each time. Failed checks retain
events and the ownership database. Use that database with `serve --db ...` and
the same target when inspecting/removing an uncertain owned file. The checker has no reset, unlock, homing, or mode-switch fallback. Firmware
installation is a separate maintenance operation, described in [FIRMWARE.md](FIRMWARE.md).

## Outside the scope of the October stationary checks

- Actual axis, spindle, laser, tool-change and probing behavior.
- Start acceptance, deferred execution, planner completion and very short jobs.
- Pause/resume, manual tool-change transitions, graceful abort and realtime halt.
- Halt responsiveness while firmware is inside upload/download handling.
- Position trust after a halt or connection loss, and any required rehoming.
- Probe input/tool selection, contact coordinates, retract completion and origin
  accuracy for the installed firmware and actual probe hardware.
- Other firmware versions, USB/serial and compression. Framed read-only queries
  and file transfers through 2097281 bytes have passed on 2.2.0c.

The stationary checker rejects direct hardware motion commands. The web
workflows for live controls and probing require the applicable startup option.
See [the README](../README.md#run-a-job-from-the-web-interface).

## Next stationary pass after the 2.2.0c upgrade

The preparation pass used the simulator. The stationary checker can collect a
readiness report and test multiple file sizes. Select the protocol configured on
the controller.

```sh
cncdeck stationary-check --target HOST:2222 --protocol framed
cncdeck stationary-check --target HOST:2222 --protocol framed --storage \
  --storage-sizes 76,128,129,8192,8193,2097281
```

Readiness uses only inspection queries, including G28.6 for confirmed 2.2.0c.
It retains unknowns for unsupported fields, cover polarity and configuration
specific limit ordering. Session permissions for the lower-level home/move
commands apply to the owned simulator and expire after ten minutes, reconnect,
halt, identity change or restart.

Before physical execution, verify configured travel limits and physical clearances,
homing behavior, stop response and the installed probe/tool arrangement. The
software has a separate `--live-indication` capability for a staged fixed-jaw
sweep. Firmware installation resets are outside stationary validation.

## Firmware updater validation

Firmware update checks, downloads, and installation are implemented for community
and official stable releases. Tests use synthetic images and protocol simulators,
including protocol changes after reboot, private configuration backups, failed
readback, existing boot images, failed publication, lost reset connections, wrong
reported versions, duplicate requests, and interrupted operation verification.
The initial updater tests used the simulator. Installing on a physical Carvera
Air requires an operator ready for firmware-controlled startup motion.

Live GitHub checks and downloads succeeded on 2026-10-24 for community `2.2.0c`
and official `1.0.8`; both matched their published SHA-256 digests. The downloaded
images also passed CLI installation workflows against the embedded simulator,
including framed-to-legacy reconnection. This validates the host workflow and
transfer bytes, not physical flash programming. The binaries are cached locally
under `.carvera/firmware` for later use.

## Physical update to community 2.2.0c — 2026-10-24

An operator authorized the installation and reset. The operation updated a
Carvera Air from `2.0.0c` to `2.2.0c`:

- `config.txt` (5820 bytes) and `config.default` (5486 bytes) were backed up in
  the local `.carvera/firmware/backups/` directory with mode 0600.
  Their local SHA-256 values matched the backup manifest. Other allowlisted files
  were absent. Backup content remains private and is not checked into this repo.
- The 400124-byte release image matched SHA-256
  `002d113d27f00b3bd3d3c2b427ad45546ae9ff315daab4ed0b9ffa11492675f9`.
  Staging upload, exact readback, rename to `/sd/firmware.bin`, and a second exact
  readback all succeeded using the old firmware's legacy transfer protocol.
- Reset was sent once at 16:30:32 UTC. Expected legacy responses did not arrive,
  so the operation initially became unknown. A new framed connection returned
  the same model/device identity and version `2.2.0c`. No upload or reset was
  repeated. Explicit verification marked the operation completed.
- Subsequent directory inspection confirmed no pending boot image in the checked
  root/compressed paths. The record now includes `observed_protocol: framed`.
- The read-only stationary check passed with the framed protocol: identity,
  status, diagnostics, reconnect, and G28.6. The machine reported Idle, XYZ and A
  homed, RPM zero, and spindle/laser enables off. Final coordinates matched the
  pre-update values; this does not establish that no startup movement occurred.
- Cover polarity and physical stop behavior remain unverified. No direct home,
  move, probe, spindle, laser, or job command was sent by this service.

The capture is `.carvera/capture-framed-after-update-20261024T1636Z/summary.json`
and `events.jsonl`. An anonymized report fixture is
`protocol/testdata/community-2.2.0c-framed.json`. The installation record is also
saved beside the private backups as `installation.json`.

## Stationary setup pass — 2026-10-24

- Framed storage tests completed at 16:59:22 UTC for 76, 128, 129, 8192, 8193 and
  2097281 bytes. Every file matched exact readback, appeared with the correct
  size, and was deleted. Coordinates remained `[-2,-2,-2,0.5,0]`, RPM stayed zero,
  and spindle/laser enables stayed off. The capture is
  `.carvera/capture-framed-storage-20261024T1700Z/summary.json` and `events.jsonl`.
- Two private configuration snapshots succeeded. Both contained `config.txt`
  (5820 bytes) and `config.default` (5486 bytes). Their `config.txt` hashes and
  selected-setting diffs matched.
- `.carvera/air.json` saves the framed connection and exact device/firmware
  identity. Restarting with `serve --profile .carvera/air.json` passed; the daemon
  remains in stationary read-only mode. No storage or firmware permission was
  carried into the profile.
- `$G`, `$#`, and `M493.4` succeeded. Status reports active tool 3, target tool -1,
  and TLO -20.734 mm; `$#` reports -20.7344 mm. The consistency/expected-value
  check passed with 0.002 mm tolerance. The modal report's `T0` is distinct from
  the ATC status tool. Current/reference measurements are -87.631/-115.340 mm;
  they are reported separately and not used to recompute active TLO.
- Probe, tool-setter and E-stop inputs reported clear. The setter query returned
  default machine position `[-7.765,-6.140,-148]`. No setter or probing move was
  attempted. Hardware reports are saved locally in
  `.carvera/tool-inspection-20261024.json`; an identity-free fixture is checked in
  as `carvera/testdata/community-2.2.0c-tools.json`.
- The profile contains explicit minimum limits X=-302, Y=-212, Z=-121 mm and
  maximum feed settings 3000/3000/2000 mm/min. No explicit XYZ maximum travel
  limits were present, so those remain unknown. `stop_on_cover_open` is `false`.
- Machine preflight inspected `examples/demo.nc` locally without uploading it.
  It reported unknown maximum limits and an unverified cover input. No program
  or probing cycle was executed.

Cover, probe, tool-setter and E-stop transitions passed protocol-simulator tests.
Their **physical transitions remain unverified** until an operator completes
the [input checks](SETUP.md). TLO report agreement does not establish physical
tool calibration. This pass sent no motion, spindle, offset-write, tool-selection,
reset, unlock or job-execution command.

## Web and CLI verification — 2026-10-24

The daemon was restarted with the saved profile and the new embedded web
interface. It ran at `127.0.0.1:8080` in stationary read-only mode for this check.
Browser checks used only GET requests to inspect live readiness, identity and
tool reports. Firmware 2.2.0c, tool 3, and the two consistent TLO values displayed
correctly. Storage controls were disabled for this connection. The new readable
CLI also passed status, expected-tool/TLO, and preflight queries.

Reported positions remained `[-2,-2,-2,0.5,0]` and spindle RPM stayed zero. No
movement, spindle, reset, input-confirmation or job-execution request was made
against hardware. Local evidence is in `.carvera/web-validation/`, including
`hardware-machine-desktop.png` and `final-status.json`. Interactive web workflows
were tested separately against owned simulators; see [INTERFACES.md](INTERFACES.md).
