---
name: cncdeck-ui
description: Design, build, audit, and polish CNCdeck web UI views and 3D workspace interactions. Activate whenever creating, refactoring, reviewing, or debugging files in api/web/, docs/ui-graph.json, or tests/ux_storyboard.py.
---

# CNCdeck UI & UX Engineering Skill

This skill combines foundational UI craft (adapted from `ui-skills` baseline UI, accessibility, and motion-performance rules for zero-dependency strict-CSP ES modules) with CNCdeck's shop-floor domain tenets.

Always read [docs/UX_TENETS.md](../../../docs/UX_TENETS.md) and [docs/ui-graph.json](../../../docs/ui-graph.json) before making structural UI changes.

---

## 1. Storyboard Before Code

For any new operator flow or refactor touching >1 panel, write a concise storyboard first:
- **Trigger**: What physical or software event starts the task?
- **Known machine/workspace facts**: What does CNCdeck already know so the user shouldn't have to enter or jog it?
- **Click & ceremony budget**: Target 1 click for routine actions; justify every modal or confirmation checkbox.
- **3D visual preview**: What should appear on the 3D scene *before* motion begins?
- **Happy-path exit**: Which tab/control comes next, and how is context carried over without copy/paste?

Update [docs/ui-graph.json](../../../docs/ui-graph.json) alongside the storyboard so `scripts/verify-ui-graph.py` checks single-home ownership, click budgets, and reachability.

---

## 2. Architecture & Strict CSP Rules

- **Zero external dependencies**: No CDN scripts, fonts, images, or external URLs anywhere in `api/web/`.
- **Zero inline execution or styles**:
  - Never emit inline `<script>` blocks.
  - Never emit inline event attributes (`onclick=`, `onchange=`, etc.); use delegated listeners in ES modules.
  - Never emit inline `style="..."` attributes; define reusable classes in `api/web/style.css` or `api/web/workspace.css`.
- **Safe polling & wire discipline**: Never replace `#content` or active form DOM during background 2-second status polls while focus is inside an `<input>`, `<textarea>`, or `<select>`; patch live DRO/badges/progress bars in place instead. Never trigger blocking firmware console queries (`diagnose`, `model`, `version`) on background timers while a job is active.
- **No legacy duplication**: Before adding a control, verify in `docs/ui-graph.json` that no other screen already owns that capability. Hide `#global-run-bar` on `#run` so the active job banner never duplicates the `#run` active job card. Keep the 3D viewport camera toolbar (`ws-toolbar`) strictly camera controls (`3D Perspective | Top | Front | Side | Reset view`)—place export/workflow actions in their owning page header.
- **Temporal hierarchy & signal-to-noise**: Order `#run` panels top-to-bottom as Active Controls → Real-Time Readouts (Telemetry, Chatter FFT, Camera, Vacuum) → Historical Logs (merged `Job history & flight recordings`). Keep alert/event lists inside a fixed-height scrollable area (`max-height <= 220px`, newest first, sentence-case messages). Sentence-case all user-facing error banners and modal alerts. Omit `"Unknown"` status badges when firmware has not reported a value. Stagger canvas frequency/harmonic labels across vertical lanes so adjacent labels never collide. Clear or render an explicit idle state on live canvases (e.g., Chatter FFT) whenever capture stops.

---

## 3. Baseline UI Craft & Typography

- **Visual hierarchy**: One primary orange CTA per panel/form (`button:not(.secondary):not(.quiet):not(.danger)`); secondary actions use `.secondary` or `.quiet`; destructive/emergency actions use `.danger`.
- **Tabular numbers**: Use `.mono` with tabular numerals for all DRO coordinates, TLOs, RPMs, feeds, percentages, and dimensions so live updates never jitter horizontally.
- **Table & button wrapping**: Never allow mid-word single-character breaks (`Uncalibrate / d`). Set `overflow-wrap: normal` + `white-space: nowrap` on status badges, compact numeric columns, and action button groups; keep action rows single-line.
- **Sticky spatial context**: On split 3D + inspector views (`#setup`, `#prepare`), keep the 3D stage column sticky (`position: sticky`) on desktop widths so 3D previews and heatmaps stay visible while scrolling the right-hand controls.
- **Grid alignment**: Match CSS `grid-template-columns` to exact tab/button counts (e.g., 4 tabs → `repeat(4, minmax(0, 1fr))`) so a lone button never wraps onto an orphan second row.
- **Shop-floor copy**:
  - Use plain, specific physical wording (`Width X`, `Length Y`, `Height Z`, `Apply rotation to WCS`).
  - Zero first-person attestations (`I am...`, `I have...`, `I can see...`); write factual statements (*"The machine is safe for motion."*).
  - Zero inflative jargon banned by `AGENTS.md`.

---

## 4. Accessibility & Interaction Hygiene

- Every `<input>`, `<select>`, and `<textarea>` has an explicit `<label for="...">` or `aria-label`.
- Every tab strip uses `role="tablist"` / `role="tab"` with `aria-selected`; toggle pill groups use `role="group"` with `aria-pressed`.
- Modals use native `<dialog>` with `aria-labelledby`, keyboard Escape support (disabled only while machine motion is active), and focus restoration on close.
- Touch/shop-tablet targets (`<= 1024px`) maintain at least `34–44 px` height on primary controls and `>= 48 px` on emergency (`HALT`, `FEED HOLD`, jog pad) controls.
- Never convey safety or status by color alone—pair color badges with explicit text labels (`Idle`, `Alarm`, `Loaded`, `Outside stock`).

---

## 5. Motion & 3D Viewport Performance

- Animate only compositor-friendly CSS properties (`transform`, `opacity`); never animate `width`, `height`, `top`, `left`, or layout properties.
- Always honor `@media (prefers-reduced-motion: reduce)`.
- In Three.js (`api/web/workspace-scene.js`):
  - Dispose geometries and materials whenever clearing dynamic groups (`clear(...)`).
  - Render on demand (on interaction, resize, or state change)—never spin an idle `requestAnimationFrame` loop when nothing is animating.
  - Clip visual laser/reticle guides to real modeled surfaces (stock top when over stock, fixture plate otherwise) so 3D perspective never misleads the operator.

---

## 6. Verification & Adversarial Critique Checklist

After any UI change:
1. Run `python3 scripts/verify-ui-graph.py --live` (or full `./scripts/validate-offline.sh`) to verify graph invariants, wording rules, DOM selector visibility, live-state `#run` invariants (tool-change target `tool[2]`, hidden `#global-run-bar`, temporal panel order, compact queue picker), and zero horizontal overflow / unlabeled controls / wrapped buttons.
2. Run `uv run --with playwright python3 tests/ux_storyboard.py` and visually inspect the captured `1440×900` and `1024×768` screenshots—including populated active-cut, `tool_change_wait`, and completed-history `#run` frames (never Idle-only).
3. For any substantial UI change (new screens, multi-panel refactors, or workflow restructuring), run the full **4-Lens Comprehensive Review** before declaring work complete:
   - **Lens 1**: `scripts/verify-ui-graph.py --live` (0 errors, 0 warnings).
   - **Lens 2 (Interaction Architect)**: Fresh read-only audit of code, `docs/ui-graph.json`, and `docs/UX_TENETS.md` for duplication, ceremony leaks, stale state, and broken handoffs.
   - **Lens 3 (Cold-Start Operator)**: Fresh Playwright run against a clean simulator DB (no pre-seeded profile) walking the full operator journey end-to-end.
   - **Lens 4 (Visual Craft & Shop-Tablet)**: Pixel-by-pixel inspection of all `tests/ux_storyboard.py` desktop (`1440×900`) and tablet (`1024×768`) frames.
   Fix every P0 and P1 finding and re-run the affected lenses until the review comes back clean with zero P0/P1 issues.
