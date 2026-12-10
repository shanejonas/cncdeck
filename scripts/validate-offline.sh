#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

step() {
  printf '\n==> [%s] %s\n' "$1" "$2"
}

step "1/9" "Building CNCdeck binary (CGO_ENABLED=0)"
CGO_ENABLED=0 go build -o bin/cncdeck ./cmd/cncdeck

step "2/9" "Running go vet ./..."
go vet ./...

step "3/9" "Running Go test suite with race detector (go test -race ./...)"
go test -race ./...

step "4/9" "Syntax-checking embedded web scripts (node --check api/web/*.js)"
for js in api/web/*.js; do
  node --check "$js"
done
echo "All $(ls -1 api/web/*.js | wc -l | tr -d ' ') frontend JS modules passed syntax check."

step "5/9" "Auditing strict Content-Security-Policy compliance in api/web/"
python3 - <<'PY'
import pathlib
import re
import sys

root = pathlib.Path("api/web")
issues = []
for path in sorted(root.iterdir()):
    if path.suffix not in {".html", ".js", ".css"}:
        continue
    text = path.read_text(encoding="utf-8")
    for match in re.finditer(r"<script(?![^>]*\bsrc=)[^>]*>", text, re.IGNORECASE):
        issues.append(f"{path}: inline <script> tag at byte {match.start()}")
    for match in re.finditer(
        r"\bon(?:click|change|input|submit|load|error|focus|blur|keydown|keyup|mousedown|mouseup|mouseover)\s*=",
        text,
        re.IGNORECASE,
    ):
        if match.start() > 0 and text[match.start() - 1] == ".":
            continue
        issues.append(f"{path}: inline event attribute {match.group(0)!r} at byte {match.start()}")
    for match in re.finditer(r"<[^>\n]*\bstyle\s*=\s*[\"']", text, re.IGNORECASE):
        issues.append(f"{path}: inline style attribute at byte {match.start()}")
    for match in re.finditer(r"https?://[^\s\"'<>)]+", text, re.IGNORECASE):
        url = match.group(0)
        if url.startswith("http://www.w3.org/"):
            continue
        issues.append(f"{path}: external URL {url!r}")

if issues:
    print("CSP compliance audit failed:", file=sys.stderr)
    for item in issues:
        print(f"  - {item}", file=sys.stderr)
    sys.exit(1)
print("Strict CSP audit passed: zero inline scripts, handlers, style attributes, or external URLs.")
PY

step "6/9" "Auditing AGENTS.md plain-language rule across tracked files"
python3 - <<'PY'
import pathlib
import re
import subprocess
import sys

words = ("b" + "ounded", "g" + "uarded")
pattern = re.compile(r"\b(" + "|".join(words) + r")\b", re.IGNORECASE)
skip_exact = {"AGENTS.md", "docs/THIRD_PARTY.md"}
skip_prefixes = ("api/web/vendor/",)

tracked = subprocess.check_output(["git", "ls-files", "-z"]).decode("utf-8").split("\0")
hits = []
for rel in tracked:
    if not rel or rel in skip_exact or rel.startswith(skip_prefixes):
        continue
    path = pathlib.Path(rel)
    if not path.is_file():
        continue
    try:
        text = path.read_text(encoding="utf-8")
    except UnicodeDecodeError:
        continue
    for lineno, line in enumerate(text.splitlines(), 1):
        if pattern.search(line):
            hits.append(f"{rel}:{lineno}: {line.strip()}")

if hits:
    print("AGENTS.md plain-language audit failed:", file=sys.stderr)
    for hit in hits:
        print(f"  - {hit}", file=sys.stderr)
    sys.exit(1)
print("Plain-language audit passed across all tracked source and documentation files.")
PY

step "7/9" "Verifying UI interaction graph, UX tenets, and live DOM invariants (scripts/verify-ui-graph.py --live)"
if [[ -z "${CNCDECK_TEST_BROWSER:-}" && -x "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome" ]]; then
  export CNCDECK_TEST_BROWSER="/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
fi
uv run --with playwright python3 scripts/verify-ui-graph.py --live

step "8/9" "Running unified Playwright E2E suite (tests/e2e_suite.py)"
uv run --with playwright python3 tests/e2e_suite.py "$@"

step "9/9" "Running live-daemon real-parts E2E suite (tests/e2e_real_parts.py)"
python3 tests/e2e_real_parts.py

printf '\nALL 9 OFFLINE VALIDATION STEPS PASSED.\n'
