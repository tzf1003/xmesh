#!/usr/bin/env python3
"""Unit tests for the decision logic in agent_desktop_validate.py (no engine, no display)."""

import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))

import agent_desktop_validate as adv  # noqa: E402


class FakeWheel:
    """Stands in for the engine. A scroll moves the offset by 10 per step, clamped to [0, 1000].

    direction 'up': positive dy scrolls toward the top (the measured Linux/X11 behaviour).
    direction 'down': positive dy scrolls toward the bottom.
    direction 'none': the wheel does nothing.
    """

    def __init__(self, direction, fail=False):
        self.direction = direction
        self.fail = fail
        self.offset = 0.0
        self.calls = []

    def call(self, *args, timeout=240):
        self.calls.append(args)
        if self.fail:
            return {"ok": False, "error": {"code": "ACTION_NOT_SUPPORTED", "message": "no pointer"}}
        dy = int(next(arg.split("=", 1)[1] for arg in args if arg.startswith("--dy=")))
        sign = {"up": -1, "down": 1, "none": 0}[self.direction]
        self.offset = min(1000.0, max(0.0, self.offset + sign * dy * 10))
        return {"ok": True}

    def read(self):
        return self.offset


class MeasureWheelTest(unittest.TestCase):
    def setUp(self):
        patcher = mock.patch.object(adv, "settled", lambda read: read())
        patcher.start()
        self.addCleanup(patcher.stop)

    def test_positive_dy_moving_toward_top_is_up(self):
        engine = FakeWheel("up")
        result = adv.measure_wheel(engine, (10, 10), engine.read)
        self.assertEqual(result["positive_dy_moves_view"], "up")
        self.assertEqual([sample["dy"] for sample in result["samples"]], [-15, 15])

    def test_positive_dy_moving_toward_bottom_is_down(self):
        engine = FakeWheel("down")
        result = adv.measure_wheel(engine, (10, 10), engine.read)
        self.assertEqual(result["positive_dy_moves_view"], "down")

    def test_no_movement_is_unclear(self):
        engine = FakeWheel("none")
        result = adv.measure_wheel(engine, (10, 10), engine.read)
        self.assertEqual(result["positive_dy_moves_view"], "unclear")

    def test_wheel_failure_raises(self):
        engine = FakeWheel("up", fail=True)
        with self.assertRaises(adv.HarnessError):
            adv.measure_wheel(engine, (10, 10), engine.read)


class WheelStepTest(unittest.TestCase):
    """The 'wheel moves view' step passes only for the direction the contract records (#217)."""

    def wheel(self, direction, start=0.0, offsets=(150.0, 0.0)):
        return {
            "positive_dy_moves_view": direction,
            "start": start,
            "samples": [{"dy": -15, "offset": offsets[0]}, {"dy": 15, "offset": offsets[1]}],
        }

    def test_recorded_direction_with_movement_passes(self):
        self.assertEqual(adv.WHEEL_POSITIVE_DY, "up")
        self.assertTrue(adv.wheel_moves_as_documented(self.wheel("up")))

    def test_opposite_direction_fails_even_though_the_view_moved(self):
        self.assertFalse(adv.wheel_moves_as_documented(self.wheel("down")))

    def test_unclear_direction_fails(self):
        self.assertFalse(adv.wheel_moves_as_documented(self.wheel("unclear", offsets=(0.0, 0.0))))

    def test_recorded_direction_without_movement_fails(self):
        self.assertFalse(adv.wheel_moves_as_documented(self.wheel("up", offsets=(0.0, 0.0))))


FAILED = {"ok": False, "error": {"code": "ACTION_FAILED", "message": "refused"}}
DENIED = {"ok": False, "error": {"code": "POLICY_DENIED", "message": "Target is not actionable"}}
STALE = {"ok": False, "error": {"code": "STALE_REF", "message": "ref expired"}}
GOOD = {"ok": True}


class Routes:
    """Scripted engine. Each call is recorded as its command name, plus ' --headed' for physical delivery.
    Commands without a scripted answer succeed."""

    def __init__(self, answers):
        self.answers = answers
        self.keys = []

    def call(self, *args, timeout=240):
        key = args[0] + (" --headed" if "--headed" in args else "")
        self.keys.append(key)
        return self.answers.get(key, GOOD)


class TypeRouteTest(unittest.TestCase):
    WINDOW = {"id": "w-1"}

    def run_type(self, answers):
        engine = Routes(answers)
        envelope, mode, trail = adv.type_text(engine, self.WINDOW, "@s1:e4", "agent-desktop")
        return envelope, mode, trail, engine.keys

    def test_semantic_success_never_uses_focus_or_physical_input(self):
        envelope, mode, trail, keys = self.run_type({})
        self.assertTrue(envelope["ok"])
        self.assertEqual(mode, "semantic")
        self.assertEqual(keys, ["type"])
        self.assertEqual(trail, [("type", "ok")])

    def test_denied_then_front_and_physical_typing_even_if_element_focus_is_refused(self):
        # Electron refuses SetFocus on the field but still takes physical keys once the window is fronted.
        envelope, mode, trail, keys = self.run_type({"type": DENIED, "focus": DENIED})
        self.assertTrue(envelope["ok"])
        self.assertEqual(mode, "headed_focus")
        self.assertEqual(keys, ["type", "focus-window --headed", "focus", "type --headed"])
        self.assertIn(("focus", "POLICY_DENIED"), trail)

    def test_failed_window_focus_never_sends_physical_input(self):
        envelope, mode, _, keys = self.run_type({"type": DENIED, "focus-window --headed": FAILED})
        self.assertEqual(mode, "set_value")
        self.assertTrue(envelope["ok"])
        self.assertEqual(keys, ["type", "focus-window --headed", "set-value"])

    def test_refused_physical_typing_falls_back_to_set_value(self):
        envelope, mode, _, keys = self.run_type({"type": DENIED, "type --headed": FAILED})
        self.assertEqual(mode, "set_value")
        self.assertTrue(envelope["ok"])
        self.assertEqual(keys, ["type", "focus-window --headed", "focus", "type --headed", "set-value"])

    def test_other_errors_are_not_retried(self):
        envelope, mode, _, keys = self.run_type({"type": STALE})
        self.assertEqual(mode, "semantic")
        self.assertEqual(envelope["error"]["code"], "STALE_REF")
        self.assertEqual(keys, ["type"])


class ClickRouteTest(unittest.TestCase):
    WINDOW = {"id": "w-1"}

    def run_click(self, answers):
        engine = Routes(answers)
        envelope, mode, trail = adv.click_ref(engine, self.WINDOW, "@s1:e5")
        return envelope, mode, trail, engine.keys

    def test_semantic_click(self):
        envelope, mode, _, keys = self.run_click({})
        self.assertTrue(envelope["ok"])
        self.assertEqual((mode, keys), ("semantic", ["click"]))

    def test_denied_click_uses_physical_click_after_front_and_focus(self):
        envelope, mode, _, keys = self.run_click({"click": DENIED, "focus": DENIED})
        self.assertTrue(envelope["ok"])
        self.assertEqual(mode, "headed_focus")
        self.assertEqual(keys, ["click", "focus-window --headed", "focus", "click --headed"])

    def test_refused_physical_click_is_a_failure(self):
        envelope, mode, _, keys = self.run_click({"click": DENIED, "click --headed": FAILED})
        self.assertFalse(envelope["ok"])
        self.assertEqual(mode, "headed_focus")
        self.assertEqual(keys, ["click", "focus-window --headed", "focus", "click --headed"])

    def test_failed_window_focus_never_sends_physical_click(self):
        envelope, mode, _, keys = self.run_click({"click": DENIED, "focus-window --headed": FAILED})
        self.assertFalse(envelope["ok"])
        self.assertEqual(keys, ["click", "focus-window --headed"])


class XmeshRefTest(unittest.TestCase):
    TITLE = "xmesh-ad-gtk-0123456789abcdef"
    WINDOW = {"id": "w-1.6-org-a11y-atspi-accessible-4", "title": TITLE}

    def setUp(self):
        self.engine = adv.Engine("/test/agent-desktop", {"DISPLAY": ":99"})
        self.report = {"window_title": self.TITLE, "steps": []}

    def test_non_hosted_runner_is_rejected_before_desktop_access(self):
        with mock.patch.dict(adv.os.environ, {"GITHUB_ACTIONS": "true", "RUNNER_ENVIRONMENT": "self-hosted"}):
            with self.assertRaisesRegex(adv.HarnessError, "GitHub-hosted"):
                adv.command_run(mock.Mock(xmesh_ref=True))

    @mock.patch.object(adv.subprocess, "run")
    @mock.patch.object(adv, "read_state", return_value={"clicks": 1})
    def test_wrong_window_or_used_fixture_never_launches_go(self, read, run):
        with self.assertRaisesRegex(adv.HarnessError, "identity"):
            adv.exercise_xmesh_ref(self.engine, dict(self.WINDOW, title=self.TITLE + " copy"), None, self.report)
        read.assert_not_called()
        with self.assertRaisesRegex(adv.HarnessError, "fresh"):
            adv.exercise_xmesh_ref(self.engine, self.WINDOW, None, self.report)
        run.assert_not_called()

    def test_go_result_and_one_observed_click_are_both_required(self):
        for status, clicks in [(0, 1), (0, 0), (0, 2), (1, 1)]:
            with self.subTest(status=status, clicks=clicks), \
                    mock.patch.object(adv.subprocess, "run", return_value=mock.Mock(returncode=status)) as run, \
                    mock.patch.object(adv, "wait_for", side_effect=lambda predicate, timeout: predicate()), \
                    mock.patch.object(adv, "read_state", side_effect=[{"clicks": 0}, {"clicks": clicks}, {"clicks": clicks}]):
                if status == 0 and clicks == 1:
                    adv.exercise_xmesh_ref(self.engine, self.WINDOW, None, self.report)
                else:
                    with self.assertRaises(adv.HarnessError):
                        adv.exercise_xmesh_ref(self.engine, self.WINDOW, None, self.report)
                run.assert_called_once()
                self.assertIn("-count=1", run.call_args.args[0])
                env = run.call_args.kwargs["env"]
                self.assertEqual((env["XMESH_TEST_AD_TITLE"], env["XMESH_TEST_AD_WINDOW_ID"]),
                                 (self.TITLE, self.WINDOW["id"]))
                self.assertEqual(self.report["steps"][-1]["ok"], status == 0 and clicks == 1)


class HoverRouteTest(unittest.TestCase):
    WINDOW = {"id": "w-1"}

    def run_hover(self, answers):
        engine = Routes(answers)
        with mock.patch.object(adv.time, "sleep"):
            result = adv.hover(engine, self.WINDOW, (10, 20))
        return result, engine.keys

    def test_hover_fronts_the_window_with_explicit_headed_focus(self):
        # Upstream 1.4.0 refuses headless focus-window (POLICY_DENIED, focus_steal).
        result, keys = self.run_hover({})
        self.assertTrue(result["ok"])
        self.assertEqual(keys, ["focus-window --headed", "mouse-move --headed"])

    def test_refused_window_focus_stops_before_moving_the_pointer(self):
        result, keys = self.run_hover({"focus-window --headed": DENIED})
        self.assertEqual(result["error"]["code"], "POLICY_DENIED")
        self.assertEqual(keys, ["focus-window --headed"])


class FindEditableTest(unittest.TestCase):
    def test_document_area_beats_a_text_label_with_a_ref(self):
        tree = {"role": "window", "children": [
            {"role": "text", "name": "Status", "ref_id": "@s1:e2"},
            {"role": "document", "name": "Text Editor", "ref_id": "@s1:e5"},
        ]}
        self.assertEqual(adv.find_editable(tree)["ref_id"], "@s1:e5")

    def test_no_editable_element_returns_none(self):
        self.assertIsNone(adv.find_editable({"role": "button", "ref_id": "@s1:e1"}))


class TreeHelpersTest(unittest.TestCase):
    TREE = {
        "role": "window",
        "children": [
            {"role": "text", "name": "Scroll target"},
            {"role": "group", "name": "Scroll target", "ref_id": "@s1:e7", "bounds": {"x": 0, "y": 0, "width": 4, "height": 2}},
        ],
    }

    def test_find_node_skips_nodes_without_a_ref_by_default(self):
        self.assertEqual(adv.find_node(self.TREE, "Scroll target")["ref_id"], "@s1:e7")

    def test_find_node_without_ref_requirement_returns_first_match(self):
        self.assertEqual(adv.find_node(self.TREE, "Scroll target", need_ref=False)["role"], "text")

    def test_center_of_accepts_dict_and_list_bounds(self):
        self.assertEqual(adv.center_of({"x": 480.0, "y": 260.0, "width": 640.0, "height": 480.0}), (800, 500))
        self.assertEqual(adv.center_of([10, 20, 100, 50]), (60, 45))

    def test_center_of_rejects_empty_or_missing_bounds(self):
        self.assertIsNone(adv.center_of({"x": 0, "y": 0, "width": 0, "height": 10}))
        self.assertIsNone(adv.center_of(None))


class WindowAreaTest(unittest.TestCase):
    def test_area_of_the_listed_window(self):
        engine = Routes({"list-windows": {"ok": True, "data": [
            {"id": "w-1", "bounds": {"width": 640, "height": 480}},
            {"id": "w-2", "bounds": {"width": 10, "height": 10}},
        ]}})
        self.assertEqual(adv.window_area(engine, {"id": "w-1"}), 640 * 480)

    def test_unlisted_or_failed_listing_is_zero(self):
        self.assertEqual(adv.window_area(Routes({"list-windows": FAILED}), {"id": "w-1"}), 0.0)
        self.assertEqual(adv.window_area(Routes({"list-windows": {"ok": True, "data": []}}), {"id": "w-1"}), 0.0)


class ScriptedListing:
    """list-windows answers from a fixed sequence; the last answer repeats. list-apps answers with apps."""

    def __init__(self, *envelopes, apps=None):
        self.envelopes = list(envelopes)
        self.apps = apps or {"ok": True, "data": [{"name": "electron", "pid": 7}]}

    def call(self, *args, timeout=240):
        if args == ("list-apps",):
            return self.apps
        assert args == ("list-windows",), args
        return self.envelopes.pop(0) if len(self.envelopes) > 1 else self.envelopes[0]


class FakeProc:
    def __init__(self, returncode=None):
        self.returncode = returncode

    def poll(self):
        return self.returncode


class FindWindowTest(unittest.TestCase):
    def test_returns_the_window_whose_title_matches(self):
        listing = ScriptedListing({"ok": True, "data": [
            {"id": "w-1", "title": "other"}, {"id": "w-2", "title": "xmesh-ad-electron"}]})
        self.assertEqual(adv.find_window(listing, "xmesh-ad-electron", timeout=5)["id"], "w-2")

    def test_exited_fixture_fails_at_once_and_names_the_windows_it_saw(self):
        listing = ScriptedListing({"ok": True, "data": [
            {"id": "w-1", "title": "electron", "app_name": "electron", "pid": 7, "visible": False}]})
        with self.assertRaises(adv.HarnessError) as raised:
            adv.find_window(listing, "xmesh-ad-electron", timeout=120, proc=FakeProc(returncode=1))
        message = str(raised.exception)
        self.assertIn("exited with code 1", message)
        self.assertIn("title='electron'", message)
        self.assertIn("pid=7", message)

    def test_timeout_reports_the_listing_error_when_the_engine_fails(self):
        listing = ScriptedListing({"ok": False, "error": {"code": "ACTION_NOT_SUPPORTED"}})
        with mock.patch.object(adv.time, "monotonic", side_effect=[0.0, 1000.0]):
            with self.assertRaises(adv.HarnessError) as raised:
                adv.find_window(listing, "xmesh-ad-electron", timeout=5, proc=FakeProc(returncode=None))
        self.assertIn("not found", str(raised.exception))
        self.assertIn("ACTION_NOT_SUPPORTED", str(raised.exception))
        self.assertIn("fixture running", str(raised.exception))
        self.assertIn('"name": "electron"', str(raised.exception))
        self.assertIn("ACTION_NOT_SUPPORTED", str(raised.exception))


class ElectronLaunchTest(unittest.TestCase):
    def test_flags_are_no_sandbox_and_no_gpu(self):
        self.assertEqual(adv.electron_flags(), ["--no-sandbox", "--disable-gpu"])

    def test_linux_turns_on_accessibility_through_the_environment(self):
        self.assertEqual(adv.electron_env("linux"), {"ACCESSIBILITY_ENABLED": "1"})

    def test_windows_needs_no_extra_environment(self):
        self.assertEqual(adv.electron_env("win32"), {})


class FakeNotepad:
    """Scripted Notepad. The caption Maximize button enlarges the window and the editor gets a new ref in the
    re-snapshot, so the test fails if the harness types into a ref from the first snapshot."""

    BEFORE = {"role": "window", "name": "Untitled - Notepad", "children": [
        {"role": "button", "name": "Maximize", "ref_id": "@s1:e11"},
        {"role": "document", "name": "Text Editor", "ref_id": "@s1:e1"},
    ]}
    AFTER = {"role": "window", "name": "Untitled - Notepad", "children": [
        {"role": "button", "name": "Restore", "ref_id": "@s2:e11"},
        {"role": "document", "name": "Text Editor", "ref_id": "@s2:e4"},
    ]}

    def __init__(self):
        self.maximized = False
        self.calls = []

    def call(self, *args, timeout=240):
        self.calls.append(args)
        if args[0] == "snapshot":
            return {"ok": True, "data": {"ref_count": 3, "tree": self.AFTER if self.maximized else self.BEFORE}}
        if args[0] == "list-windows":
            width, height = (1600, 900) if self.maximized else (800, 600)
            return {"ok": True, "data": [{"id": "w-1", "bounds": {"width": width, "height": height}}]}
        if args[0] == "click" and args[1] == "@s1:e11":
            self.maximized = True
        if args[0] == "get":
            return {"ok": True, "data": {"value": adv.TEXT}}
        return GOOD


class NotepadRouteTest(unittest.TestCase):
    def test_maximize_then_type_into_the_re_snapshotted_editor(self):
        engine = FakeNotepad()
        report = {"steps": []}
        with tempfile.TemporaryDirectory() as tmp:
            adv.exercise(engine, {"id": "w-1"}, None, report, attempts=1, artifacts=Path(tmp))
        self.assertEqual([step["step"] for step in report["steps"]], [
            "snapshot", "find maximize", "window listed", "click maximize", "maximize effect",
            "snapshot maximized", "find editor", "type", "read value",
        ])
        self.assertTrue(all(step["ok"] for step in report["steps"]))
        self.assertIn(("click", "@s1:e11"), engine.calls)
        self.assertIn(("type", "@s2:e4", adv.TEXT), engine.calls)
        self.assertFalse(any(call[0] == "type" and call[1] == "@s1:e1" for call in engine.calls))


if __name__ == "__main__":
    unittest.main()
