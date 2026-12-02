#!/usr/bin/env python3
"""GTK 3 test window for the agent-desktop Linux acceptance (#217). Test-only.

The window writes what it observed to $XMESH_AD_STATE after every change, so the
validator can check that an engine action really reached the application:
  clicks  - times "Click target" was clicked
  text    - contents of the "Text target" entry
  scroll  - vertical scroll offset of "Scroll target"
"""

import json
import os

import gi

gi.require_version("Gtk", "3.0")
from gi.repository import GLib, Gtk  # noqa: E402

TITLE = os.environ.get("XMESH_AD_TITLE", "xmesh-ad-gtk")
STATE = os.environ["XMESH_AD_STATE"]
state = {"clicks": 0, "text": "", "scroll": 0.0}


def write_state():
    tmp = STATE + ".tmp"
    with open(tmp, "w", encoding="utf-8") as handle:
        json.dump(state, handle)
    os.replace(tmp, STATE)


def named(widget, name):
    widget.get_accessible().set_name(name)
    return widget


def on_click(_button):
    state["clicks"] += 1
    write_state()


def on_text_changed(entry):
    state["text"] = entry.get_text()
    write_state()


def on_scroll(adjustment):
    state["scroll"] = adjustment.get_value()
    write_state()


def main():
    GLib.set_prgname(TITLE)
    GLib.set_application_name(TITLE)
    window = Gtk.Window(title=TITLE)
    window.set_default_size(640, 480)
    window.connect("destroy", Gtk.main_quit)

    box = Gtk.Box(orientation=Gtk.Orientation.VERTICAL, spacing=6)
    window.add(box)

    entry = named(Gtk.Entry(), "Text target")
    entry.connect("changed", on_text_changed)
    box.pack_start(entry, False, False, 0)

    button = named(Gtk.Button(label="Click target"), "Click target")
    button.connect("clicked", on_click)
    box.pack_start(button, False, False, 0)

    scroller = named(Gtk.ScrolledWindow(), "Scroll target")
    scroller.set_policy(Gtk.PolicyType.NEVER, Gtk.PolicyType.AUTOMATIC)
    scroller.set_vexpand(True)
    rows = Gtk.ListBox()
    for index in range(100):
        rows.add(Gtk.Label(label=f"row-{index:03d}", xalign=0))
    scroller.add(rows)
    scroller.get_vadjustment().connect("value-changed", on_scroll)
    box.pack_start(scroller, True, True, 0)

    window.show_all()
    write_state()
    Gtk.main()


if __name__ == "__main__":
    main()
