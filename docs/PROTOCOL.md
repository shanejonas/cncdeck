# Protocol and implementation notes

## Reference provenance

The implementation uses protocol facts observed in Makera's firmware source,
inspected at commit `6e12557cfa5eff446bb5fe014354eaa03abf0caa` (2026-10-23):

- [Packet types](https://github.com/MakeraInc/CarveraFirmware/blob/6e12557cfa5eff446bb5fe014354eaa03abf0caa/src/libs/PublicData.h)
- [TCP framing and realtime dispatch](https://github.com/MakeraInc/CarveraFirmware/blob/6e12557cfa5eff446bb5fe014354eaa03abf0caa/src/modules/utils/wifi/WifiProvider.cpp)
- [Transfers and job player](https://github.com/MakeraInc/CarveraFirmware/blob/6e12557cfa5eff446bb5fe014354eaa03abf0caa/src/modules/utils/player/Player.cpp)
- [Status fields](https://github.com/MakeraInc/CarveraFirmware/blob/6e12557cfa5eff446bb5fe014354eaa03abf0caa/src/libs/Kernel.cpp)
- [Identity, directory, and diagnostic commands](https://github.com/MakeraInc/CarveraFirmware/blob/6e12557cfa5eff446bb5fe014354eaa03abf0caa/src/modules/utils/simpleshell/SimpleShell.cpp)
- [Probe reports](https://github.com/MakeraInc/CarveraFirmware/blob/6e12557cfa5eff446bb5fe014354eaa03abf0caa/src/modules/tools/zprobe/ZProbe.cpp)

Those sources carry their own licenses, including GPL notices. This repository
does not incorporate or translate their implementation routines. CRC uses an
independently written bitwise implementation of the standard CRC-16/XMODEM
algorithm. No CNC-Proxy source/tests, controller implementation, or QuickLZ code
was copied. The research checkout is not a build dependency.

## Framing

All multibyte integers are big-endian:

```
86 68 | length:u16 | type:u8 | payload | crc:u16 | 55 aa
```

`length = payload bytes + 3` includes the length field itself and the type.
The CRC covers length, type, and payload; polynomial `0x1021`, initial value zero,
no reflection, no final XOR. Total wire size is `length + 6`.
Maximum supported payload is 8196 bytes (8192 file bytes plus a sequence number).
Normal user command strings have a limit of 480 ASCII bytes.

`86680004a13f353355aa` is the hand-constructed status-query fixture. Its CRC was
independently checked using the standard-library `binascii.crc_hqx` implementation;
the standard check vector `123456789` yields `31c3`. Most test reports and file
contents are synthetic. The separate `protocol/testdata/community-2.0.0c.json`
fixture contains real text reports; its provenance records the capture date and
the identifier removed for privacy.

The decoder drops noise, invalid lengths, invalid CRCs, and invalid footers. It
waits for a plausible incomplete frame until the session timeout, rather than
searching inside its payload: arbitrary file bytes can contain valid-looking
nested frames. The decoder retains at most 8205 bytes between reads. Timeout/disconnect discards the entire
connection generation so late replies cannot complete a later transaction.

| Type | Meaning |
| --- | --- |
| `81`, `82` | Status, diagnostic |
| `83`, `84`, `85` | Directory data, completion, error |
| `90` | Text report |
| `a1`, `a2` | Single-byte realtime, ordinary command |
| `b0` | Transfer command (`upload path` or `download path`) |
| `b1`, `b2` | MD5 metadata, packet-count/packet-size overview |
| `b3`, `b4`, `b5`, `b6` | File data, end, cancel, retransmit |

Normal commands contain no trailing newline; the source firmware queues the
command with its own newline. Status uses `a1` with `?`. Realtime hold, resume,
and halt use `!`, `~`, and byte `18` respectively, and remain simulator-only.

## Transfers

Upload sends `b0 upload path`, then 32 ASCII MD5 hex characters in `b1`.
The firmware asks for `b2`; the host supplies a four-byte packet count and
two-byte packet size (8192). Firmware requests each one-based sequence using
`b3`; the host responds with that four-byte sequence and the file bytes.
Firmware sends `b4` and a textual upload-success report. The implementation
waits for both, then performs a separate readback comparison.

Upload allows three retries per packet and repeats only metadata or an explicitly numbered packet;
the initial upload command is never retried. Missing initial metadata can be
recovered without re-opening/truncating the remote file. Empty uploads are
rejected because the firmware's zero-packet receive behavior is not established.

Download begins with firmware MD5 metadata. The host requests the overview and
each numbered packet, sends `b4`, and waits for the firmware's `b4` and success
text. The receiver checks packet sequence and size, rejects files over 32 MiB, and limits transfer response text to 16 KiB. Firmware may
prefer a stored compressed copy; only service-owned, uniquely created,
uncompressed paths are supported, preventing confusion with existing compressed
artifacts. Received MD5 metadata is not trusted as a content hash.

Transfers suspend normal polling through transaction ownership. On failure or
caller cancellation the service attempts `b5` and abandons the TCP generation.
Ownership records remain so uncertain artifacts can be inspected/removed later.
Metadata files generated by firmware are handled by firmware's `rm` operation.

The inspected firmware's transfer loop does not use its ordinary realtime
dispatcher. Sending halt during a transfer therefore does not establish that
firmware acted on it. The host can send transfer-cancel followed by halt without
waiting on the normal transaction lock; the simulator demonstrates host behavior
only. Real hardware responsiveness must be measured later.

## Legacy community firmware

Live inspection identified community firmware `2.0.0c` using text commands and
replies. `--protocol legacy` selects that format explicitly; the service does not
change the machine's firmware or protocol setting. Status is a raw `?`; typed
commands end with a newline. Listing uses `ls -s -e`; directory creation and
deletion append `-e`. Byte `04` ends a directory operation; byte `16` indicates
failure. Ordinary text, status and diagnostic reports may arrive in separate
TCP reads or together.

The file format was independently implemented from the protocol behavior in
community firmware tag `v2.0.0`, commit
`d1eb19d14caf8e14533057deb3a4f860ebec3dee`:
[player](https://github.com/Carvera-Community/Carvera_Community_Firmware/blob/d1eb19d14caf8e14533057deb3a4f860ebec3dee/src/modules/utils/player/Player.cpp),
[shell](https://github.com/Carvera-Community/Carvera_Community_Firmware/blob/d1eb19d14caf8e14533057deb3a4f860ebec3dee/src/modules/utils/simpleshell/SimpleShell.cpp).
No firmware implementation code was copied.

Its transfer packets resemble XMODEM but add an actual-length field. SOH (`01`)
uses one length byte and 128 payload bytes; STX (`02`) uses a two-byte big-endian
length and 8192 payload bytes. Sequence and its complement follow the marker.
Unused payload bytes are padded with `1a`; CRC-16/XMODEM covers the length field
and the entire padded payload. Sequence zero initially carries MD5 metadata,
then data starts at sequence one and wraps modulo 256. Metadata is not accepted
as proof of file integrity.

Upload waits for firmware `C`, sends metadata/data, and waits for ACK (`06`)
after each packet. Only an explicit NAK (`15`) permits retransmission. A missing
ACK cannot distinguish a lost acknowledgement from a rejected packet, so the
service cancels instead of guessing. Download requests CRC mode with `C`, checks
packet sequence/CRC/length, and ACKs accepted packets. EOT (`04`) and an ACK end
the transfer; textual success must follow. Cancellation uses `16 16`, never the
realtime halt byte `18`. The existing session reader routes transfer bytes to
the transaction while normal polling waits.

The physical check passed with a 76-byte upload and exact readback. Tests cover
larger binary payloads, retries, CRC errors, disconnects and sequence checks.
Generated legacy file paths must fit in 63 characters to avoid the long-name
problem observed on hardware. See `HARDWARE.md` for that test and cleanup.

## Ownership and completion

One reader owns TCP; all normal transactions share a context-aware gate. All
writes cover complete frames, including partial writes, through a context-aware write gate.
Realtime control does not take the transaction gate. A halt counter interrupts
probe and movement sequences so a halt prevents subsequent sequence commands. Startup opens
TCP and polls status; it sends no recovery commands.

The core owns its embedded simulator. Supplying any external target disallows
the simulator capability, even if that address happens to be loopback. Hardware
has typed read-only and dedicated-storage operations, plus explicit firmware
maintenance for backups, image publication and reset. Advisory locks exclude
another local service using the same target string or database. They cannot
exclude the official controller, another computer, or a hostname alias.

Job start is durably recorded before transmission. It is never replayed. The
monitor requires observed Run/Tool state before considering completion; it then
checks that the player is inactive, sends a planner barrier, and observes fresh
Idle. This conservative completion procedure is simulator-tested only. Short
jobs whose running state is never observed time out to `unknown`, rather than
being falsely marked completed. Actual firmware may require different completion
evidence; enabling hardware motion requires a separate validation phase.

All physical operations use the same dispatcher as inspection and storage.
The HTTP layer owns no sockets. Failed storage persistence blocks subsequent
commands except status and halt. Records include target, file/hash, requested
action, observations, and outcome; interruption/restart never silently means
success. Unknown outcomes require operator investigation, not automatic recovery.

## Community 2.2.0c preparation

Additional protocol facts were checked at release commit
`2c97111cb0bbd6d3edfac2c138963c0255248865`:

- [Kernel reports](https://github.com/Carvera-Community/Carvera_Community_Firmware/blob/2c97111cb0bbd6d3edfac2c138963c0255248865/src/libs/Kernel.cpp):
  diagnostic S[0] is spindle enable, L[0] laser enable, P[0] probe pin, P[1]
  calibration pin, I[0] emergency-stop state. Status S[0] is measured RPM;
  S[1] is target RPM. Status G is the work coordinate system, not a homing flag.
- [Endstop queries](https://github.com/Carvera-Community/Carvera_Community_Firmware/blob/2c97111cb0bbd6d3edfac2c138963c0255248865/src/modules/tools/endstops/Endstops.cpp):
  G28.6 reads per-axis homing flags and does not home. Diagnostic E[5] is the
  configured cover input. Other E entries depend on enabled endstops; some may
  not be initialized by firmware. They are exposed as raw levels, not travel
  limits. Cover input polarity has not been checked on hardware.
- [Probing](https://github.com/Carvera-Community/Carvera_Community_Firmware/blob/2c97111cb0bbd6d3edfac2c138963c0255248865/src/modules/tools/zprobe/ZProbe.cpp):
  G38.2 uses the configured probe pin. The separate calibration pin is not a
  substitute. Wireless probe tool matching is checked without issuing M6.
- [Playback](https://github.com/Carvera-Community/Carvera_Community_Firmware/blob/2c97111cb0bbd6d3edfac2c138963c0255248865/src/modules/utils/player/Player.cpp):
  file execution requires homing. Suspension drains queued moves, saves position,
  and by default stops the spindle. Resume restores prior spindle operation and
  the saved position. This differs from realtime feed hold. The simulator models
  the state and spindle changes, not the motion trajectory or spindle spin-up.

The simulator supports both text and framed commands, jobs, control operations,
home/move sequences and file transfers. Inspection field tests are hand-built
from the source format, not new hardware captures. The original 2.0.0c capture
remains the only physical fixture. Neither protocol choice nor a simulator
permission can enable direct hardware motion commands. Firmware maintenance
permits reset, whose startup behavior may move the machine. No firmware code was copied.

## Firmware maintenance

The updater follows the [community installation procedure](https://carvera-community.gitbook.io/docs/firmware/installation-upgrade): publish
`/sd/firmware.bin`, send the shell `reset` command, reconnect and query `version`.
`reset` is distinct from realtime halt (`0x18`). The [shell implementation](https://github.com/Carvera-Community/Carvera_Community_Firmware/blob/2c97111cb0bbd6d3edfac2c138963c0255248865/src/modules/utils/simpleshell/SimpleShell.cpp)
schedules reset after three seconds. The [player](https://github.com/Carvera-Community/Carvera_Community_Firmware/blob/2c97111cb0bbd6d3edfac2c138963c0255248865/src/modules/utils/player/Player.cpp)
can home on boot and run a startup file. This operation cannot promise no movement.

A verified staging image is published with `mv STAGING /sd/firmware.bin`, adding
`-e` in text mode. Success requires the directory-operation completion marker and
`renamed ... to ...` text. The service checks the destination before publication,
but does not claim a filesystem transaction or immunity to power loss. The shell
also moves MD5/compression sidecars. Existing root or compressed firmware images
are refused; upload and readback never use an existing name.

Firmware download handlers prefer a compressed alias when present. In inspected
official 1.0.8 and community 2.0.0c/2.2.0c sources, root paths use shortened names
under `/sd/gcodes/.lz`: `config.txt` maps to `nfig.txt`, and `firmware.bin` maps to
`rmware.bin`. See the [path helpers](https://github.com/Carvera-Community/Carvera_Community_Firmware/blob/2c97111cb0bbd6d3edfac2c138963c0255248865/src/libs/utils.cpp).
Configuration backups detect the alias and preserve its bytes as an opaque `.lz` file, with
encoding and actual source in the private manifest. They do not decompress or
restore it. Payload logging stays suppressed on the backup connection until it
ends, including late replies after failure. See [FIRMWARE.md](FIRMWARE.md).
