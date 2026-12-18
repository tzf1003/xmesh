#!/usr/bin/env python3
"""Automated acceptance for the pinned agent-desktop engine (#217). Stdlib only.

  install  download the manifest's pinned npm tarball, verify its sha512, check
           the platform binary and helpers against the manifest's sha256 values,
           and write them under --dest.
  run      drive fixture windows through snapshot / click / type, measure the
           mouse-wheel direction, and write a JSON report. Exits 1 when any step fails.
           Linux:   a GTK 3 window and an Electron window (run under Xvfb with AT-SPI and a
                    window manager; see agent_desktop_fixtures/linux-session.sh).
           Windows: Notepad, a WinForms window and an Electron window.

The fixtures are test-only and live in scripts/agent_desktop_fixtures/. The download and
integrity checks reuse scripts/agent_desktop_upstream.py.
"""

import argparse
import hashlib
import json
import os
import secrets
import signal
import subprocess
import sys
import tarfile
import time
from pathlib import Path

HERE = Path(__file__).resolve().parent
REPO = HERE.parent
sys.path.insert(0, str(HERE))

import agent_desktop_upstream as upstream  # noqa: E402

FIXTURES = HERE / "agent_desktop_fixtures"
MANIFEST = REPO / "internal/computer/adengine/manifest.json"
PLATFORM_KEYS = {"linux": "linux-x64", "win32": "win32-x64"}
WHEEL_DY = 15
# Measured on linux-x64 (X11) and win32-x64 in CI on 2026-12-02: a positive dy scrolls the view up and a
# negative dy scrolls it down, which is what the engine's --dy help says. The step fails on any other result,
# so a change in upstream behaviour shows up as a red run. Change this only together with
# docs/contracts/computer.md, after measuring again.
WHEEL_POSITIVE_DY = "up"
TEXT = "agent-desktop"
EDITABLE_ROLES = ("document", "edit", "textfield", "textarea", "text")  # most specific first
CHUNK = 1 << 20


class HarnessError(Exception):
    pass


def walk(node):
    yield node
    for child in node.get("children") or []:
        yield from walk(child)


def find_node(tree, name, roles=None, need_ref=True):
    for node in walk(tree):
        if node.get("name") != name or (need_ref and not node.get("ref_id")):
            continue
        if roles is None or node.get("role") in roles:
            return node
    return None


def find_editable(tree):
    """The most specific editable element with a ref: a document area beats a plain text label."""
    for role in EDITABLE_ROLES:
        for node in walk(tree):
            if node.get("role") == role and node.get("ref_id"):
                return node
    return None


def center_of(bounds):
    """Centre point of a bounds value: a dict with x/y and width/height (or w/h), or [x, y, w, h]."""
    if isinstance(bounds, dict):
        x, y = bounds.get("x"), bounds.get("y")
        width, height = bounds.get("width", bounds.get("w")), bounds.get("height", bounds.get("h"))
    elif isinstance(bounds, list) and len(bounds) == 4:
        x, y, width, height = bounds
    else:
        return None
    if any(value is None for value in (x, y, width, height)) or width <= 0 or height <= 0:
        return None
    return int(x + width / 2), int(y + height / 2)


def ok(envelope):
    return envelope.get("ok") is True


def error_code(envelope):
    return ((envelope.get("error") or {}).get("code")) or ""


class Engine:
    def __init__(self, path, env):
        self.path = path
        self.env = env

    def call(self, *args, timeout=240):
        try:
            proc = subprocess.run(
                [self.path, *args], capture_output=True, text=True, env=self.env, timeout=timeout, check=False
            )
        except subprocess.TimeoutExpired:
            return {"ok": False, "error": {"code": "HARNESS_TIMEOUT", "message": " ".join(args)}}
        try:
            return json.loads(proc.stdout)
        except json.JSONDecodeError:
            return {"ok": False, "error": {"code": "NOT_JSON", "message": (proc.stdout + proc.stderr)[-400:]}}


def read_state(path):
    last = None
    for _ in range(20):
        try:
            with open(path, encoding="utf-8") as handle:
                return json.load(handle)
        except (OSError, json.JSONDecodeError) as error:
            last = error
            time.sleep(0.1)
    raise HarnessError(f"cannot read fixture state {path}: {last}")


def wait_for(predicate, timeout, interval=0.3):
    deadline = time.monotonic() + timeout
    while not predicate():
        if time.monotonic() > deadline:
            return False
        time.sleep(interval)
    return True


def describe_windows(windows):
    return "; ".join(
        f"app={window.get('app_name')!r} title={window.get('title')!r} pid={window.get('pid')} "
        f"visible={window.get('visible')}"
        for window in windows
    ) or "none"


def find_window(engine, needle, timeout, proc=None):
    """Poll list-windows until a title contains needle. Stops early if the fixture process exits."""
    deadline = time.monotonic() + timeout
    last = None
    while True:
        envelope = engine.call("list-windows")
        if ok(envelope):
            windows = envelope.get("data") or []
            for window in windows:
                if needle in (window.get("title") or ""):
                    return window
            last = f"no window title contains {needle!r}; listed: {describe_windows(windows)}"
        else:
            last = envelope.get("error")
        if proc is not None and proc.poll() is not None:
            raise HarnessError(f"fixture exited with code {proc.returncode} before its window appeared; last: {last}")
        if time.monotonic() > deadline:
            state = "unknown" if proc is None else ("running" if proc.poll() is None else "exited")
            raise HarnessError(f"window {needle!r} not found: {last}; fixture {state}; apps: {describe_apps(engine)}")
        time.sleep(1)


def describe_apps(engine):
    """Which applications the accessibility bus knows about. An app listed with no windows points at the
    toolkit's accessibility setup rather than at the window lookup."""
    envelope = engine.call("list-apps")
    payload = envelope.get("data") if ok(envelope) else envelope.get("error")
    return json.dumps(payload, ensure_ascii=False)[:1000]


def snapshot_with_retry(engine, window_id, attempts, saved_to):
    """Snapshot the window; a slow accessibility tree (Notepad on a cold runner) gets more attempts."""
    last = None
    for attempt in range(1, attempts + 1):
        envelope = engine.call(
            "snapshot", "--window-id", window_id, "-i", "--include-bounds", "--timeout-ms", "30000"
        )
        if ok(envelope):
            saved_to.write_text(json.dumps(envelope, ensure_ascii=False, indent=1), encoding="utf-8")
            return envelope["data"], attempt
        last = envelope.get("error")
        time.sleep(3)
    raise HarnessError(f"snapshot failed after {attempts} attempts: {last}")


def focus_window(engine, window):
    """Bring the fixture window to the front so physical (headed) input reaches it.

    Upstream 1.4.0 refuses a headless focus-window (POLICY_DENIED, details.effect focus_steal). Its skill allows
    --headed only on an explicit user request. This acceptance run is that request: it sends physical input to a
    window it launched itself. The product never calls focus-window.
    """
    return engine.call("focus-window", "--headed", "--window-id", window["id"])


def window_area(engine, window):
    """Area of the listed window with the same id (list-windows bounds); 0 when it is not listed."""
    envelope = engine.call("list-windows")
    for item in (envelope.get("data") or []) if ok(envelope) else []:
        if item.get("id") == window["id"]:
            bounds = item.get("bounds") or {}
            return float(bounds.get("width") or 0) * float(bounds.get("height") or 0)
    return 0.0


def outcome(envelope):
    return "ok" if ok(envelope) else error_code(envelope)


def focus_element(engine, ref, trail):
    """Best-effort SetFocus on the element. Electron refuses it, yet physical input still reaches its focused
    field, so the caller decides what a refusal means; the result is recorded in the trail."""
    envelope = engine.call("focus", ref)
    trail.append(("focus", outcome(envelope)))
    return envelope


def click_ref(engine, window, ref):
    """Semantic click first. When the element has no semantic Click (Notepad's editor), the window is fronted
    and then a physical click is sent. Physical input is sent only after the window focus succeeds, so it can
    never reach another window. Returns (envelope, mode, trail)."""
    trail = []
    envelope = engine.call("click", ref)
    trail.append(("click", outcome(envelope)))
    if ok(envelope) or error_code(envelope) != "POLICY_DENIED":
        return envelope, "semantic", trail
    fronted = focus_window(engine, window)
    trail.append(("focus-window", outcome(fronted)))
    if not ok(fronted):
        return fronted, "headed_focus", trail
    focus_element(engine, ref, trail)
    envelope = engine.call("click", "--headed", ref)
    trail.append(("click --headed", outcome(envelope)))
    return envelope, "headed_focus", trail


def type_text(engine, window, ref, text):
    """Semantic type first. On POLICY_DENIED: front the window, then physical typing. If the window cannot be
    fronted, or physical typing is refused, set-value (an accessibility write, which sends no keys) is the last
    route. Returns (envelope, mode, trail)."""
    trail = []
    envelope = engine.call("type", ref, text)
    trail.append(("type", outcome(envelope)))
    if ok(envelope) or error_code(envelope) != "POLICY_DENIED":
        return envelope, "semantic", trail
    fronted = focus_window(engine, window)
    trail.append(("focus-window", outcome(fronted)))
    if ok(fronted):
        focus_element(engine, ref, trail)
        physical = engine.call("type", "--headed", ref, text)
        trail.append(("type --headed", outcome(physical)))
        if ok(physical):
            return physical, "headed_focus", trail
    envelope = engine.call("set-value", ref, text)
    trail.append(("set-value", outcome(envelope)))
    return envelope, "set_value", trail


def hover(engine, window, point):
    """Focus the window and move the pointer over the scroll target, so the wheel reaches that control."""
    focused = focus_window(engine, window)
    if not ok(focused):
        return focused
    x, y = point
    moved = engine.call("mouse-move", "--headed", f"--xy={x},{y}")
    time.sleep(0.5)
    return moved


def settled(read_value, timeout=5.0, quiet=0.5):
    """Read a value until it stops changing, so smooth scrolling has finished."""
    previous = read_value()
    deadline = time.monotonic() + timeout
    stable_since = time.monotonic()
    while time.monotonic() < deadline:
        time.sleep(0.1)
        current = read_value()
        if current != previous:
            previous, stable_since = current, time.monotonic()
        elif time.monotonic() - stable_since >= quiet:
            return current
    return previous


def measure_wheel(engine, point, read_scroll):
    """Which way does a positive dy move the view? Start at the top and compare the offsets.

    dy=-15 from the top should move the view down. Then dy=+15 should move it back up.
    If dy=-15 does not move the view, dy=+15 from the top decides the direction.
    """
    x, y = point
    samples = []

    def wheel(dy):
        envelope = engine.call("mouse-wheel", "--headed", f"--x={x}", f"--y={y}", f"--dy={dy}")
        if not ok(envelope):
            raise HarnessError(f"mouse-wheel dy={dy} failed: {json.dumps(envelope.get('error'), ensure_ascii=False)}")
        position = settled(read_scroll)
        samples.append({"dy": dy, "offset": position})
        return position

    top = settled(read_scroll)
    after_negative = wheel(-WHEEL_DY)
    if after_negative > top:
        after_positive = wheel(WHEEL_DY)
        if after_positive < after_negative:
            direction = "up"
        else:
            direction = "unclear"
    else:
        after_positive = wheel(WHEEL_DY)
        direction = "down" if after_positive > top else "unclear"
    return {"positive_dy_moves_view": direction, "start": top, "samples": samples}


def wheel_moves_as_documented(wheel):
    """The view moved, and in the direction WHEEL_POSITIVE_DY records for a positive dy."""
    return wheel["positive_dy_moves_view"] == WHEEL_POSITIVE_DY and any(
        sample["offset"] != wheel["start"] for sample in wheel["samples"]
    )


def wheel_point(engine, window):
    """Centre of the scroll target. A full snapshot is needed because -i drops it; falls back to the window centre."""
    envelope = engine.call("snapshot", "--window-id", window["id"], "--include-bounds", "--timeout-ms", "30000")
    if ok(envelope):
        node = find_node(envelope["data"]["tree"], "Scroll target", need_ref=False)
        point = center_of((node or {}).get("bounds"))
        if point:
            return point, "scroll_target"
    point = center_of(window.get("bounds"))
    return (point, "window_centre") if point else ((320, 240), "fixed")


def exercise(engine, window, state_path, report, attempts, artifacts):
    """snapshot, click, type (and for fixture windows, the wheel). Every step is recorded and must pass."""
    steps = report["steps"]

    def step(name, passed, **detail):
        steps.append({"step": name, "ok": bool(passed), **detail})
        if not passed:
            raise HarnessError(f"{name} failed: {json.dumps(detail, ensure_ascii=False)[:800]}")

    data, used = snapshot_with_retry(engine, window["id"], attempts, artifacts / "snapshot.json")
    step("snapshot", True, attempts=used, ref_count=data.get("ref_count"))
    tree = data["tree"]

    if state_path is None:
        # Notepad has no fixture state, so the text is read back through the engine. Its editor advertises
        # neither Click nor Invoke, and a physical click on it fails on CI (ACTION_FAILED, "All chain steps
        # exhausted"). The click is therefore exercised on the caption Maximize button, which advertises Click;
        # its effect is read from list-windows bounds. The maximize changes the geometry, so the window is
        # snapshotted again before the editor is looked up.
        caption = find_node(tree, "Maximize", roles=("button",))
        step("find maximize", caption is not None)
        before = window_area(engine, window)
        step("window listed", before > 0, area=before)
        envelope, mode, trail = click_ref(engine, window, caption["ref_id"])
        step("click maximize", ok(envelope), mode=mode, trail=trail, error=envelope.get("error"))
        step("maximize effect", wait_for(lambda: window_area(engine, window) > before, 15),
             before=before, after=window_area(engine, window))
        data, used = snapshot_with_retry(engine, window["id"], attempts, artifacts / "snapshot-maximized.json")
        step("snapshot maximized", True, attempts=used, ref_count=data.get("ref_count"))
        target = find_editable(data["tree"])
        step("find editor", target is not None, role=(target or {}).get("role"))
        envelope, mode, trail = type_text(engine, window, target["ref_id"], TEXT)
        step("type", ok(envelope), mode=mode, trail=trail, error=envelope.get("error"))
        envelope = engine.call("get", target["ref_id"], "--property", "value")
        step("read value", ok(envelope) and TEXT in json.dumps(envelope.get("data"), ensure_ascii=False),
             data=envelope.get("data"), error=envelope.get("error"))
        return

    entry = find_node(tree, "Text target") or find_editable(tree)
    button = find_node(tree, "Click target")
    step("find controls", entry is not None and button is not None, text_target=bool(entry), click_target=bool(button))

    envelope, mode, trail = click_ref(engine, window, button["ref_id"])
    step("click", ok(envelope), mode=mode, trail=trail, error=envelope.get("error"))
    step("click effect", wait_for(lambda: read_state(state_path).get("clicks") == 1, 10),
         state=read_state(state_path))

    envelope, mode, trail = type_text(engine, window, entry["ref_id"], TEXT)
    step("type", ok(envelope), mode=mode, trail=trail, error=envelope.get("error"))
    step("type effect", wait_for(lambda: read_state(state_path).get("text") == TEXT, 10),
         state=read_state(state_path))

    point, point_source = wheel_point(engine, window)
    primed = hover(engine, window, point)
    step("hover scroll target", ok(primed), error=primed.get("error"))
    wheel = measure_wheel(engine, point, lambda: read_state(state_path).get("scroll", 0))
    report["wheel"] = dict(wheel, point=list(point), point_source=point_source)
    step("wheel moves view", wheel_moves_as_documented(wheel), **wheel)


def launch_command(kind, args):
    if kind == "gtk":
        return [args.gtk_python, str(FIXTURES / "gtk_fixture.py")]
    if kind == "winforms":
        return ["powershell.exe", "-NoProfile", "-ExecutionPolicy", "Bypass", "-STA",
                "-File", str(FIXTURES / "winforms_fixture.ps1")]
    if kind == "electron":
        return [args.electron, str(FIXTURES / "electron"), *electron_flags()]
    if kind == "notepad":
        return ["notepad.exe"]
    raise HarnessError(f"unknown fixture {kind!r}")


def electron_flags():
    """Chromium switches for the Electron fixture: --no-sandbox because the unpacked fixture's chrome-sandbox
    is not setuid, --disable-gpu for the headless runners."""
    return ["--no-sandbox", "--disable-gpu"]


def electron_env(platform):
    """Environment for the Electron fixture. On Linux, Chromium registers an app with AT-SPI only when
    accessibility is on: a GNOME session turns it on through org.gnome.desktop.interface toolkit-accessibility,
    and ACCESSIBILITY_ENABLED, GNOME_ACCESSIBILITY or QT_ACCESSIBILITY does the same. A bare CI runner has none
    of them, so list-apps showed no electron app (ubuntu-24.04, uid 1001, PR #245 at 5a37e91 and 26dcc21).
    ACCESSIBILITY_ENABLED=1 fixed it in that container; --force-renderer-accessibility alone did not."""
    if platform.startswith("linux"):
        return {"ACCESSIBILITY_ENABLED": "1"}
    return {}


def stop(proc):
    if proc.poll() is not None:
        return
    if sys.platform == "win32":
        subprocess.run(["taskkill", "/PID", str(proc.pid), "/T", "/F"], capture_output=True, check=False)
    else:
        os.killpg(proc.pid, signal.SIGKILL)
    try:
        proc.wait(timeout=15)
    except subprocess.TimeoutExpired:
        pass


def exercise_xmesh_ref(engine, window, state_path, report):
    """A fresh fixture, one headless Go adapter action, and an independent application-side observation."""
    if window.get("title") != report["window_title"] or not window.get("id"):
        raise HarnessError("xmesh ref fixture window identity mismatch")
    before = read_state(state_path).get("clicks")
    if before != 0:
        raise HarnessError(f"expected a fresh xmesh ref fixture, clicks={before}")
    env = dict(engine.env, XMESH_TEST_AD_BINARY=str(Path(engine.path).resolve()),
               XMESH_TEST_AD_WINDOW_ID=window["id"], XMESH_TEST_AD_TITLE=report["window_title"])
    try:
        result = subprocess.run(
            ["go", "test", "./internal/computer", "-run", "^TestAgentDesktopFixtureRef$", "-count=1", "-v"],
            cwd=REPO, env=env, timeout=300, check=False,
        )
    except (OSError, subprocess.TimeoutExpired) as error:
        raise HarnessError(f"xmesh ref test failed: {error}") from error
    passed = result.returncode == 0 and wait_for(lambda: read_state(state_path).get("clicks") != before, 10)
    after = read_state(state_path).get("clicks")
    step = {"step": "xmesh Snapshot + RefAct", "ok": passed and after == 1, "mode": "semantic",
            "window_id": window["id"], "exit_code": result.returncode, "clicks_before": before, "clicks_after": after}
    report["steps"].append(step)
    if not step["ok"]:
        raise HarnessError(f"xmesh ref click failed: {step}")


def run_app(kind, needle, engine, args, workdir, *, xmesh_ref=False):
    """Launch one fixture, run its steps, and return a report entry. The fixture is always stopped."""
    artifacts = workdir / ("xmesh-ref" if xmesh_ref else kind)
    artifacts.mkdir(parents=True, exist_ok=True)
    report = {"app": kind, "window_title": needle, "steps": [], "ok": False}
    state_path = None
    env = dict(os.environ, XMESH_AD_TITLE=needle)
    if kind == "electron":
        env.update(electron_env(sys.platform))
    if kind != "notepad":
        state_path = artifacts / "state.json"
        state_path.unlink(missing_ok=True)
        env["XMESH_AD_STATE"] = str(state_path)
    log = open(artifacts / "app.log", "w", encoding="utf-8")
    proc = subprocess.Popen(
        launch_command(kind, args), env=env, stdin=subprocess.DEVNULL, stdout=log, stderr=subprocess.STDOUT,
        start_new_session=sys.platform != "win32",
    )
    try:
        window = find_window(engine, needle, timeout=120, proc=None if kind == "notepad" else proc)
        report["window"] = {"title": window.get("title"), "bounds": window.get("bounds")}
        if xmesh_ref:
            exercise_xmesh_ref(engine, window, state_path, report)
        else:
            exercise(engine, window, state_path, report, attempts=4 if kind == "notepad" else 2, artifacts=artifacts)
        report["ok"] = True
    except HarnessError as error:
        report["error"] = str(error)
    except (KeyError, TypeError) as error:
        report["error"] = f"unexpected response shape: {error!r}"
    finally:
        stop(proc)
        log.close()
        if kind == "notepad" and sys.platform == "win32":
            subprocess.run(["taskkill", "/IM", "Notepad.exe", "/F"], capture_output=True, check=False)
    return report


def fixture_plan(platform):
    if platform == "linux":
        return [("gtk", "xmesh-ad-gtk"), ("electron", "xmesh-ad-electron")]
    return [("notepad", "Notepad"), ("winforms", "xmesh-ad-winforms"), ("electron", "xmesh-ad-electron")]


def default_electron(platform):
    """Resolve the Electron binary through the npm package. npm ci skips its download (the package has no
    postinstall); requiring the package runs its lazy installer, which fetches the binary when it is missing."""
    result = subprocess.run(["node", "-p", "require('electron')"], cwd=REPO / "ui",
                            capture_output=True, text=True, check=False, timeout=900)
    lines = result.stdout.strip().splitlines()
    if result.returncode != 0 or not lines:
        raise HarnessError(f"electron binary unavailable: {result.stderr.strip()[-400:]}")
    path = Path(lines[-1])
    if not path.is_file():
        raise HarnessError(f"electron binary missing at {path} ({platform})")
    return path


def engine_path(manifest, platform_key, dest):
    return Path(dest) / Path(manifest["platforms"][platform_key]["binary"]["member"]).name


def check_status(engine):
    """`status` must succeed before any app is driven. AT-SPI can take a few seconds to come up."""
    last = None
    for _ in range(10):
        envelope = engine.call("status", timeout=60)
        if ok(envelope):
            return envelope.get("data") or {}
        last = envelope.get("error")
        time.sleep(2)
    raise HarnessError(f"status failed: {json.dumps(last, ensure_ascii=False)}")


def command_run(args):
    if args.xmesh_ref and (os.getenv("GITHUB_ACTIONS") != "true" or os.getenv("RUNNER_ENVIRONMENT") != "github-hosted"):
        raise HarnessError("--xmesh-ref requires a GitHub-hosted runner")
    platform = sys.platform
    if platform not in PLATFORM_KEYS:
        raise HarnessError(f"unsupported platform {platform}")
    key = PLATFORM_KEYS[platform]
    manifest = upstream.load_json(MANIFEST)
    engine_file = engine_path(manifest, key, args.dest)
    if not engine_file.is_file():
        raise HarnessError(f"engine not installed at {engine_file}; run the install command first")
    workdir = Path(args.workdir)
    workdir.mkdir(parents=True, exist_ok=True)
    env = dict(os.environ)
    if platform == "linux":
        # Keep the engine on the X11 path. The Wayland compositor refuses physical pointer input.
        env.pop("WAYLAND_DISPLAY", None)
        env["XDG_SESSION_TYPE"] = "x11"
        env["GDK_BACKEND"] = "x11"
    engine = Engine(str(engine_file), env)
    args.electron = args.electron or str(default_electron(platform))
    engine_status = check_status(engine)
    apps = []
    for kind, needle in fixture_plan(platform):
        report = run_app(kind, needle, engine, args, workdir)
        apps.append(report)
        print(f"[{kind}] {'PASS' if report['ok'] else 'FAIL'}"
              + ("" if report["ok"] else f": {report.get('error')}"))
    summary = {
        "platform": key,
        "engine": {"version": manifest["version"], "binary": engine_file.name, "status": engine_status},
        "ok": all(item["ok"] for item in apps),
        "apps": apps,
    }
    if args.xmesh_ref:
        kind = "gtk" if platform == "linux" else "winforms"
        title = f"xmesh-ad-{kind}-{secrets.token_hex(8)}"
        ref = run_app(kind, title, engine, args, workdir, xmesh_ref=True)
        summary["xmesh_ref"] = ref
        summary["ok"] = summary["ok"] and ref["ok"]
        print("[xmesh_ref] " + ("PASS" if ref["ok"] else f"FAIL: {ref.get('error')}"))
    Path(args.report).write_text(json.dumps(summary, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    print(json.dumps({"platform": key, "ok": summary["ok"]}))
    return 0 if summary["ok"] else 1


def copy_member(archive, member, destination):
    handle = archive.extractfile(member)
    if handle is None:
        raise HarnessError(f"cannot read {member.name!r}")
    digest = hashlib.sha256()
    with handle, open(destination, "wb") as out:
        for chunk in iter(lambda: handle.read(CHUNK), b""):
            out.write(chunk)
            digest.update(chunk)
    return digest.hexdigest()


def command_install(args):
    manifest = upstream.load_json(Path(args.manifest))
    key = PLATFORM_KEYS.get(sys.platform)
    if key is None:
        raise HarnessError(f"unsupported platform {sys.platform}")
    entry = manifest["platforms"][key]
    dest = Path(args.dest)
    dest.mkdir(parents=True, exist_ok=True)
    tarball = dest / "agent-desktop.tgz"
    upstream.fetch_file(manifest["tarball"]["url"], tarball)
    upstream.verify_integrity(tarball, manifest["tarball"]["integrity"])
    with tarfile.open(tarball, "r:gz") as archive:
        files = upstream.index_archive(archive)
        for item in [entry["binary"], *entry.get("helpers", [])]:
            member = files.get(item["member"])
            if member is None:
                raise HarnessError(f"tarball has no {item['member']!r}")
            target = dest / Path(item["member"]).name
            actual = copy_member(archive, member, target)
            if actual != item["sha256"]:
                raise HarnessError(f"{item['member']} sha256 {actual} does not match the manifest")
            target.chmod(0o755)
            print(f"verified {target.name} sha256={actual}")
    tarball.unlink()
    print(json.dumps({"platform": key, "version": manifest["version"], "engine": str(engine_path(manifest, key, dest))}))
    return 0


def build_parser():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = parser.add_subparsers(dest="command", required=True)
    install = sub.add_parser("install", help="download and verify the pinned engine")
    install.add_argument("--manifest", default=str(MANIFEST))
    install.add_argument("--dest", required=True, help="directory for the verified binary and helpers")
    install.set_defaults(func=command_install)
    run = sub.add_parser("run", help="run the acceptance scenario on this platform")
    run.add_argument("--xmesh-ref", action="store_true", help="also check the Go ref adapter on a GitHub-hosted runner")
    run.add_argument("--dest", required=True, help="directory the install command wrote to")
    run.add_argument("--electron", default="", help="Electron binary; defaults to ui/node_modules/electron/dist")
    run.add_argument("--gtk-python", default="/usr/bin/python3", help="interpreter with PyGObject and GTK 3")
    run.add_argument("--workdir", required=True, help="scratch directory for snapshots, fixture state and logs")
    run.add_argument("--report", required=True, help="JSON report path")
    run.set_defaults(func=command_run)
    return parser


def main(argv=None):
    args = build_parser().parse_args(argv)
    try:
        return args.func(args)
    except HarnessError as error:
        print(f"agent-desktop validation failed: {error}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
