#!/usr/bin/env python3
"""Formal UI interaction-graph & UX-tenet verifier for CNCdeck ("Lean-lite for UI").

Checks:
  1. Single-Owner Invariant (Tenet 2): every capability belongs to at most one UI node,
     and every owned data-action lives in its single owning module (no non-form UI copies).
  2. Reachability & Journey Integrity (Tenet 3): every node is reachable from entry_node;
     every journey follows valid graph edges within its tab-switch budget.
  3. Click & Ceremony Budget (Tenet 4): routine actions require <= 1 click and 0 confirmations,
     cross-checked mechanically against confirmAction() call sites in api/web/app.js.
  4. Automation-First Invariant (Tenet 1): every uses_facts references a real produces_facts;
     no action requests manual input for facts already produced upstream in the same journey;
     banned manual probe/tool override fields cannot be re-introduced.
  5. Codebase Ground-Truth Form Ownership: every <form> in api/web/ (including forms without
     an id) must be registered in docs/ui-graph.json (detects unmapped or duplicate forms).
     Legacy duplicate debt fails by default unless --allow-debt is explicitly passed.
  6. First-Person Attestation Linter (Tenet 5): flags first-person operator copy in UI strings.
  7. Terminology & Legacy-Field Linter (Tenet 7): flags ambiguous or deprecated labels.
  8. Optional --live Playwright audit: asserts selector visibility (including dynamically
     opened forms), zero horizontal overflow, zero unlabeled visible controls, and zero
     unintentionally wrapped buttons across 1440x900 and 1024x768.
"""
from __future__ import annotations

import argparse
import collections
import json
import os
import pathlib
import re
import select
import subprocess
import sys
import tempfile
import time

ROOT = pathlib.Path(__file__).resolve().parent.parent
GRAPH_PATH = ROOT / "docs" / "ui-graph.json"
WEB_DIR = ROOT / "api" / "web"

# Patterns scanned inside UI template strings / HTML copy in api/web/.
FIRST_PERSON_RE = re.compile(
    r"(?:['\"`>][^'\"`<]{0,120}\b(?:"
    r"I\s+(?:am|have|can|checked|confirm|will|verified|see|installed)"
    r"|I['’](?:m|ve|ll|d)"
    r")\b[^'\"`<]{0,80})"
)

BANNED_TERMINOLOGY: list[tuple[re.Pattern[str], str]] = [
    (re.compile(r"\bHeight Y\b"), 'Use "Length Y" instead of "Height Y" (Tenet 7)'),
    (re.compile(r"\bStock X/Y/Z\s*\(mm\)"), 'Use "Width X / Length Y / Height Z (mm)" (Tenet 7)'),
    (re.compile(r"\[\s*['\"]Length['\"]\s*,\s*['\"]Width['\"]\s*,\s*['\"]Height['\"]\s*\]"), 'Use ["Width X", "Length Y", "Height Z"] instead of inverted ["Length","Width","Height"] (Tenet 7)'),
    (re.compile(r"<(?:label|span[^>]*class=\"[^\"]*badge[^\"]*\")[^>]*>[^<]*G10 L2 R"), 'Avoid raw "G10 L2 R" inside labels/badges; use plain-English "Apply rotation to WCS" (Tenet 7)'),
    (re.compile(r"Apply\s+(?:<code>)?G10 L2 R(?:</code>)?\s+directly to WCS"), 'Use "Apply rotation to WCS" (Tenet 7)'),
    (re.compile(r"\bReview approach\b"), 'Use "Begin approach" (Tenet 4)'),
    (re.compile(r"\bReview jaw probe\b"), 'Use "Begin jaw probe" (Tenet 4)'),
    (re.compile(r"\bCalibrate cutter\b"), 'Use "Measure TLO" (Tenet 7)'),
    (re.compile(r"\bCalibrate TLO\b"), 'Use "Measure TLO" (Tenet 7)'),
    (re.compile(r"\bE-stop\b"), 'Use consistent "E-Stop" capitalization (Tenet 7)'),
    (re.compile(r"\bws-polarity\b"), "Unused probe polarity field must remain deleted (Tenet 1)"),
    (re.compile(r">Input wiring<"), "Unused probe input wiring field must remain deleted (Tenet 1)"),
    (re.compile(r">3D Relief:<"), 'Use "3D Z scale:" with vertical-exaggeration tooltip (Tenet 7)'),
    (re.compile(r"\bws-probe-kind\b"), "Manual probe kind selector must remain deleted — derive from Tool Library T999990 (Tenet 1)"),
    (re.compile(r'data-path="probe\.(?:tip_diameter_mm|stem_diameter_mm|body_diameter_mm|stylus_length_mm|body_length_mm)"'), "Manual probe dimension fields in workspace must remain deleted — derive from T999990 (Tenet 1)"),
    (re.compile(r"\bws-tool-diameter\b"), "Manual workspace tool diameter override must remain deleted — derive from Tool Library (Tenet 1)"),
]

PROBE_CAL_RE = re.compile(r"3D\s+[Pp]robe\s+[Cc]alibration")
PROBE_CAL_ALLOWED_FILES = {"api/web/tool-library.js", "api/web/metrology.js", "api/web/app.js"}


def load_graph() -> dict:
    return json.loads(GRAPH_PATH.read_text(encoding="utf-8"))


def check_graph_invariants(graph: dict) -> tuple[list[str], list[str]]:
    errors: list[str] = []
    warnings: list[str] = []
    nodes: dict[str, dict] = graph["nodes"]
    entry = graph["entry_node"]

    if entry not in nodes:
        errors.append(f"[T3] entry_node {entry!r} not found in nodes")
        return errors, warnings

    # 1. Single-Owner Capability Invariant (Tenet 2)
    cap_owner: dict[str, str] = {}
    all_produced_facts: set[str] = set()
    for nid, node in nodes.items():
        for cap in node.get("capabilities", []):
            if cap in cap_owner:
                errors.append(
                    f"[T2:Single-Owner] capability {cap!r} claimed by both {cap_owner[cap]!r} and {nid!r}"
                )
            else:
                cap_owner[cap] = nid
        for act in node.get("actions", []):
            for fact in act.get("produces_facts", []):
                all_produced_facts.add(fact)

    # Validate every uses_facts references an actual produces_facts (G3)
    for nid, node in nodes.items():
        for act in node.get("actions", []):
            for fact in act.get("uses_facts", []):
                if fact not in all_produced_facts:
                    errors.append(
                        f"[T1:Fact-Wiring] {nid}.{act['id']} uses_facts {fact!r} which is never declared in produces_facts"
                    )

    # 2. Reachability from entry_node (Tenet 3)
    visited = {entry}
    q = collections.deque([entry])
    while q:
        cur = q.popleft()
        for nxt in nodes[cur].get("edges", []):
            if nxt not in nodes:
                errors.append(f"[T3:Graph] node {cur!r} has edge to unknown node {nxt!r}")
                continue
            if nxt not in visited:
                visited.add(nxt)
                q.append(nxt)
    for nid in nodes:
        if nid.startswith("global."):
            continue
        if nid not in visited:
            errors.append(f"[T3:Reachability] node {nid!r} is unreachable from {entry!r}")

    # 3. Click & Ceremony Budget (Tenet 4)
    for nid, node in nodes.items():
        for act in node.get("actions", []):
            kind = act.get("kind", "routine")
            clicks = int(act.get("clicks", 1))
            confs = int(act.get("confirmations", 0))
            if kind == "routine" and (confs > 0 or clicks > 1):
                errors.append(
                    f"[T4:Ceremony] routine action {nid}.{act['id']} requires {clicks} clicks / {confs} confirmations (must be 1 click, 0 confirmations)"
                )
            if confs > 0 and not act.get("requires_physical_inspection"):
                errors.append(
                    f"[T4:Ceremony] action {nid}.{act['id']} has {confs} confirmation(s) without requires_physical_inspection=true"
                )
            if act.get("requires_physical_inspection") and not act.get("justification"):
                errors.append(
                    f"[T4:Ceremony] action {nid}.{act['id']} missing justification for physical inspection gate"
                )

    # 4. Journey integrity & Automation-First Invariant (Tenets 1 & 3)
    for journey in graph.get("journeys", []):
        jid = journey["id"]
        steps = journey.get("steps", [])
        if len(steps) < 2:
            errors.append(f"[T3:Journey] journey {jid!r} must have at least 2 steps")
            continue
        tab_switches = 0
        known_facts: set[str] = set()
        for i, nid in enumerate(steps):
            if nid not in nodes:
                errors.append(f"[T3:Journey] journey {jid!r} references unknown node {nid!r}")
                continue
            if i > 0:
                prev = steps[i - 1]
                if prev in nodes and nid not in nodes[prev].get("edges", []):
                    errors.append(
                        f"[T3:Journey] journey {jid!r} jumps {prev!r} -> {nid!r} with no declared graph edge"
                    )
                prev_top = prev.split(".")[0]
                cur_top = nid.split(".")[0]
                if prev_top != cur_top:
                    tab_switches += 1
            for act in nodes[nid].get("actions", []):
                for inp in act.get("manual_inputs", []):
                    if inp in known_facts:
                        errors.append(
                            f"[T1:Automation] journey {jid!r} action {nid}.{act['id']} asks for manual input {inp!r} already known upstream"
                        )
                for fact in act.get("produces_facts", []):
                    known_facts.add(fact)
        max_sw = journey.get("max_tab_switches")
        if max_sw is not None and tab_switches > max_sw:
            errors.append(
                f"[T3:Journey] journey {jid!r} uses {tab_switches} tab switches (budget <= {max_sw})"
            )

    return errors, warnings


def check_confirm_action_consistency(graph: dict) -> list[str]:
    """Cross-check confirmations:0 actions with handler_id against confirmAction() calls in app.js (G2)."""
    errors: list[str] = []
    app_js = WEB_DIR / "app.js"
    if not app_js.is_file():
        return errors
    text = app_js.read_text(encoding="utf-8")

    # Collect routine actions declaring handler_id and confirmations == 0
    zero_conf_handlers: list[tuple[str, str, str | None]] = []
    for nid, node in graph["nodes"].items():
        for act in node.get("actions", []):
            hid = act.get("handler_id")
            if hid and int(act.get("confirmations", 0)) == 0:
                zero_conf_handlers.append((f"{nid}.{act['id']}", hid, act.get("allow_conditional_confirm")))

    for act_name, hid, cond_guard in zero_conf_handlers:
        # Match form handler block `if(form.id==='<hid>')` or action block `action==='<hid>'` / `command==='<short>'`
        patterns = [
            re.compile(rf"form\.id\s*===\s*['\"]{re.escape(hid)}['\"](.{{0,700}})", re.S),
            re.compile(rf"action\s*===\s*['\"]{re.escape(hid)}['\"](.{{0,500}})", re.S),
        ]
        if hid.startswith("manual-"):
            short = hid.slice if hasattr(hid, "slice") else hid[len("manual-"):]
            patterns.append(re.compile(rf"command\s*===\s*['\"]{re.escape(short)}['\"](.{{0,300}})", re.S))

        for pat in patterns:
            m = pat.search(text)
            if not m:
                continue
            snippet = m.group(1)
            # Stop at next `if(` or `else if(` branch boundary to avoid bleed across handlers
            next_branch = re.search(r"\b(?:else\s+)?if\s*\(\s*(?:form\.id|action|command)\s*===", snippet)
            if next_branch:
                snippet = snippet[:next_branch.start()]
            if "confirmAction(" in snippet:
                if cond_guard and re.search(rf"{re.escape(cond_guard)}\s*&&\s*!\s*await\s+confirmAction\(", snippet):
                    continue
                errors.append(
                    f"[T4:Modal-Mismatch] {act_name} (handler {hid!r}) declares confirmations=0 in docs/ui-graph.json "
                    f"but invokes confirmAction() in api/web/app.js"
                )
    return errors


def scan_codebase_ground_truth(graph: dict, strict_debt: bool = True) -> tuple[list[str], list[str], dict]:
    errors: list[str] = []
    warnings: list[str] = []

    canonical_forms: dict[str, str] = {}
    dynamic_form_classes: dict[str, str] = {}
    for nid, node in graph["nodes"].items():
        for fid in node.get("forms", []):
            if fid in canonical_forms:
                errors.append(
                    f"[T2:Form-Owner] form #{fid} claimed by both {canonical_forms[fid]!r} and {nid!r}"
                )
            else:
                canonical_forms[fid] = nid
        for cls in node.get("dynamic_form_classes", []):
            if cls in dynamic_form_classes:
                errors.append(
                    f"[T2:Form-Owner] dynamic form class .{cls} claimed by both {dynamic_form_classes[cls]!r} and {nid!r}"
                )
            else:
                dynamic_form_classes[cls] = nid

    tracked_dups = {
        (d["file"], d["form_id"]): d for d in graph.get("tracked_legacy_duplicates", [])
    }
    action_owners: dict[str, str] = graph.get("action_owners", {})
    global_shared_actions: set[str] = set(graph.get("global_shared_actions", []))

    found_forms: list[tuple[str, int, str]] = []
    found_dynamic_forms: set[str] = set()
    found_all_ids: set[str] = set()
    action_files: dict[str, set[str]] = collections.defaultdict(set)

    form_tag_re = re.compile(r"<form\b([^>]*)>")
    id_attr_re = re.compile(r'(?<![-\w])id="([^"]+)"')
    class_attr_re = re.compile(r'(?<![-\w])class="([^"]+)"')
    method_dialog_re = re.compile(r'(?<![-\w])method="dialog"')
    data_action_re = re.compile(r'data-action="([^"]+)"')

    # Scan <form ...> across full file text so multiline tags cannot bypass ownership checks
    for path in sorted(WEB_DIR.iterdir()):
        if path.suffix not in {".html", ".js"}:
            continue
        rel = path.relative_to(ROOT).as_posix()
        text = path.read_text(encoding="utf-8")
        for m in id_attr_re.finditer(text):
            found_all_ids.add(m.group(1))
        for m in data_action_re.finditer(text):
            action_files[m.group(1)].add(rel)

        for fm in form_tag_re.finditer(text):
            attrs = fm.group(1)
            lineno = text.count("\n", 0, fm.start()) + 1
            if method_dialog_re.search(attrs):
                continue
            im = id_attr_re.search(attrs)
            if im:
                found_forms.append((rel, lineno, im.group(1)))
            else:
                cm = class_attr_re.search(attrs)
                classes = cm.group(1).split() if cm else []
                matched_dyn = [c for c in classes if c in dynamic_form_classes]
                if matched_dyn:
                    found_dynamic_forms.update(matched_dyn)
                else:
                    errors.append(
                        f"[T2:Idless-Form] {rel}:{lineno} <form{attrs}> has no id and is not registered in dynamic_form_classes"
                    )

        for lineno, line in enumerate(text.splitlines(), 1):
            # Tenet 5 & 7 copy scans (skip JS comments)
            stripped = line.lstrip()
            if not stripped.startswith("//") and not stripped.startswith("*"):
                if FIRST_PERSON_RE.search(line):
                    errors.append(f"[T5:First-Person] {rel}:{lineno}: {stripped[:120]}")

                for pat, msg in BANNED_TERMINOLOGY:
                    if pat.search(line):
                        errors.append(f"[T7:Terminology] {rel}:{lineno}: {msg}")

                if rel not in PROBE_CAL_ALLOWED_FILES and PROBE_CAL_RE.search(line):
                    errors.append(
                        f"[T2:Probe-Cal-Owner] {rel}:{lineno}: 3D Probe calibration copy/entrypoint belongs only on #tools"
                    )

    # Check action_owners & non-form UI duplication across api/web/ (G1)
    for act, owner_file in action_owners.items():
        files = action_files.get(act, set())
        extra = sorted(f for f in files if f != owner_file)
        if extra:
            errors.append(
                f"[T2:Action-Owner] data-action={act!r} owned by {owner_file} also appears in {', '.join(extra)}"
            )
        if not files:
            errors.append(
                f"[Graph-Drift] action_owners entry {act!r} ({owner_file}) not found in api/web/"
            )
    for act, files in sorted(action_files.items()):
        if len(files) > 1 and act not in global_shared_actions and act not in action_owners:
            errors.append(
                f"[T2:Unregistered-Shared-Action] data-action={act!r} appears in multiple files {sorted(files)}; "
                f"deduplicate or register in global_shared_actions"
            )

    # Cross-check found forms against canonical graph & tracked debt
    seen_form_counts: dict[str, list[tuple[str, int]]] = collections.defaultdict(list)
    for rel, lineno, fid in found_forms:
        seen_form_counts[fid].append((rel, lineno))

    for rel, lineno, fid in found_forms:
        key = (rel, fid)
        if key in tracked_dups:
            info = tracked_dups[key]
            msg = (
                f"[T2:Legacy-Duplicate] {rel}:{lineno} <form id=\"{fid}\"> duplicates "
                f"{info['duplicates_capability']!r} (canonical: {info['canonical_node']} {info['canonical_form']}) — {info['note']}"
            )
            if strict_debt:
                errors.append(msg)
            else:
                warnings.append(msg)
            continue
        if fid not in canonical_forms:
            errors.append(
                f"[T2:Unmapped-Form] {rel}:{lineno} <form id=\"{fid}\"> is not registered in docs/ui-graph.json"
            )

    # Verify tracked_legacy_duplicates canonical_form targets exist and flag stale entries (G4)
    found_pairs = {(rel, fid) for rel, _, fid in found_forms}
    for key, info in tracked_dups.items():
        if key not in found_pairs:
            errors.append(
                f"[Cleanup-Ready] tracked_legacy_duplicates entry {key[0]} #{key[1]} no longer exists — remove from docs/ui-graph.json"
            )
        for m in re.finditer(r"#([A-Za-z0-9_-]+)", info.get("canonical_form", "")):
            ref_id = m.group(1)
            if ref_id not in found_all_ids:
                errors.append(
                    f"[Graph-Drift] tracked_legacy_duplicates references missing canonical element #{ref_id}"
                )

    # Verify every canonical form and dynamic form class actually exists in code
    found_ids = {fid for _, _, fid in found_forms}
    for fid, nid in canonical_forms.items():
        if fid not in found_ids:
            errors.append(
                f"[Graph-Drift] canonical form #{fid} (node {nid!r}) not found in api/web/"
            )
    for cls, nid in dynamic_form_classes.items():
        if cls not in found_dynamic_forms:
            errors.append(
                f"[Graph-Drift] dynamic form class .{cls} (node {nid!r}) not found in api/web/"
            )

    # Cross-file duplicate form IDs not accounted for by tracked_dups
    for fid, locs in seen_form_counts.items():
        non_tracked = [(r, ln) for r, ln in locs if (r, fid) not in tracked_dups]
        if len(non_tracked) > 1:
            loc_str = ", ".join(f"{r}:{ln}" for r, ln in non_tracked)
            errors.append(f"[T2:Duplicate-ID] form id #{fid} appears multiple times: {loc_str}")

    # Cross-check confirmAction() consistency (G2)
    errors.extend(check_confirm_action_consistency(graph))

    stats = {
        "nodes": len(graph["nodes"]),
        "capabilities": sum(len(n.get("capabilities", [])) for n in graph["nodes"].values()),
        "canonical_forms": len(canonical_forms) + len(dynamic_form_classes),
        "found_forms": len(found_forms) + len(found_dynamic_forms),
        "action_owners": len(action_owners),
        "tracked_legacy_duplicates": len(tracked_dups),
        "journeys": len(graph.get("journeys", [])),
    }
    return errors, warnings, stats


def render_mermaid(graph: dict) -> str:
    lines = ["flowchart LR"]
    groups: dict[str, list[tuple[str, dict]]] = collections.defaultdict(list)
    for nid, node in graph["nodes"].items():
        if nid.startswith("global."):
            continue
        top = nid.split(".")[0]
        groups[top].append((nid, node))
    for top, items in groups.items():
        safe_g = "grp_" + re.sub(r"[^a-zA-Z0-9_]", "_", top)
        lines.append(f'  subgraph {safe_g}["{top.upper()}"]')
        for nid, node in items:
            safe_id = re.sub(r"[^a-zA-Z0-9_]", "_", nid)
            caps = len(node.get("capabilities", []))
            forms = len(node.get("forms", [])) + len(node.get("dynamic_form_classes", []))
            label = f"{node['label']} ({caps} caps, {forms} forms)".replace('"', "'")
            lines.append(f'    {safe_id}["{label}"]')
        lines.append("  end")
    for nid, node in graph["nodes"].items():
        if nid.startswith("global."):
            continue
        src = re.sub(r"[^a-zA-Z0-9_]", "_", nid)
        for dst_nid in node.get("edges", []):
            if dst_nid.startswith("global.") or dst_nid not in graph["nodes"]:
                continue
            dst = re.sub(r"[^a-zA-Z0-9_]", "_", dst_nid)
            lines.append(f"  {src} --> {dst}")
    return "\n".join(lines) + "\n"


def _audit_page_dom(page) -> dict:
    return page.evaluate("""() => {
        const docOverflow = document.documentElement.scrollWidth - document.documentElement.clientWidth;
        const unlabeled = [];
        for (const el of document.querySelectorAll('input, select, textarea')) {
            if (el.type === 'hidden' || el.closest('[hidden]') || el.offsetParent === null) continue;
            const id = el.id;
            const hasFor = id && document.querySelector(`label[for="${CSS.escape(id)}"]`);
            const inLabel = !!el.closest('label');
            const hasAria = el.hasAttribute('aria-label') || el.hasAttribute('aria-labelledby');
            if (!hasFor && !inLabel && !hasAria) {
                unlabeled.push(el.tagName.toLowerCase() + (id ? '#' + id : (el.name ? '[name=' + el.name + ']' : '')));
            }
        }
        const wrappedButtons = [];
        const contentButtonIds = {};
        for (const b of document.querySelectorAll('button')) {
            if (b.closest('[hidden]') || b.offsetParent === null) continue;
            const r = b.getBoundingClientRect();
            const txt = (b.textContent || '').trim();
            if (r.height > 54 && txt.length > 0 && txt.length < 28 && !b.closest('#pendant-cockpit') && !b.classList.contains('run-halt-btn')) {
                wrappedButtons.push({text: txt, h: Math.round(r.height), w: Math.round(r.width)});
            }
            if (b.id && b.closest('#content')) {
                contentButtonIds[b.id] = txt;
            }
        }
        return {docOverflow, unlabeled, wrappedButtons, contentButtonIds};
    }""")


def run_live_dom_audit(graph: dict) -> tuple[list[str], list[str]]:
    from playwright.sync_api import sync_playwright

    errors: list[str] = []
    warnings: list[str] = []
    binary = ROOT / "bin" / "cncdeck"
    if not binary.is_file():
        return [f"Missing binary {binary}; build first"], warnings

    chrome = os.environ.get("CNCDECK_TEST_BROWSER")
    if not chrome and pathlib.Path("/Applications/Google Chrome.app/Contents/MacOS/Google Chrome").is_file():
        chrome = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"

    # Extra interactive states & <details> panels to open and audit for unlabeled inputs / overflow (G6)
    node_open_triggers: dict[str, list[tuple[str, str]]] = {
        "pendant": [("mdi-details", "#pendant-mdi-details > summary")],
        "run": [("watchdog-details", "#watchdog-config-details > summary")],
        "inspect.sheets": [("new-setup-sheet", '[data-action="new-setup-sheet"]')],
        "tools.crib": [
            ("tool-import", "#tool-import-panel > summary"),
            ("probe-cal", '[data-action="toggle-probe-cal"]'),
            ("new-tool", '[data-action="new-tool-def"]'),
        ],
        "prepare.sim": [
            ("tab-transform", 'button[data-sim-tab="transform"]'),
            ("tab-op2", 'button[data-sim-tab="op2"]'),
        ],
    }

    with tempfile.TemporaryDirectory(prefix="cncdeck-ui-audit-") as tmp:
        tmp_path = pathlib.Path(tmp)
        env = dict(os.environ)
        env.pop("CNCDECK_API_TOKEN", None)
        proc = subprocess.Popen(
            [
                str(binary), "serve",
                "--listen", "127.0.0.1:0",
                "--db", str(tmp_path / "state.db"),
                "--config-directory", str(tmp_path / "config"),
                "--firmware-directory", str(tmp_path / "firmware"),
                "--camera-url", "sim://",
            ],
            cwd=tmp,
            env=env,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.PIPE,
            text=True,
        )
        try:
            base = None
            output = ""
            deadline = time.time() + 15.0
            while time.time() < deadline:
                ready, _, _ = select.select([proc.stderr], [], [], 0.25)
                if ready:
                    line = proc.stderr.readline()
                    output += line
                    m = re.search(r"CNCdeck listening at http://(?:\[::\]|0\.0\.0\.0|127\.0\.0\.1):(\d+)", output)
                    if m:
                        base = f"http://127.0.0.1:{m.group(1)}"
                        break
            if not base:
                return [f"Failed to start simulator daemon: {output}"], warnings

            with sync_playwright() as pw:
                launch_kwargs = {"headless": True}
                if chrome:
                    launch_kwargs["executable_path"] = chrome
                browser = pw.chromium.launch(**launch_kwargs)
                shared_btn_ids = set(graph.get("global_shared_button_ids", []))
                for width, height in [(1440, 900), (1024, 768)]:
                    page = browser.new_page(viewport={"width": width, "height": height})
                    page_errors: list[str] = []
                    page.on("pageerror", lambda e: page_errors.append(str(e)))
                    page.goto(base, wait_until="domcontentloaded")
                    page.wait_for_selector("#pendant-cockpit")
                    button_views: dict[str, dict[str, str]] = collections.defaultdict(dict)
                    for nid, node in graph["nodes"].items():
                        route = node.get("route", "")
                        if not route.startswith("#"):
                            continue
                        top_view = nid.split(".")[0]
                        page.goto(f"{base}/{route}", wait_until="domcontentloaded")
                        page.wait_for_timeout(350)
                        if node.get("panel_click"):
                            btn = page.locator(node["panel_click"])
                            if btn.count() > 0:
                                btn.first.click()
                                page.wait_for_timeout(250)
                        sel = node.get("selector")
                        if sel:
                            loc = page.locator(sel)
                            if loc.count() == 0 or not loc.first.is_visible():
                                errors.append(f"[Live-DOM {width}x{height}] node {nid!r} selector {sel!r} not visible on {route}")

                        def record_audit(label: str, record_buttons: bool = False) -> None:
                            audit = _audit_page_dom(page)
                            if audit["docOverflow"] > 2:
                                errors.append(
                                    f"[Live-Overflow {width}x{height}] {label} horizontal overflow by {audit['docOverflow']}px"
                                )
                            for item in audit["unlabeled"]:
                                errors.append(
                                    f"[Live-A11y {width}x{height}] {label} unlabeled control: {item}"
                                )
                            for wb in audit["wrappedButtons"]:
                                errors.append(
                                    f"[Live-Wrap {width}x{height}] {label} tall/wrapped button {wb['text']!r} ({wb['w']}x{wb['h']}px)"
                                )
                            if record_buttons:
                                for bid, btxt in audit.get("contentButtonIds", {}).items():
                                    button_views[bid][top_view] = btxt

                        record_audit(f"{nid} ({route})", record_buttons=(width == 1440))

                        for trig_name, trig_sel in node_open_triggers.get(nid, []):
                            tbtn = page.locator(trig_sel)
                            if tbtn.count() > 0 and tbtn.first.is_visible():
                                tbtn.first.click()
                                page.wait_for_timeout(250)
                                record_audit(f"{nid}+{trig_name} ({route})")

                    if width == 1440:
                        for bid, views_map in sorted(button_views.items()):
                            if len(views_map) > 1 and bid not in shared_btn_ids:
                                sample_txt = next(iter(views_map.values()), "")
                                errors.append(
                                    f"[T2:Cross-View-Duplicate-Button] button #{bid} ({sample_txt!r}) appears visible on multiple top-level views: {sorted(views_map.keys())}"
                                )

                    if page_errors:
                        errors.append(f"[Live-JS {width}x{height}] uncaught errors: {page_errors}")
                    page.close()

                # Live-state #run audit (Tenets 9 & 10): exercise active job, M6 tool_change_wait,
                # compact multi-job queue picker, temporal panel order, and merged history + replay.
                live_errors = _audit_live_run_states(browser, base, graph)
                errors.extend(live_errors)
                browser.close()
        finally:
            proc.terminate()
            try:
                proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                proc.kill()
    return errors, warnings


def _wait_job_state(req, base: str, job_id: str, wanted: set[str], timeout: float = 15.0) -> dict | None:
    deadline = time.time() + timeout
    while time.time() < deadline:
        r = req.get(f"{base}/jobs/{job_id}")
        if r.ok:
            data = r.json()
            if data.get("state") in wanted:
                return data
        time.sleep(0.15)
    return None


def _audit_live_run_states(browser, base: str, graph: dict) -> list[str]:
    """Verify #run invariants under populated active-cut, tool-change, and completed-history states."""
    errors: list[str] = []
    page = browser.new_page(viewport={"width": 1440, "height": 900})
    page_errors: list[str] = []
    page.on("pageerror", lambda e: page_errors.append(str(e)))
    try:
        req = page.request
        # Prepare two queued jobs so the compact queue dropdown is exercised too.
        mt_prog = (
            "G21 G90 G54 G17\n"
            "M6 T1\nM3 S12000\nG0 Z10\nG0 X10 Y10\nG1 Z-1 F120\nG1 X25 Y10 F400\nG0 Z10\nM5\n"
            "M6 T11\nM3 S12000\nG0 Z10\nG1 Z-1 F120\nG1 X25 Y20 F400\nG0 Z10\nM5\nM30\n"
        ).encode("utf-8")
        simple_prog = b"G21 G90 G54\nM3 S10000\nG0 Z10\nG1 Z-1 F120\nG1 X15 Y15 F300\nG0 Z10\nM5\nM30\n"

        p1 = req.post(
            f"{base}/jobs?name=audit-multitool.nc",
            headers={"Idempotency-Key": "ui-audit-mt-1", "Content-Type": "application/octet-stream"},
            data=mt_prog,
        ).json()
        job_mt = p1.get("job_id") or p1.get("id")
        if job_mt:
            _wait_job_state(req, base, job_mt, {"ready"})

        p2 = req.post(
            f"{base}/jobs?name=audit-queued-a.nc",
            headers={"Idempotency-Key": "ui-audit-q-1", "Content-Type": "application/octet-stream"},
            data=simple_prog,
        ).json()
        if p2.get("job_id"):
            _wait_job_state(req, base, p2["job_id"], {"ready"})

        p3 = req.post(
            f"{base}/jobs?name=audit-queued-b.nc",
            headers={"Idempotency-Key": "ui-audit-q-2", "Content-Type": "application/octet-stream"},
            data=simple_prog,
        ).json()
        if p3.get("job_id"):
            _wait_job_state(req, base, p3["job_id"], {"ready"})

        # Start multi-tool job -> enters tool_change_wait for T11 while T1 is installed.
        req.post(f"{base}/jobs/{job_mt}/start", headers={"Idempotency-Key": "ui-audit-mt-start"})
        st = _wait_job_state(req, base, job_mt, {"tool_change_wait", "completed", "failed"})
        if not st or st.get("state") != "tool_change_wait":
            errors.append(f"[T10:Live-Run] expected multi-tool job to enter tool_change_wait, got {st}")
            return errors

        # Check #run while paused at M6 T11 at both desktop and shop-tablet viewports.
        for width, height in [(1440, 900), (1024, 768)]:
            page.set_viewport_size({"width": width, "height": height})
            page.goto(f"{base}/#run", wait_until="domcontentloaded")
            page.wait_for_selector('.job-active[data-current-job="tool_change_wait"]', timeout=10000)
            page.wait_for_timeout(300)

            res = page.evaluate("""() => {
                const bar = document.getElementById('global-run-bar');
                const barHidden = !bar || bar.hidden || getComputedStyle(bar).display === 'none';
                const confirmBtn = document.querySelector('.job-active [data-action="finish-cutter"]');
                const confirmText = confirmBtn ? confirmBtn.textContent.trim() : '';
                const vacText = document.getElementById('machine-vacuum-panel')?.textContent || '';
                const autoStart = document.getElementById('chatter-auto-start');
                return { barHidden, confirmText, hasUnknownFw: vacText.includes('Firmware auto_ext_out: Unknown'), hasAutoStart: !!autoStart };
            }""")
            if graph.get("nodes", {}).get("run", {}).get("suppress_global_run_bar") and not res["barHidden"]:
                errors.append(f"[T9:Global-Bar-Dup {width}x{height}] #global-run-bar must be hidden on #run while job is active")
            if "T11" not in res["confirmText"] or res["confirmText"] == "Confirm T1":
                errors.append(f"[T10:Tool-Change-Target {width}x{height}] active job confirm button must name target T11, got {res['confirmText']!r}")
            if res["hasUnknownFw"]:
                errors.append(f"[T9:Signal-Noise {width}x{height}] #machine-vacuum-panel must omit 'Firmware auto_ext_out: Unknown' badge")
            if not res["hasAutoStart"]:
                errors.append(f"[T9:Chatter-AutoStart {width}x{height}] missing #chatter-auto-start checkbox in Acoustic Chatter FFT Monitor")

            audit = _audit_page_dom(page)
            if audit["docOverflow"] > 2:
                errors.append(f"[Live-Overflow {width}x{height}] #run(tool_change_wait) horizontal overflow by {audit['docOverflow']}px")
            for item in audit["unlabeled"]:
                errors.append(f"[Live-A11y {width}x{height}] #run(tool_change_wait) unlabeled control: {item}")

        # Verify #global-run-bar IS visible on #pendant during the same active job, names T11,
        # and #pendant does not render a duplicate .pendant-job-strip beneath it.
        page.set_viewport_size({"width": 1440, "height": 900})
        page.goto(f"{base}/#pendant", wait_until="domcontentloaded")
        page.wait_for_selector("#pendant-cockpit")
        page.wait_for_timeout(350)
        bar_info = page.evaluate("""() => {
            const bar = document.getElementById('global-run-bar');
            const dupStrip = document.querySelector('.pendant-job-strip');
            return { hidden: !bar || bar.hidden, text: bar ? bar.textContent : '', hasDupStrip: !!dupStrip };
        }""")
        if bar_info["hidden"] or "T11" not in bar_info["text"]:
            errors.append(f"[T10:Global-Bar-Pendant] expected visible #global-run-bar naming T11 on #pendant, got {bar_info}")
        if bar_info["hasDupStrip"]:
            errors.append("[T2:Pendant-Dup-Banner] duplicate .pendant-job-strip must not render beneath #global-run-bar")

        # Navigate back to #run, click Confirm T11 installed via UI, and verify auto-refresh of flight recording Replay.
        page.goto(f"{base}/#run", wait_until="domcontentloaded")
        page.wait_for_selector('.job-active [data-action="finish-cutter"]', timeout=10000)
        page.locator('.job-active [data-action="finish-cutter"]').click()
        page.wait_for_selector('#job-history-panel [data-action="inspect-flight-recording"]', timeout=20000)

        temporal_order = graph.get("nodes", {}).get("run", {}).get("temporal_order", [])
        for width, height in [(1440, 900), (1024, 768)]:
            page.set_viewport_size({"width": width, "height": height})
            page.goto(f"{base}/#run", wait_until="domcontentloaded")
            page.wait_for_selector("#job-history-panel", timeout=10000)
            page.wait_for_timeout(350)

            check = page.evaluate("""(orderSelectors) => {
                const queueRows = document.querySelectorAll('.jobs-programs tbody tr').length;
                const queueSelect = document.getElementById('job-queue-select');
                const selectedOptText = queueSelect ? (queueSelect.selectedOptions[0]?.textContent || '') : '';
                const displayedName = document.querySelector('.jobs-programs tbody strong')?.textContent?.trim() || '';
                const selectSynced = !queueSelect || (displayedName && selectedOptText.includes(displayedName));
                const positions = orderSelectors.map(sel => {
                    const el = document.querySelector(sel);
                    return el ? { sel, top: Math.round(el.getBoundingClientRect().top) } : { sel, top: null };
                });
                const replayBtn = document.querySelector('#job-history-panel [data-action="inspect-flight-recording"]');
                const teleHasFlightTable = !!document.querySelector('#machine-telemetry-panel [data-action="inspect-flight-recording"]');
                return { queueRows, hasQueueSelect: !!queueSelect, selectSynced, selectedOptText, displayedName, positions, hasReplayBtn: !!replayBtn, teleHasFlightTable };
            }""", temporal_order)

            if not check["hasQueueSelect"] or check["queueRows"] != 1:
                errors.append(
                    f"[T9:Compact-Queue {width}x{height}] expected #job-queue-select with 1 compact program row when 2 jobs queued, got rows={check['queueRows']} select={check['hasQueueSelect']}"
                )
            if not check["selectSynced"]:
                errors.append(
                    f"[T10:Queue-Desync {width}x{height}] #job-queue-select ({check['selectedOptText']!r}) disagrees with displayed program ({check['displayedName']!r})"
                )
            if check["teleHasFlightTable"]:
                errors.append(f"[T9:Merged-History {width}x{height}] duplicate flight recordings table found inside #machine-telemetry-panel")
            tops = [p["top"] for p in check["positions"]]
            if any(t is None for t in tops) or tops != sorted(tops):
                errors.append(f"[T9:Temporal-Order {width}x{height}] #run panels out of temporal order: {check['positions']}")
            if not check["hasReplayBtn"]:
                errors.append(f"[T9:Merged-History {width}x{height}] completed job flight recording Replay button missing from #job-history-panel")
            if not page.locator('#machine-telemetry-panel .tele-chart-card').count() == 4:
                errors.append(f"[T9:Load-Chart {width}x{height}] expected 4 telemetry cards (RPM, Spindle Load, Temp, Feed Override), got {page.locator('#machine-telemetry-panel .tele-chart-card').count()}")

            audit = _audit_page_dom(page)
            if audit["docOverflow"] > 2:
                errors.append(f"[Live-Overflow {width}x{height}] #run(populated-history) horizontal overflow by {audit['docOverflow']}px")
            for wb in audit["wrappedButtons"]:
                errors.append(f"[Live-Wrap {width}x{height}] #run(populated-history) wrapped button {wb['text']!r} ({wb['w']}x{wb['h']}px)")
            for item in audit["unlabeled"]:
                errors.append(f"[Live-A11y {width}x{height}] #run(populated-history) unlabeled control: {item}")

        # Exercise Delete on one of the 2 loaded programs via UI confirmation modal.
        page.set_viewport_size({"width": 1440, "height": 900})
        page.goto(f"{base}/#run", wait_until="domcontentloaded")
        page.wait_for_selector('.jobs-programs [data-action="delete-job"]', timeout=10000)
        page.locator('.jobs-programs [data-action="delete-job"]').first.click()
        page.wait_for_selector("#confirm-dialog[open]", timeout=5000)
        page.locator("#confirm-yes").click()
        page.wait_for_function("() => !document.getElementById('job-queue-select')", timeout=8000)

        if page_errors:
            errors.append(f"[Live-JS #run-states] uncaught errors: {page_errors}")
    finally:
        page.close()
    return errors


def main() -> int:
    ap = argparse.ArgumentParser(description="Verify CNCdeck UI interaction graph and UX tenets.")
    ap.add_argument("--audit", action="store_true", help="Print full audit summary including warnings.")
    ap.add_argument("--strict-debt", action="store_true", default=True, help="Fail if any tracked legacy duplicate forms remain (default).")
    ap.add_argument("--allow-debt", action="store_true", help="Downgrade tracked legacy duplicate forms to warnings.")
    ap.add_argument("--live", action="store_true", help="Run live Playwright DOM/overflow/a11y audit at 1440x900 and 1024x768.")
    ap.add_argument("--mermaid", type=pathlib.Path, help="Write Mermaid interaction graph to path.")
    args = ap.parse_args()

    strict_debt = False if args.allow_debt else args.strict_debt

    graph = load_graph()
    errors, warnings = check_graph_invariants(graph)
    code_errors, code_warnings, stats = scan_codebase_ground_truth(graph, strict_debt=strict_debt)
    errors.extend(code_errors)
    warnings.extend(code_warnings)

    if args.live:
        live_errors, live_warnings = run_live_dom_audit(graph)
        errors.extend(live_errors)
        warnings.extend(live_warnings)

    if args.mermaid:
        args.mermaid.write_text(render_mermaid(graph), encoding="utf-8")
        print(f"Wrote Mermaid interaction graph to {args.mermaid}")

    print(
        f"UI graph check: {stats['nodes']} nodes · {stats['capabilities']} canonical capabilities · "
        f"{stats['canonical_forms']} canonical forms · {stats['action_owners']} owned actions · "
        f"{stats['journeys']} journeys · {stats['tracked_legacy_duplicates']} tracked legacy duplicates"
    )
    if args.audit or warnings:
        if warnings:
            print(f"\nWarnings ({len(warnings)}):")
            for w in warnings:
                print(f"  - {w}")
    if errors:
        print(f"\nUI Graph & Tenet Violations ({len(errors)}):", file=sys.stderr)
        for e in errors:
            print(f"  - {e}", file=sys.stderr)
        return 1
    print("UI interaction graph and UX-tenet verification passed.")
    return 0


if __name__ == "__main__":
    sys.exit(main())
