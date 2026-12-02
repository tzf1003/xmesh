#!/usr/bin/env bash
# Runs a command inside an X11 session that agent-desktop can drive: an AT-SPI bus and a window
# manager (without a WM the engine cannot identify Electron windows). Use it on a private display:
#   xvfb-run -a -s '-screen 0 1600x1000x24' dbus-run-session -- \
#     scripts/agent_desktop_fixtures/linux-session.sh python3 scripts/agent_desktop_validate.py run ...
set -euo pipefail

: "${DISPLAY:?DISPLAY must point at a private X server (xvfb-run, or a test Xvfb)}"
: "${DBUS_SESSION_BUS_ADDRESS:?run under dbus-run-session so AT-SPI gets a private bus}"
case "$DISPLAY" in
  :0 | :0.*)
    echo "refusing DISPLAY=$DISPLAY: that is a user desktop, not a test display" >&2
    exit 2
    ;;
esac

# agent-desktop's pointer input is X11-only; a Wayland session would refuse it.
unset WAYLAND_DISPLAY
export XDG_SESSION_TYPE=x11 GDK_BACKEND=x11

log_dir="${XMESH_AD_LOG_DIR:-$(mktemp -d)}"
mkdir -p "$log_dir"

/usr/libexec/at-spi-bus-launcher --launch-immediately >"$log_dir/at-spi.log" 2>&1 &
openbox >"$log_dir/openbox.log" 2>&1 &
trap 'kill $(jobs -p) 2>/dev/null || true' EXIT

"$@"
