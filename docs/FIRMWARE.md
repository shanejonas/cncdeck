# Firmware updates

The library, HTTP API and CLI support stable releases from
[Carvera Community](https://github.com/Carvera-Community/Carvera_Community_Firmware/releases)
(default) and [Makera](https://github.com/MakeraInc/CarveraFirmware/releases).
Only the matching Carvera/Air binary is selected. Z1 images, prereleases, draft
releases, ambiguous assets and arbitrary download URLs are rejected.

## Checks and downloads

`firmware check [--source official]` compares the selected latest release with a
fresh machine identity query. Status is `update_available`, `current`,
`newer_installed`, `source_change`, or `unknown`. Versions are compared numerically
within one family. Unrecognized/dev/RC installed versions remain unknown.
The response also includes unfinished or uncertain local installation records;
it does not claim to inventory externally staged firmware on the machine.

`firmware download [--source official] [--version VERSION]` downloads to the daemon's
`--firmware-directory` (default `.cncdeck/firmware`). Omit the version for latest.
Both `v`-prefixed and unprefixed release tags are supported. Downloads use HTTPS,
a 90-second request timeout, GitHub host restrictions, a 512 KiB image limit,
exact release size and SHA-256 when GitHub provides it. Basic LPC176x vector checks
reject obvious non-firmware content. These checks are not signatures or proof
that an image will work on a particular board.

The artifact ID is the content SHA-256. The cache contains `ID.bin` and `ID.json`
with release provenance; temporary files are renamed after download and synced
writes. Cache integrity is checked again before installation. Older releases
without publisher digests are download-only. There is no arbitrary local image
installation or prerelease option in this version.

## Installing

Physical installation requires `serve --firmware-updates`; ordinary storage mode
cannot publish firmware or reset the machine. The maintenance capability also
permits ordinary dedicated-directory storage. Job execution, arbitrary commands,
homing, jogging, probing and spindle/laser commands remain disabled on hardware.

The install request is:

```json
{
  "artifact": "SHA256_FROM_DOWNLOAD",
  "expected_version": "2.0.0c",
  "after_protocol": "framed",
  "allow_startup_motion": true
}
```

Send it to `POST /firmware/installations` with an `Idempotency-Key`, or use
`cncdeck firmware install --key KEY --from-version 2.0.0c --after-protocol framed
--allow-startup-motion SHA256_FROM_DOWNLOAD` on one command line.

`allow_startup_motion` acknowledges a real effect of reset: the firmware can home
axes or execute startup G-code. It does not enable direct motion commands in this
service. Installation should take place with an operator ready for that behavior.
The first physical update from 2.0.0c to 2.2.0c succeeded on 2026-10-24; see
[HARDWARE.md](HARDWARE.md).

`after_protocol` changes the host's encoding on the next connection; it does not
change a machine setting. On the first live update, selecting legacy after reset
timed out; read-only inspection with framed confirmed 2.2.0c without another reset. Community protocol choice depends on configuration;
the tested 2.2.0c Air and current official releases use `framed`. Select explicitly and use the resulting
protocol on subsequent daemon starts. The updater does not try alternate formats
or resend reset when a connection cannot be verified.

Installation holds exclusive operation ownership and performs these steps:

1. Confirm CA1 identity, the expected current version, Idle, measured RPM zero,
   and spindle/laser enable off. Refuse existing `/sd/firmware.bin` or its
   compressed aliases. Same-version reinstalls are rejected because observing
   the same version would not prove that the new image booted.
2. Back up present configuration files from a fixed allowlist. `config.txt` is
   required. Other names are `config.default`, `custom_tool_slots.txt`,
   `cartesian_nm.grid`, `flex_compensation.dat`, and `on_boot.gcode`.
3. Upload under a unique name in the dedicated storage directory and compare
   every downloaded byte with the cached image. Recheck identity, connection,
   stopped state and destination before publication.
4. Record publication intent, then move the staged image to `/sd/firmware.bin`.
   Require the firmware's rename acknowledgement and exact boot-path readback.
5. Recheck identity and stopped state, record reset intent, and transmit `reset`
   once. Wait up to 90 seconds for reconnection and the requested firmware version
   from the same machine identity.

The API immediately returns an operation and `Location: /operations/ID`. Observe
that record or SSE events for progress. `completed` means the requested running
version was observed. It does not establish homing completion, valid calibration,
configuration migration, or safe readiness. `boot_image_may_be_present` stays true
unless a subsequent idle directory inspection confirms the boot path is absent.

## Backups and interrupted installations

Backups live under `FIRMWARE_DIRECTORY/backups/OPERATION_ID` on the daemon host,
with directory mode 0700 and file mode 0600. The manifest records identity, paths,
size, SHA-256 and encoding. Configurations can contain Wi-Fi credentials, so their
bytes are excluded from transport/wire events for the rest of that connection.
The HTTP API exposes backup metadata, never backup content.

Current firmware can serve compressed root files from shortened aliases under
`/sd/gcodes/.lz` (for example, `config.txt` uses `nfig.txt`). Those paths are checked
for backups and pending firmware. An unexpected natural `/sd/.lz` configuration
sibling stops installation for inspection. When firmware serves a compressed
configuration alias, its bytes are saved
unchanged as `.lz`, marked `quicklz (opaque)` in the manifest. No compression
implementation is included. These are selected SD-file backups, not a complete
machine image: EEPROM and other internal state are not captured. The updater
does not alter or automatically restore configuration. Cross-family changes may
require manual configuration migration using the upstream instructions.

Failures before publication leave the boot path untouched by this service; a
staged file or partial backup can remain. Publication/reset failures become
`unknown` because the boot image may already be present. Do not power-cycle or
retry installation blindly. A partial or pending boot image must be inspected
before another reboot. The service never automatically removes or overwrites it.

`firmware operations` lists installation records. Same-key retries return the
original operation, and any uncertain installation prevents a new one. Restart
turns unfinished operations into `unknown`; it never replays commands.

`firmware verify OPERATION_ID` performs explicit inspection without upload,
publication or reset. It marks success when the requested version and original
model are observed. It can mark failure when publication was never attempted, or
when the old firmware is observed and the boot path is confirmed absent. Otherwise
it keeps the result uncertain. Missing connectivity, a wrong protocol or a pending
boot image require operator inspection; there is no automatic rollback.

Keep the state database and backups during recovery. After success, restart the
daemon with the resulting protocol and repeat the stationary checks in
[HARDWARE.md](HARDWARE.md).

The embedded simulator uses registered artifact metadata and a matching image
hash to simulate reboot/version changes. Its files and configuration are synthetic;
it does not emulate the bootloader, flash writes, power failure or actual startup
motion. These remain hardware-validation work.

Explicit verification can also refresh an already completed record. A confirmed
result clears the old error field while retaining the timeout in its observation
history. `after_protocol` records the original requested reconnect format;
`observed_protocol` records the format that actually returned the verified identity.
A later firmware version does not invalidate a previous successful installation.
