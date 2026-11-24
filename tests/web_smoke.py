"""Browser workflows against an owned simulator. Never accepts a hardware URL.

Build bin/cncdeck, then run with Playwright available. CNCDECK_TEST_BROWSER can
select an already installed Chromium executable; otherwise use Playwright's.
"""
import json
import os
from pathlib import Path
import re
import select
import subprocess
import tempfile
from contextlib import contextmanager

from playwright.sync_api import sync_playwright, expect

ROOT = Path(__file__).resolve().parents[1]


@contextmanager
def daemon(token=""):
    with tempfile.TemporaryDirectory(prefix="cncdeck-browser-") as directory:
        env = dict(os.environ)
        env.pop("CNCDECK_API_TOKEN", None)
        env.pop("CARVERA_API_TOKEN", None)
        env.pop("CNCDECK_DATA_DIR", None)
        if token:
            env["CNCDECK_API_TOKEN"] = token
        proc = subprocess.Popen(
            [str(ROOT / "bin/cncdeck"), "serve", "--listen", "127.0.0.1:0"]
            + (["--require-api-token"] if token else []),
            cwd=directory, env=env, stdout=subprocess.DEVNULL,
            stderr=subprocess.PIPE, text=True,
        )
        try:
            if not select.select([proc.stderr], [], [], 15)[0]:
                raise AssertionError("Simulator daemon did not start")
            line = proc.stderr.readline()
            match = re.search(r"http://127\.0\.0\.1:\d+", line)
            assert match, line
            yield match.group(0), proc
        finally:
            proc.terminate()
            try:
                proc.wait(timeout=5)
            except subprocess.TimeoutExpired:
                proc.kill()
                proc.wait()
            proc.stderr.close()


def main():
    artifacts = ROOT / ".cncdeck/web-validation"
    artifacts.mkdir(parents=True, exist_ok=True)
    with sync_playwright() as pw:
        options = {}
        executable = os.environ.get("CNCDECK_TEST_BROWSER") or os.environ.get("CARVERA_TEST_BROWSER")
        if executable:
            options["executable_path"] = executable
        browser = pw.chromium.launch(**options)
        with daemon() as (base, process):
            page = browser.new_page(viewport={"width": 1440, "height": 1100})
            errors, requests = [], []
            page.on("pageerror", lambda error: errors.append(str(error)))
            page.on("request", lambda request: requests.append((request.method, request.url)))
            page.goto(base)
            expect(page.locator("#connection-label")).to_have_text("Simulator connected")
            expect(page).to_have_title("CNCdeck · Machine")
            expect(page.get_by_role("link", name="CNCdeck home")).to_contain_text("CNCdeck")
            expect(page.get_by_role("heading", name="Setup observations")).to_be_visible()
            page.screenshot(path=str(artifacts / "machine-desktop.png"), full_page=True)

            page.get_by_role("link", name="Configuration", exact=True).click()
            page.get_by_role("button", name="Take backup").click()
            page.get_by_role("button", name="Save profile", exact=True).click()
            expect(page.locator("#notice")).to_have_text("Machine profile saved.")
            with page.expect_download() as result:
                page.get_by_role("button", name="Export connection profile").click()
            profile = json.loads(Path(result.value.path()).read_text())
            assert result.value.suggested_filename == "cncdeck-profile.json"
            assert profile["target"] == "simulator"
            assert "password" not in json.dumps(profile)
            page.get_by_role("button", name="Take backup").click()
            page.locator("#after").select_option(index=1)
            page.get_by_role("button", name="Compare backups").click()
            expect(page.get_by_text("Configuration content is unchanged.")).to_be_visible()

            page.get_by_role("link", name="Tools & inputs", exact=True).click()
            page.get_by_label("Expected tool", exact=True).fill("1")
            page.get_by_label("Expected TLO (mm, optional)").fill("0")
            page.get_by_role("button", name="Check expected setup").click()
            expect(page.get_by_text("Check passed", exact=True)).to_be_visible()
            page.get_by_role("button", name="Begin input check").click()
            for state in ["closed", "open", "closed"]:
                page.get_by_role("button", name=f"I have {state} it — take readings").click()
            expect(page.locator("#error")).to_contain_text("input did not change")
            expect(page.get_by_role("heading", name="cover · failed")).to_be_visible()

            page.get_by_role("link", name="Program inspection", exact=True).click()
            page.get_by_label("Or paste G-code").fill("G21 G90 G54\nG1 X-2 F100\nM30")
            page.get_by_role("button", name="Inspect offline", exact=True).click()
            expect(page.get_by_text("Partial geometry", exact=True)).to_be_visible()
            page.get_by_role("button", name="Check against machine").click()
            expect(page.get_by_text("Geometry covered", exact=True)).to_be_visible()
            with page.expect_download() as result:
                page.get_by_role("button", name="Export report").click()
            report = json.loads(Path(result.value.path()).read_text())
            assert report["program"]["motion_blocks"] == 1
            page.get_by_label("Or paste G-code").fill("G21 G90 G54\nG1 X-999 F100")
            expect(page.get_by_text("No program inspected", exact=True)).to_be_visible()
            page.get_by_role("button", name="Check against machine").click()
            expect(page.locator(".issues").get_by_text(re.compile("below minimum"))).to_be_visible()

            page.get_by_role("link", name="Files & jobs", exact=True).click()
            payload = b"CNCdeck stationary browser transfer test\n"
            page.locator("#upload-file").set_input_files({"name":"browser-test.txt", "mimeType":"text/plain", "buffer":payload})
            page.get_by_role("button", name="Upload file", exact=True).click()
            expect(page.get_by_text(f"Verified {len(payload)} bytes.")).to_be_visible()
            with page.expect_download() as result:
                page.get_by_role("button", name="Download", exact=True).click()
            assert Path(result.value.path()).read_bytes() == payload
            page.get_by_role("button", name="Delete this file").click()
            page.get_by_role("button", name="Cancel", exact=True).click()
            expect(page.get_by_role("button", name="Delete this file")).to_be_visible()
            page.get_by_role("button", name="Delete this file").click()
            page.get_by_role("button", name="Confirm", exact=True).click()
            expect(page.locator("#notice")).to_have_text("Owned file deleted.")

            # Release responses are fixtures. Browser tests make no GitHub calls.
            release = {"source":"community", "version":"2.2.0c", "bytes":400000, "sha256":"a"*64}
            page.route("**/firmware/updates?*", lambda route: route.fulfill(json={"installed_version":"2.2.0c", "latest":release, "status":"current", "pending_installations":[]}))
            page.route("**/firmware/downloads", lambda route: route.fulfill(json={"id":"a"*64, "release":release, "publisher_digest_verified":True}))
            page.get_by_role("link", name="Firmware", exact=True).click()
            page.get_by_role("button", name="Check for updates").click()
            expect(page.get_by_text("current", exact=True)).to_be_visible()
            page.get_by_role("button", name="Download this release").click()
            expect(page.get_by_text("Firmware downloaded", exact=True)).to_be_visible()
            expect(page.get_by_text("400000", exact=True)).to_be_visible()

            page.set_viewport_size({"width":390, "height":844})
            page.get_by_role("link", name="Machine", exact=True).click()
            expect(page.get_by_role("heading", name="Setup observations")).to_be_visible()
            assert page.evaluate("document.documentElement.scrollWidth <= innerWidth"), "Mobile overflow"
            page.screenshot(path=str(artifacts / "machine-mobile.png"), full_page=True)
            process.terminate()
            expect(page.locator("#state-badge")).to_have_text("Disconnected", timeout=15000)
            assert not errors, errors
            for method, url in requests:
                assert not any(x in url for x in ["/motion/", "/commands", "/firmware/installations", "/probes/plan"]), (method,url)
            page.close()

        with daemon("browser-test-token") as (base, _):
            page = browser.new_page()
            page.goto(base)
            expect(page.get_by_role("heading", name="API token required")).to_be_visible()
            page.get_by_label("API token", exact=True).fill("wrong")
            page.get_by_role("button", name="Connect", exact=True).click()
            expect(page.locator("#error")).to_contain_text("not accepted")
            page.get_by_label("API token", exact=True).fill("browser-test-token")
            page.get_by_role("button", name="Connect", exact=True).click()
            expect(page.locator("#connection-label")).to_have_text("Simulator connected")
            assert page.evaluate("localStorage.length === 0 && sessionStorage.length === 0")
            page.get_by_role("button", name="Forget API token").click()
            expect(page.get_by_role("heading", name="API token required")).to_be_visible()
            page.close()
        browser.close()
    print("Browser workflows passed: profiles, backups, TLO, input failure, inspection, storage, firmware fixtures, mobile, disconnect, and token login.")


if __name__ == "__main__":
    main()
