# Repository instructions

Avoid "inflative jargon" (for example, "bounded" and "guarded") in code,
documents, and communications. Use plain, specific language. State the actual
limit, check, or behavior instead of using a vague qualifier.

The application is CNCdeck (exact capitalization). Use `cncdeck` for commands,
binaries and the Go module. Retain Carvera for the actual machine, its driver,
protocols and firmware sources, and documented legacy compatibility.

For any UI, UX, or operator-workflow change, follow `docs/UX_TENETS.md`, keep
`docs/ui-graph.json` in sync, and activate the workspace `cncdeck-ui` skill
(`.agents/skills/cncdeck-ui/SKILL.md`). Always run `./scripts/validate-offline.sh`
before declaring UI or backend work complete.

For any substantial UI change (new views, multi-panel refactors, or workflow
restructuring), run the full 4-lens comprehensive review before declaring the
work done:
1. `scripts/verify-ui-graph.py --live` (formal graph invariants and live DOM/a11y/overflow check at `1440×900` and `1024×768`).
2. Independent Interaction Architect audit against `docs/UX_TENETS.md` and `docs/ui-graph.json`.
3. Independent Cold-Start Operator Playwright audit against a fresh simulator DB with no pre-seeded profile.
4. Independent Visual Craft & Shop-Tablet pixel inspection of `tests/ux_storyboard.py` screenshots (`1440×900` and `1024×768`).

Fix any P0 or P1 findings surfaced and re-run the review until it comes back
clean with zero P0/P1 issues.

Follow `docs/E2E_TESTING.md` for end-to-end verification. Go package tests alone
do not verify compiled daemon behavior: any change to G-code parsing, CutSim,
OptiPath, tool library import/export, CamCraft export, workspace transforms, job
queue handling, or HTTP APIs must pass `tests/e2e_real_parts.py` against a live
compiled `bin/cncdeck` simulator daemon (executed automatically as step 9 of
`./scripts/validate-offline.sh`). Assert against untruncated counters (such as
`warning_counts`) rather than capped detail lists, and pair positive real-part
assertions with negative regression checks for safety and physics limits.
