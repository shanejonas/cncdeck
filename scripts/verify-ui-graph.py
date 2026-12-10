#!/usr/bin/env python3
"""Formal UI interaction-graph & UX-tenet verifier for CNCdeck ("Lean-lite for UI").

Checks:
  1. Single-Owner Invariant (Tenet 2): every capability belongs to at most one UI node.
  2. Reachability & Journey Integrity (Tenet 3): every node is reachable from entry_node;
     every journey follows valid graph edges within its tab-switch budget.
  3. Click & Ceremony Budget (Tenet 4): routine actions require <= 1 click and 0 confirmations.
  4. Automation-First Invariant (Tenet 1): no action requests manual input for facts already
     produced upstream in the same journey.
  5. Codebase Ground-Truth Form Ownership: every <form id="..."> in api/web/ must be
     registered in docs/ui-graph.json (detects unmapped or duplicate forms automatically).
  6. First-Person Attestation Linter (Tenet 5): flags first-person operator copy in UI strings.
  7. Terminology & Legacy-Field Linter (Tenet 7): flags ambiguous or deprecated labels.
  8. Optional --live Playwright audit: checks selectors, horizontal overflow, mid-word
     single-char table/button wrapping, and form control labels across 1440x900 and 1024x768.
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
    r"(?:['\"`>][^'\"`<]{0,120}\bI\s+(?:am|have|can|checked|confirm|will|verified)\b[^'\"`<]{0,80})"
)
BANNED_TERMINOLOGY: list[tuple[re.Pattern[str], str]] = [
    (re.compile(r"\bHeight Y\b"), 'Use "Length Y" instead of "Height Y" (Tenet 7)'),
    (re.compile(r"Apply\s+(?:<code>)?G10 L2 R(?:</code>)?\s+directly to WCS"), 'Use "Apply rotation to WCS" (Tenet 7)'),
    (re.compile(r"\bReview approach\b"), 'Use "Begin approach" (Tenet 4)'),
    (re.compile(r"\bReview jaw probe\b"), 'Use "Begin jaw probe" (Tenet 4)'),
    (re.compile(r"\bws-polarity\b"), "Unused probe polarity field must remain deleted (Tenet 1)"),
    (re.compile(r">Input wiring<"), "Unused probe input wiring field must remain deleted (Tenet 1)"),
    (re.compile(r">3D Relief:<"), 'Use "3D Z scale:" with vertical-exaggeration tooltip (Tenet 7)'),
]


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
    for nid, node in nodes.items():
        for cap in node.get("capabilities", []):
            if cap in cap_owner:
                errors.append(
                    f"[T2:Single-Owner] capability {cap!r} claimed by both {cap_owner[cap]!r} and {nid!r}"
                )
            else:
                cap_owner[cap] = nid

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


def scan_codebase_ground_truth(graph: dict, strict_debt: bool = False) -> tuple[list[str], list[str], dict]:
    errors: list[str] = []
    warnings: list[str] = []

    canonical_forms: dict[str, str] = {}
    for nid, node in graph["nodes"].items():
        for fid in node.get("forms", []):
            if fid in canonical_forms:
                errors.append(
                    f"[T2:Form-Owner] form #{fid} claimed by both {canonical_forms[fid]!r} and {nid!r}"
                )
            else:
                canonical_forms[fid] = nid

    tracked_dups = {
        (d["file"], d["form_id"]): d for d in graph.get("tracked_legacy_duplicates", [])
    }

    found_forms: list[tuple[str, int, str]] = []
    form_re = re.compile(r'<form\b[^>]*?(?<![-\w])id="([^"]+)"')
    for path in sorted(WEB_DIR.iterdir()):
        if path.suffix not in {".html", ".js"}:
            continue
        rel = path.relative_to(ROOT).as_posix()
        text = path.read_text(encoding="utf-8")
        for lineno, line in enumerate(text.splitlines(), 1):
            for m in form_re.finditer(line):
                found_forms.append((rel, lineno, m.group(1)))

            # Tenet 5: First-person UI copy scan (skip JS comments)
            stripped = line.lstrip()
            if not stripped.startswith("//") and not stripped.startswith("*"):
                if FIRST_PERSON_RE.search(line):
                    errors.append(f"[T5:First-Person] {rel}:{lineno}: {stripped[:120]}")

                # Tenet 7: Banned/ambiguous terminology scan
                for pat, msg in BANNED_TERMINOLOGY:
                    if pat.search(line):
                        errors.append(f"[T7:Terminology] {rel}:{lineno}: {msg}")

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

    # Check if any tracked legacy duplicate has been cleaned up (stale debt entry)
    found_pairs = {(rel, fid) for rel, _, fid in found_forms}
    for key in tracked_dups:
        if key not in found_pairs:
            warnings.append(
                f"[Cleanup-Ready] tracked_legacy_duplicates entry {key[0]} #{key[1]} no longer exists — remove from docs/ui-graph.json"
            )

    # Verify every canonical form actually exists in code
    found_ids = {fid for _, _, fid in found_forms}
    for fid, nid in canonical_forms.items():
        if fid not in found_ids:
            errors.append(
                f"[Graph-Drift] canonical form #{fid} (node {nid!r}) not found in api/web/"
            )

    # Cross-file duplicate form IDs not accounted for by tracked_dups
    for fid, locs in seen_form_counts.items():
        non_tracked = [(r, ln) for r, ln in locs if (r, fid) not in tracked_dups]
        if len(non_tracked) > 1:
            loc_str = ", ".join(f"{r}:{ln}" for r, ln in non_tracked)
            errors.append(f"[T2:Duplicate-ID] form id #{fid} appears multiple times: {loc_str}")

    stats = {
        "nodes": len(graph["nodes"]),
        "capabilities": sum(len(n.get("capabilities", [])) for n in graph["nodes"].values()),
        "canonical_forms": len(canonical_forms),
        "found_forms": len(found_forms),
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
            forms = len(node.get("forms", []))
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
                for width, height in [(1440, 900), (1024, 768)]:
                    page = browser.new_page(viewport={"width": width, "height": height})
                    page_errors: list[str] = []
                    page.on("pageerror", lambda e: page_errors.append(str(e)))
                    page.goto(base, wait_until="domcontentloaded")
                    page.wait_for_selector("#pendant-cockpit")
                    for nid, node in graph["nodes"].items():
                        route = node.get("route", "")
                        if not route.startswith("#"):
                            continue
                        page.goto(f"{base}/{route}", wait_until="domcontentloaded")
                        page.wait_for_timeout(350)
                        if node.get("panel_click"):
                            btn = page.locator(node["panel_click"])
                            if btn.count() > 0:
                                btn.first.click()
                                page.wait_for_timeout(250)
                        sel = node.get("selector")
                        if sel:
                            if page.locator(sel).count() == 0:
                                errors.append(f"[Live-DOM {width}x{height}] node {nid!r} selector {sel!r} missing on {route}")
                        # Check horizontal overflow & unlabeled visible inputs
                        audit = page.evaluate("""() => {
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
                            for (const b of document.querySelectorAll('button')) {
                                if (b.closest('[hidden]') || b.offsetParent === null) continue;
                                const r = b.getBoundingClientRect();
                                const txt = (b.textContent || '').trim();
                                if (r.height > 54 && txt.length > 0 && txt.length < 28 && !b.closest('#pendant-cockpit')) {
                                    wrappedButtons.push({text: txt, h: Math.round(r.height), w: Math.round(r.width)});
                                }
                            }
                            return {docOverflow, unlabeled, wrappedButtons};
                        }""")
                        if audit["docOverflow"] > 2:
                            errors.append(
                                f"[Live-Overflow {width}x{height}] {nid} ({route}) horizontal overflow by {audit['docOverflow']}px"
                            )
                        for item in audit["unlabeled"]:
                            warnings.append(
                                f"[Live-A11y {width}x{height}] {nid} ({route}) unlabeled control: {item}"
                            )
                        for wb in audit["wrappedButtons"]:
                            warnings.append(
                                f"[Live-Wrap {width}x{height}] {nid} ({route}) tall/wrapped button {wb['text']!r} ({wb['w']}x{wb['h']}px)"
                            )
                    if page_errors:
                        errors.append(f"[Live-JS {width}x{height}] uncaught errors: {page_errors}")
                    page.close()
                browser.close()
        finally:
            proc.terminate()
            try:
                proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                proc.kill()
    return errors, warnings


def main() -> int:
    ap = argparse.ArgumentParser(description="Verify CNCdeck UI interaction graph and UX tenets.")
    ap.add_argument("--audit", action="store_true", help="Print full audit summary including tracked legacy duplicates.")
    ap.add_argument("--strict-debt", action="store_true", help="Fail if any tracked legacy duplicate forms remain.")
    ap.add_argument("--live", action="store_true", help="Run live Playwright DOM/overflow/a11y audit at 1440x900 and 1024x768.")
    ap.add_argument("--mermaid", type=pathlib.Path, help="Write Mermaid interaction graph to path.")
    args = ap.parse_args()

    graph = load_graph()
    errors, warnings = check_graph_invariants(graph)
    code_errors, code_warnings, stats = scan_codebase_ground_truth(graph, strict_debt=args.strict_debt)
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
        f"{stats['canonical_forms']} canonical forms · {stats['journeys']} journeys · "
        f"{stats['tracked_legacy_duplicates']} tracked legacy duplicates"
    )
    if args.audit or warnings:
        if warnings:
            print(f"\nWarnings / Tracked UX Debt ({len(warnings)}):")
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
