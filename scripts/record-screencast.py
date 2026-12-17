#!/usr/bin/env python3
"""Record a clean, distraction-free CNCdeck browser screencast with Follow Mode and Live cam PiP.

Uses headless Google Chrome via Playwright (`record_video_dir`) so recording works
without macOS Screen Recording permissions, ignores desktop clutter/notifications,
and runs cleanly alongside your interactive browser and daemon flight MP4s.

Usage:
  uv run --with playwright python3 scripts/record-screencast.py --out /tmp/op2-probe1.mp4
  uv run --with playwright python3 scripts/record-screencast.py --url http://127.0.0.1:8080 --out op2a.mp4 --pip-size lg

Press Ctrl-C or send SIGTERM to stop recording and finalize the video cleanly.
"""
from __future__ import annotations

import argparse
import json
import os
import pathlib
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
import urllib.parse


def detect_chrome() -> str | None:
    if os.environ.get("CNCDECK_TEST_BROWSER"):
        return os.environ["CNCDECK_TEST_BROWSER"]
    mac = pathlib.Path("/Applications/Google Chrome.app/Contents/MacOS/Google Chrome")
    return str(mac) if mac.is_file() else None


def resolve_local_url(raw_url: str) -> str:
    """Resolve .local hostnames to IPv4 so headless Chrome avoids mDNS lookup failures."""
    parsed = urllib.parse.urlsplit(raw_url)
    host = parsed.hostname
    if host and host.endswith(".local"):
        try:
            ip = socket.gethostbyname(host)
            netloc = f"{ip}:{parsed.port}" if parsed.port else ip
            return urllib.parse.urlunsplit((parsed.scheme, netloc, parsed.path, parsed.query, parsed.fragment))
        except OSError:
            pass
    return raw_url


def transcode_to_mp4(webm_path: pathlib.Path, mp4_path: pathlib.Path) -> None:
    ffmpeg = shutil.which("ffmpeg")
    if not ffmpeg:
        raise RuntimeError("ffmpeg not found in PATH; pass a .webm output path or install ffmpeg")
    mp4_path.parent.mkdir(parents=True, exist_ok=True)
    tmp_out = mp4_path.with_suffix(".tmp.mp4")
    cmd = [
        ffmpeg,
        "-y",
        "-loglevel", "error",
        "-i", str(webm_path),
        "-c:v", "libx264",
        "-preset", "fast",
        "-crf", "20",
        "-pix_fmt", "yuv420p",
        "-movflags", "+faststart",
        str(tmp_out),
    ]
    subprocess.run(cmd, check=True)
    tmp_out.replace(mp4_path)


def probe_video(path: pathlib.Path) -> dict:
    ffprobe = shutil.which("ffprobe")
    if not ffprobe:
        return {"size_bytes": path.stat().st_size}
    out = subprocess.check_output(
        [
            ffprobe,
            "-v", "error",
            "-select_streams", "v:0",
            "-show_entries", "stream=width,height,avg_frame_rate,codec_name",
            "-show_entries", "format=duration,size,bit_rate",
            "-of", "json",
            str(path),
        ],
        text=True,
    )
    return json.loads(out)


def main() -> int:
    ap = argparse.ArgumentParser(description="Record a clean headless CNCdeck screencast with Follow Mode and Live cam PiP.")
    ap.add_argument("--url", default="http://127.0.0.1:8080", help="CNCdeck base URL (default: http://127.0.0.1:8080)")
    ap.add_argument("--route", default="#run", help="Initial UI route hash (default: #run)")
    ap.add_argument("--out", type=pathlib.Path, required=True, help="Output video path (.mp4 or .webm)")
    ap.add_argument("--width", type=int, default=1920, help="Viewport width in pixels (default: 1920)")
    ap.add_argument("--height", type=int, default=1080, help="Viewport height in pixels (default: 1080)")
    ap.add_argument("--follow", choices=("on", "off"), default="on", help="Enable Follow Mode automatically (default: on)")
    ap.add_argument("--pip", choices=("on", "off"), default="on", help="Open Live cam PiP automatically (default: on)")
    ap.add_argument("--pip-size", choices=("sm", "md", "lg"), default="", help="PiP size preset (default: lg for width>=1800, else md)")
    ap.add_argument("--duration", type=float, default=0.0, help="Optional max recording duration in seconds (0 = until Ctrl-C/SIGTERM)")
    ap.add_argument("--token", default=os.environ.get("CNCDECK_API_TOKEN", ""), help="Optional CNCdeck API token")
    args = ap.parse_args()

    from playwright.sync_api import sync_playwright

    base = resolve_local_url(args.url.rstrip("/"))
    route = args.route if args.route.startswith("#") else f"#{args.route}"
    target_url = f"{base}/{route}"
    desired_pip_size = args.pip_size or ("lg" if args.width >= 1800 else "md")

    stop_event = threading.Event()

    def handle_stop(signum, _frame):
        stop_event.set()

    signal.signal(signal.SIGINT, handle_stop)
    signal.signal(signal.SIGTERM, handle_stop)

    with tempfile.TemporaryDirectory(prefix="cncdeck-screencast-") as tmp:
        tmp_dir = pathlib.Path(tmp)
        webm_path: pathlib.Path | None = None

        with sync_playwright() as pw:
            chrome = detect_chrome()
            launch_kwargs = {"headless": True}
            if chrome:
                launch_kwargs["executable_path"] = chrome
            browser = pw.chromium.launch(**launch_kwargs)
            ctx = browser.new_context(
                viewport={"width": args.width, "height": args.height},
                record_video_dir=str(tmp_dir),
                record_video_size={"width": args.width, "height": args.height},
            )
            page = ctx.new_page()

            # Pre-seed PiP size preference so the overlay opens directly at the desired size.
            page.add_init_script(
                f"window.localStorage.setItem('cncdeck.cameraPipSize', {json.dumps(desired_pip_size)});"
            )
            page.goto(target_url, wait_until="domcontentloaded")

            if args.token:
                login_box = page.locator("#login")
                if login_box.is_visible():
                    page.locator("#token").fill(args.token)
                    page.locator("#login-form button[type='submit']").click()

            page.wait_for_selector("#agent-follow-btn", timeout=15000)

            if args.follow == "on":
                follow_btn = page.locator("#agent-follow-btn")
                if follow_btn.get_attribute("aria-pressed") != "true":
                    follow_btn.click()

            pip_opened = False
            if args.pip == "on":
                try:
                    page.wait_for_selector("#camera-pip-btn:not([hidden])", timeout=8000)
                    page.locator("#camera-pip-btn").click()
                    page.wait_for_selector("#camera-pip:not([hidden])", timeout=8000)
                    page.wait_for_function(
                        "() => { const st = document.querySelector('#camera-pip-status'); return st && st.hidden; }",
                        timeout=10000,
                    )
                    pip_opened = True
                except Exception as exc:
                    print(f"Warning: Live cam PiP did not become ready ({exc}); continuing screencast without PiP.", file=sys.stderr)

            started_at = time.monotonic()
            print(
                f"Recording CNCdeck {args.width}x{args.height} from {target_url} "
                f"(follow={args.follow}, pip={'on/' + desired_pip_size if pip_opened else 'off'}) -> {args.out}",
                flush=True,
            )
            if args.duration > 0:
                print(f"Will stop automatically after {args.duration:.1f}s (or press Ctrl-C / send SIGTERM).", flush=True)
            else:
                print("Press Ctrl-C or send SIGTERM to stop and finalize.", flush=True)

            try:
                while not stop_event.is_set():
                    if args.duration > 0 and (time.monotonic() - started_at) >= args.duration:
                        break
                    page.wait_for_timeout(250)
            finally:
                video = page.video
                ctx.close()
                browser.close()
                if video is not None:
                    webm_path = pathlib.Path(video.path())

        if webm_path is None or not webm_path.is_file():
            print("ERROR: Playwright did not produce a screencast file.", file=sys.stderr)
            return 1

        out_path = args.out.expanduser().resolve()
        out_path.parent.mkdir(parents=True, exist_ok=True)
        if out_path.suffix.lower() == ".mp4":
            print(f"Finalizing H.264 MP4 -> {out_path} ...", flush=True)
            transcode_to_mp4(webm_path, out_path)
        else:
            shutil.copy2(webm_path, out_path)

        meta = probe_video(out_path)
        fmt = meta.get("format") or {}
        stream = (meta.get("streams") or [{}])[0]
        size_mb = int(fmt.get("size") or out_path.stat().st_size) / (1024 * 1024)
        dur = float(fmt.get("duration") or 0.0)
        print(
            f"Saved {out_path} ({stream.get('width', args.width)}x{stream.get('height', args.height)} "
            f"{stream.get('codec_name', '')} {stream.get('avg_frame_rate', '')}, {dur:.1f}s, {size_mb:.2f} MB)",
            flush=True,
        )
    return 0


if __name__ == "__main__":
    sys.exit(main())
