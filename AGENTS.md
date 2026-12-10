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
