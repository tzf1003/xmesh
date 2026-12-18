#!/usr/bin/env python3
"""Verify vendored source and pure macOS background recipes without desktop input."""
import base64
import hashlib
import json
import pathlib
import platform
import struct
import subprocess
import sys
import tempfile
import unittest
from unittest import mock
import zlib

scripts = pathlib.Path(__file__).resolve().parent
if str(scripts) not in sys.path:
    sys.path.insert(0, str(scripts))
import accept_computer_background as harness


def verify_snapshot(root):
    vendor = root / "computer-native/macos/vendor/open-computer-use"
    manifest = json.loads((vendor / "upstream.json").read_text())
    assert len(manifest["revision"]) == 40
    for name, info in manifest["files"].items():
        assert pathlib.Path(name).name == name
        assert hashlib.sha256((vendor / name).read_bytes()).hexdigest() == info["sha256"], name
    return vendor


def verify_focus_stall_guard():
    # A focus sample older than the limit can hide a focus change, so the
    # acceptance harness must stop rather than pass on stale identity.
    fields = {"x": 1.0, "y": 2.0, "pid": 3, "app_name": "Fixture", "focus_generation": 4, "focus_available": True}
    limit = harness.FOCUS_SAMPLE_MAX_AGE_MS
    with tempfile.TemporaryDirectory(prefix="xmesh-focus-guard-") as temporary:
        observation = pathlib.Path(temporary) / "observation.json"
        harness.observation_file = observation
        try:
            for age, accepted in ((0, True), (limit, True), (limit + 1, False), (-1, False), (None, False), ("late", False)):
                observation.write_text(json.dumps({**fields, "focus_sample_age_ms": age}))
                try:
                    harness.pointer_and_focus()
                except harness.FocusObservationStalled:
                    assert not accepted, age
                else:
                    assert accepted, age
            observation.write_text(json.dumps(fields))
            try:
                harness.pointer_and_focus()
            except harness.FocusObservationStalled:
                pass
            else:
                raise AssertionError("observation without focus_sample_age_ms was accepted")
        finally:
            harness.observation_file = None


def marker_png(scale, colors):
    """Generate a lossless fixture at logical size 640x560 with no GUI dependency."""
    def chunk(kind, data):
        return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data))
    width, height = 640 * scale, 560 * scale
    rows = bytearray((b"\0" + b"\xff" * width * 3) * height)
    for bottom, color in zip((44, 84), colors):
        for y in range(bottom * scale, (bottom + 24) * scale):
            start = (height - y - 1) * (1 + width * 3) + 1 + (640 - 36) * scale * 3
            rows[start:start+72*scale] = bytes(color) * (24 * scale)
    header = struct.pack(">IIBBBBB", width, height, 8, 2, 0, 0, 0)
    png = b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", header) + chunk(b"IDAT", zlib.compress(rows)) + chunk(b"IEND", b"")
    return base64.b64encode(png).decode()


class RenderChecks(unittest.TestCase):
    target = dict(id="original", app_id="app", width=640, height=560,
                  layout_version=json.dumps([41, 8, [30, 100], -40, 20, 640, 560]))
    state = dict(window=41, cover_window=42, pid=8, occluded=True)
    frame = dict(desktop_epoch="epoch", target_id="original", layout_version=target["layout_version"],
                 image_width=640, image_height=560, capture_region=dict(x=0, y=0, width=640, height=560))

    def test_identity(self):
        cover = dict(self.target, id="cover", layout_version="[42,8]")
        foreign = dict(self.target, id="foreign", layout_version="[41,9]")
        info = {"targets": [cover, foreign, self.target]}
        for app_id in (None, "app"):
            self.assertEqual(harness.fixture_target(info, 8, 41, app_id), self.target)
        for items in ([cover, foreign], [self.target, self.target], [dict(self.target, app_id="wrong")]):
            with self.assertRaises(AssertionError):
                harness.fixture_target({"targets": items}, 8, 41, "app")

    def test_cover(self):
        original = dict(id=41, alpha=1, bounds=[-40, 20, 600, 580])
        cover = dict(original, id=42)
        harness.check_windows(self.state, 8, True, [cover, original], self.target)
        harness.check_windows(dict(self.state, cover_window=0, occluded=False), 8, False, [original], self.target)
        for windows in ([original], [original, cover], [dict(cover, alpha=.9), original], [cover],
                        [dict(cover, bounds=[-39, 20, 600, 580]), original],
                        [cover, dict(original, bounds=[-40, 20, 599, 580])]):
            with self.assertRaises(AssertionError):
                harness.check_windows(self.state, 8, True, windows, self.target)

    def test_frame_binding(self):
        for change in (dict(desktop_epoch="other"), dict(target_id="cover"), dict(layout_version="other"),
                       dict(image_height=900), dict(capture_region=dict(x=1, y=0, width=639, height=560))):
            with self.assertRaises(AssertionError):
                harness.marker_phase(None, dict(self.frame, **change), self.target, "epoch")

    def test_marker_exchange(self):
        for after in (1, 0, -1):
            signal = mock.Mock()
            frames = [dict(self.frame, frame_id="first", phase=0), dict(self.frame, frame_id="second", phase=after)]
            def capture():
                self.assertEqual(signal.touch.called, len(frames) == 1)
                return frames.pop(0)
            with mock.patch.object(harness.time, "monotonic", side_effect=[0, 1, 5]):
                args = (capture, mock.Mock(), lambda frame: frame["phase"], signal)
                if after == 1:
                    self.assertEqual(harness.verify_render(*args)["frame_id"], "second")
                else:
                    with self.assertRaisesRegex(AssertionError, "did not update"):
                        harness.verify_render(*args)

    def test_marker_exchange_rejects_scale_or_layout_change(self):
        for change in (dict(image_width=1280, image_height=1120), dict(layout_version="moved")):
            capture = mock.Mock(side_effect=[self.frame, dict(self.frame, **change)])
            phase = mock.Mock(side_effect=[0, 1])
            with self.assertRaisesRegex(AssertionError, "geometry changed"):
                harness.verify_render(capture, mock.Mock(), phase, mock.Mock())

    @unittest.skipUnless(platform.system() == "Darwin", "uses macOS ImageIO")
    def test_imageio(self):
        with tempfile.TemporaryDirectory(prefix="xmesh-render-probe-") as temporary:
            probe = pathlib.Path(temporary) / "render-probe"
            harness.compile_fixture_tool(scripts.parent, "BackgroundRenderProbe", probe)
            cyan, magenta, dark = (0, 255, 255), (255, 0, 255), (37, 37, 37)
            for scale in (1, 2):
                for colors, expected in [([cyan, magenta], 0), ([magenta, cyan], 1), ([], -1),
                                         ([dark, dark], -1), ([cyan, cyan], -1)]:
                    frame = dict(self.frame, image_width=640*scale, image_height=560*scale, image=marker_png(scale, colors))
                    self.assertEqual(harness.marker_phase(probe, frame, self.target, "epoch"), expected)
                    self.assertNotIn("image", frame)
            with self.assertRaises(subprocess.CalledProcessError):
                harness.marker_phase(probe, dict(self.frame, image=marker_png(2, [cyan, magenta])), self.target, "epoch")


def verify_observer_compiles(root):
    # The acceptance harness compiles this observer at run time. Compiling it
    # here catches Swift errors before a merged change reaches the Mac.
    with tempfile.TemporaryDirectory(prefix="xmesh-observer-") as temporary:
        harness.compile_fixture_tool(root, "DesktopObserver", pathlib.Path(temporary) / "observer")
        harness.compile_fixture_tool(root, "BackgroundFixture", pathlib.Path(temporary) / "fixture")


def main():
    root = pathlib.Path(__file__).resolve().parents[1]
    vendor = verify_snapshot(root)
    bridge = root / "computer-native/macos"
    # The reachable adapter surface must not grow global injection or activation.
    for source in (bridge / "Sources").glob("*.swift"):
        text = source.read_text()
        for forbidden in (".post(tap:", "CGWarpMouseCursorPosition(", ".activate(", "NSPasteboard"):
            assert forbidden not in text, (source.name, forbidden)
    verify_focus_stall_guard()
    suite = unittest.defaultTestLoader.loadTestsFromTestCase(RenderChecks)
    if not unittest.TextTestRunner().run(suite).wasSuccessful():
        raise SystemExit(1)
    if platform.system() != "Darwin":
        print("PASS: pinned source hashes, focus stall guard and background adapter route checks; Swift recipes require macOS")
        return
    verify_observer_compiles(root)
    target = "arm64" if platform.machine() == "arm64" else "x86_64"
    with tempfile.TemporaryDirectory(prefix="xmesh-background-recipes-") as temporary:
        output = pathlib.Path(temporary) / "checks"
        sources = sorted((bridge / "Sources").glob("*.swift")) + sorted(vendor.glob("*.swift"))
        # Exercise the same hooks as build.rs while preserving pinned snapshots.
        staged = []
        for source in sources:
            if source.name in ("SkyClickSimulation.swift", "SkyKeyboardSimulation.swift"):
                text = source.read_text()
                assert text.count("NSWorkspace.shared.frontmostApplication?.processIdentifier") == 1
                text = text.replace("NSWorkspace.shared.frontmostApplication?.processIdentifier", "xmeshFrontmostPID()")
                if source.name == "SkyKeyboardSimulation.swift":
                    text = text.replace("if xmeshFrontmostPID() == target.pid {", "if try xmeshUseDirectKeyboard(target.pid, window: target.windowID) || xmeshFrontmostPID() == target.pid {")
                assert text.count("spi.endSyntheticTargetFocus(focusContext)") == 2
                text = text.replace("spi.endSyntheticTargetFocus(focusContext)", "xmeshEndSyntheticTargetFocus(spi, focusContext, pid: target.pid)")
                source = pathlib.Path(temporary) / source.name
                source.write_text(text)
            staged.append(source)
        subprocess.run(["xcrun", "swiftc", "-swift-version", "5", "-parse-as-library",
                        "-module-name", "XmeshBackgroundChecks", "-target", target + "-apple-macosx14.0",
                        "-o", str(output), *map(str, staged), str(bridge / "Tests/RecipeChecks.swift")], check=True)
        imports=subprocess.check_output(["xcrun","nm","-u",str(output)],text=True)
        symbols={line.split()[-1] for line in imports.splitlines() if line.split()}
        assert "_CGEventPostToPid" in symbols, "process-directed delivery was not linked"
        assert not symbols.intersection({"_CGEventPost","_CGWarpMouseCursorPosition","_SetFrontProcess","_SetFrontProcessWithOptions"}), "background bridge links global input or activation"
        subprocess.run([str(output)], check=True)


if __name__ == "__main__":
    main()
