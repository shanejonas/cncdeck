# Web interface and readable CLI

Start the existing machine connection with its saved profile:

```sh
./bin/cncdeck serve --profile .cncdeck/air.json
```

Open **http://127.0.0.1:8080** locally or **http://HOST_LAN_IP:8080** from another device. With no target/profile, `serve` starts an embedded
simulator, which is identified in the header and connection status. Only one
daemon or official controller should own the physical connection at a time.
Stop the existing daemon before replacing it.

The interface follows the operator-dashboard approach of
[VelocityPnP](https://github.com/VelocityPnP/VelocityPnP/tree/3ff4d291730b63edc442eb2ff839c0b1ac9aaf9f/web):
persistent navigation, live state, workflow pages, and visible results. CNCdeck's
implementation uses embedded HTML/CSS/JavaScript and the existing Go API. There
is no frontend compilation step, CDN dependency, or separate web service.

## Pages

| Page | Available workflows |
| --- | --- |
| Machine | Machine status, position, tool selection and calibration, jog, home, clear alarm, and EXT with `--live-jobs` |
| Workspace | SMW fixture and stock setup, perspective/top/front/side views, local CAD imports, fixed-jaw indication, stock probing and G54 with `--live-jobs`; see the [workspace guide](WORKSPACE.md) |
| Files & jobs | Verified program uploads and downloads, cutter and G54 setup, start review, current job progress and controls, and job history with `--live-jobs` |
| Tools & inputs | TLO/offset inspection, expected-tool/TLO comparison, probe checks, operator-confirmed cover/probe/setter/E-stop transitions |
| Configuration | Private backups, selected settings, before/after diffs, saved machine profiles, JSON profile export |
| Program inspection | Local file or pasted G-code, offline inspection, machine preflight, geometry/issues, JSON report export |
| Firmware | Community/official release checks, verified downloads, installation history |

The UI uses the daemon's current permissions. File operations require storage
access; read-only mode explains their unavailability. Input checks require the
operator to establish each physical state before clicking to sample it. A
constant input fails. Choosing a G-code file never uploads or executes it on
the machine. Firmware installation remains a CLI maintenance operation because
it resets the controller and can trigger startup movement.

Status refresh uses the daemon's cached observations; readiness and tool queries
run on page load or explicit refresh. The displayed timestamp identifies the
observation, and disconnect/stale state is visible alongside retained positions.
Activity follows the SSE stream and resumes after connection loss. A history gap
causes a fresh status fetch. Changing pages or refreshing a report preserves
entered expectation values. Data returned by the machine is escaped before
display, including file names and error messages.

Use `--disable-web-ui` to omit the HTML/assets and reject browser API calls.
The default listener is `0.0.0.0:8080` (all interfaces), with no API token required.
Use `--listen 127.0.0.1:8080` for local-only access. To enable token authentication:

```sh
export CNCDECK_API_TOKEN='your-private-token'
cncdeck serve --require-api-token
```

Add the flag to your existing `serve` command when using a saved profile or other
options. Enter the token at the web login and set the same variable for CLI clients.
The flag fails at startup if neither token variable is set. Setting a token variable
alone no longer enables authentication; add the flag to existing authenticated
launch commands. `--require-api-token=false` explicitly leaves authentication off.
The legacy `CARVERA_API_TOKEN` variable is still accepted; a nonempty new variable wins.
The token is kept in memory,
not a URL, cookie, or browser storage; reloading requires login again. Static
assets contain no token or machine data. Browser API requests must originate
from this interface's own origin; cross-origin access is rejected. Loopback
listeners accept only localhost/loopback Host names at the listening port.

## CLI output

Human-readable output is now the default for every command, even when piped or
redirected. Use `--json` for automation. Both forms work:

```sh
cncdeck --json status
cncdeck status --json
cncdeck config show BACKUP_ID --json
cncdeck preflight part.nc --url http://127.0.0.1:8080 --json
```

The underlying request and response semantics are unchanged. In particular,
successful delivery of a check is different from a passing check: inspect the
human result or the JSON `passed`, `problems`, `issues`, and `setup_problems`.
No change in display format enables hardware movement.

Examples of the default display:

```text
CNCdeck · Idle
  Target                  192.0.2.10:2222
  Access                  stationary-read-only
  Protocol                framed
  ...
  Spindle RPM             0
  Active tool             3
  TLO (mm)                -20.734
```

`cncdeck` or `cncdeck --help` shows command groups and examples. Group help, such
as `cncdeck inputs --help`, explains its subcommands. Use a subcommand's `--help`
for options. Options can follow positional arguments. Use `--` to pass a filename
or argument beginning with a dash.

Commands that write artifacts keep their formats: profile exports remain JSON,
file downloads preserve exact bytes, and stationary captures retain JSON/JSONL.
Only the terminal presentation changes. `events` shows concise events and omits
raw traffic and duplicate unchanged status. `events --json` emits one JSON event
per line, including wire events; HTTP `/events` still uses SSE. `serve --json`
selects JSON daemon logs; normal startup prints the local URL and target/access.

Existing scripts that parsed CLI stdout must add `--json`. Prefer the HTTP API
when maintaining a long-lived SSE client.

## Verification

Go tests cover human/JSON output, help and argument order, artifact preservation,
event formatting, same-origin/token checks, unexpected Host headers, and rejection
of physical motion through browser requests. The browser test starts independent
simulators on random loopback ports, from temporary working directories. It
checks backup/profile/diff, TLO comparison, a failed constant-input test, G-code
inspection/preflight, exact file readback/deletion, release fixtures, mobile
layout, disconnect state, and token login/logout. It accepts no hardware target.

```sh
go test -race ./...
go vet ./...
CGO_ENABLED=0 go build -o bin/cncdeck ./cmd/cncdeck
uv run --with playwright playwright install chromium
uv run --with playwright python tests/web_smoke.py
```

To reuse an existing Chromium installation, set `CNCDECK_TEST_BROWSER` to its
executable path. Screenshots go to the ignored `.cncdeck/web-validation/` folder.

The default UI uses the approved orange-on-black palette in
`api/web/theme.css`, loaded after the layout styles. Workspace canvas, grid and
fixture materials use matching neutral colors in `workspace-scene.js`; stock
material and axis colors retain their meanings. No browser override is needed.

`node tests/rename_smoke.cjs` checks existing data, profiles, backups, CAD cache,
history, old/new command aliases, token precedence and data-path selection using
temporary simulator daemons. It accepts no hardware URL. `make build` creates
both command names needed by that check. The browser tests also accept the former
`CARVERA_TEST_BROWSER` name; the workspace test accepts `CARVERA_PLAYWRIGHT_MODULE`.

`tests/auth_smoke.cjs` verifies the all-interface no-token default, explicit
`--require-api-token` and `--require-api-token=false`, missing-token startup errors,
current/legacy variables, API/CLI access, browser login and same-origin checks.
It starts isolated simulators; run with `CNCDECK_PLAYWRIGHT_MODULE` pointing to
your Playwright module and `CNCDECK_TEST_BROWSER` pointing to Chromium.
