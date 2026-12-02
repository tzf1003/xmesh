#!/usr/bin/env python3
"""Unit tests for the decision logic in agent_desktop_validate.py (no engine, no display)."""

import sys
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
        self.assertEqual(keys, ["type", "focus-window", "focus", "type --headed"])
        self.assertIn(("focus", "POLICY_DENIED"), trail)

    def test_failed_window_focus_never_sends_physical_input(self):
        envelope, mode, _, keys = self.run_type({"type": DENIED, "focus-window": FAILED})
        self.assertEqual(mode, "set_value")
        self.assertTrue(envelope["ok"])
        self.assertEqual(keys, ["type", "focus-window", "set-value"])

    def test_refused_physical_typing_falls_back_to_set_value(self):
        envelope, mode, _, keys = self.run_type({"type": DENIED, "type --headed": FAILED})
        self.assertEqual(mode, "set_value")
        self.assertTrue(envelope["ok"])
        self.assertEqual(keys, ["type", "focus-window", "focus", "type --headed", "set-value"])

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
        self.assertEqual(keys, ["click", "focus-window", "focus", "click --headed"])

    def test_refused_physical_click_is_a_failure(self):
        envelope, mode, _, keys = self.run_click({"click": DENIED, "click --headed": FAILED})
        self.assertFalse(envelope["ok"])
        self.assertEqual(mode, "headed_focus")
        self.assertEqual(keys, ["click", "focus-window", "focus", "click --headed"])

    def test_failed_window_focus_never_sends_physical_click(self):
        envelope, mode, _, keys = self.run_click({"click": DENIED, "focus-window": FAILED})
        self.assertFalse(envelope["ok"])
        self.assertEqual(keys, ["click", "focus-window"])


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


if __name__ == "__main__":
    unittest.main()
