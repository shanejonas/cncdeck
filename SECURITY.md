# Security Policy

## Deployment Model & Scope

CNCdeck is a **local shop-floor CNC machine controller** designed to run on a trusted local LAN or loopback interface for a single operator (and optionally a local MCP agent).

As documented in [README.md](README.md):
- The daemon is **not** designed to be exposed directly to the public internet.
- Remote internet deployment and TLS termination are explicitly outside CNCdeck's scope (use loopback `--listen 127.0.0.1:8080`, `--require-api-token`, or a local VPN/reverse proxy if needed).
- Giving an authorized operator or approved MCP client the ability to run G-code, MDI, probes, or machine commands is the intended purpose of a CNC controller, not a vulnerability.

### Out-of-Scope / Auto-Closed Reports

Automated scanner dumps and AI-generated "CVE" reports will be closed immediately without reply. In particular, the following are **not** security vulnerabilities in CNCdeck:
- Default unauthenticated HTTP listener on a local LAN (optional `--listen 127.0.0.1:8080` and `--require-api-token` are documented)
- Missing HTTPS/TLS in the embedded HTTP server
- Command execution, G-code execution, or hardware motion by an authenticated/authorized local user or approved agent
- Theoretical DoS against a single-operator local daemon

## Reporting a Genuine Issue

If you have found a real, reproducible security bug within CNCdeck's intended threat model (for example: bypassing `--require-api-token`, cross-origin browser attacks defeating CSRF/Origin checks, or leaking credentials from private `config.txt` backups into public profiles/diffs), please open a pull request with a concrete test and fix, or use GitHub's private vulnerability reporting feature with a minimal reproduction.
