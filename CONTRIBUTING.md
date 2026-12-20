# Contributing to CNCdeck

Thanks for your interest in CNCdeck. This repository is a personal shop-floor CNC controller built and shared in the open under the [MIT License](LICENSE). Because maintainer time is limited, we keep strict rules on issues and pull requests to keep the signal-to-noise ratio high.

## Ground Rules

### 1. AI spam is auto-closed
Automated or low-effort AI-generated submissions will be closed immediately without review, and repeat offenders will be blocked. This includes:
- AI-generated "CVE" / security scanner write-ups and speculative vulnerability reports (see [SECURITY.md](SECURITY.md))
- Drive-by typo, comment, lint, or formatting-only PRs
- Large LLM-generated PRs that the author has not thoroughly read, understood, and tested

You are welcome to use AI tools as part of your workflow, provided **you** understand every line you submit, own the design, and have verified it against the test suite (and real hardware where applicable).

### 2. File a fix PR alongside any bug report
We do not use GitHub Issues as a general support queue or wish list.
- **If you find a bug, please open a fix PR alongside it** (or skip the issue and open the PR directly with a regression test).
- Standalone bug reports, "does it support X?" questions, or feature requests without an accompanying PR will generally be closed without action.

### 3. New machine and controller support is very welcome (hardware required)
We are genuinely interested in expanding CNCdeck beyond the Makera Carvera Air (for example: full-size Carvera, grblHAL, FluidNC, LinuxCNC, Smoothie, or other networked/serial CNC controllers) **if you own the physical hardware and can test against it yourself**.

Please do not open a PR implementing a driver solely from documentation or an LLM's guess without physical hardware verification.

A good new-machine contribution should include:
1. **Hardware ownership & test evidence:** Document what you physically verified on your machine (stationary read-only queries, homing/jogging, probing, tool changes, halt latency, and dry/real cuts), following the staged approach in [docs/HITL_COMMISSIONING.md](docs/HITL_COMMISSIONING.md) and [docs/HARDWARE.md](docs/HARDWARE.md).
2. **Clean-room implementation:** Do not copy GPL controller/firmware code. Keep protocol implementations independent and MIT-compatible (see [docs/PROTOCOL.md](docs/PROTOCOL.md)).
3. **Anonymized hardware fixtures:** Include captured wire/status responses in `testdata/` with device IDs, IPs, credentials, and private hostnames removed.
4. **Simulator support:** Add or extend an offline simulator profile so all automated tests run cleanly without physical hardware.
5. **No regressions for existing machines:** Keep machine-specific protocol/kinematic details isolated behind clean interfaces so existing Carvera Air behavior and tests remain unchanged.

If you plan to tackle a large new machine backend, open a **New Machine Support** issue first (confirming you have the physical hardware) to align on the driver boundary before writing thousands of lines of code.

## Development & Validation

### Prerequisites
- Go 1.26+ (`CGO_ENABLED=0` — no C compiler needed)
- Node.js (used only for `node --check` JS syntax verification during validation; not required at runtime)
- Python 3 + `uv` (for Playwright browser E2E and UI graph verification)

### Required checks before opening a PR
Run the full offline validation pipeline from the repository root:

```sh
./scripts/validate-offline.sh
```

This builds `bin/cncdeck` and runs all 9 checks:
1. `CGO_ENABLED=0 go build`
2. `go vet ./...`
3. `go test -race ./...`
4. `node --check` on every file in `api/web/*.js`
5. Strict Content-Security-Policy audit (no inline scripts/handlers/styles, no external URLs)
6. Plain-language audit (see [AGENTS.md](AGENTS.md))
7. UI interaction graph & live DOM/a11y check (`scripts/verify-ui-graph.py --live`)
8. Unified Playwright E2E suite (`tests/e2e_suite.py`)
9. Live-daemon real-parts E2E suite (`tests/e2e_real_parts.py`)

### Repository conventions
- **Naming:** Use `CNCdeck` (exact capitalization) for the application and `cncdeck` for binaries, commands, and the Go module. Retain `Carvera` for the Carvera hardware, driver, protocol, and firmware references.
- **Plain language:** State specific limits, checks, and behaviors rather than vague qualifiers (see [AGENTS.md](AGENTS.md); enforced by step 6 of `validate-offline.sh`).
- **UI changes:** Follow [docs/UX_TENETS.md](docs/UX_TENETS.md) and keep [docs/ui-graph.json](docs/ui-graph.json) in sync.
- **Daemon / physics / API changes:** Follow [docs/E2E_TESTING.md](docs/E2E_TESTING.md) and pair positive tests with negative safety/physics regression checks.
- **Dependencies & licenses:** Do not add GPL, AGPL, or non-commercial dependencies. Keep the runtime single-binary and self-contained with zero CDN calls.
- **Privacy:** Never commit private LAN IPs, shop hostnames, personal paths, machine serial numbers, Wi-Fi credentials, or raw `config.txt` backups.

## Licensing of Contributions

By submitting a pull request to CNCdeck, you agree that your contributions will be licensed under the repository's [MIT License](LICENSE).
