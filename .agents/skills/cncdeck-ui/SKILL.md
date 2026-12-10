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
- **Safe polling**: Never replace `#content` or active form DOM during background 2-second status polls while focus is inside an `<input>`, `<textarea>`, or `<select>`; patch live DRO/badges in place instead.
- **No legacy duplication**: Before adding a control, verify in `docs/ui-graph.json` that no other screen already owns that capability.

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
1. Run `python3 scripts/verify-ui-graph.py --live` (or full `./scripts/validate-offline.sh`) to verify graph invariants, wording rules, DOM selector parity, and zero horizontal overflow / bad wrapping.
2. Run `uv run --with playwright python3 tests/ux_storyboard.py` and visually inspect the captured `1440×900` and `1024×768` screenshots.
3. For major workflow changes, launch a fresh **Cold-Start Operator** subagent (with no knowledge of the implementation, given only `docs/UX_TENETS.md`, a shop goal, and the live simulator URL) plus a **3-Lens Critique** (Shop Operator, Information Architect, Visual Craft) to surface blind spots before hardware testing.
