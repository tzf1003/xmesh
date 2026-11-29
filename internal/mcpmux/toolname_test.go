package mcpmux

import "testing"

func TestFormatExposedName_SanitizesAndBounds(t *testing.T) {
	cases := []struct {
		prefix string
		sep    string
		tool   string
		want   string
	}{
		{"", "", "fs.read", "fs_read"},
		{"", "", "sys.info", "sys_info"},
		{"local", "__", "fs_read", "local__fs_read"},
		{"win-dev-01", "__", "exec.run", "win-dev-01__exec_run"},
		{"ida", "_", "decompile_function", "ida_decompile_function"},
		{"ida", "_", "ns.tool/v2:run", "ida_ns_tool_v2_run"},
	}
	for _, tc := range cases {
		got := FormatExposedName(tc.prefix, tc.sep, tc.tool, MaxExposedToolNameLen)
		if got != tc.want {
			t.Fatalf("FormatExposedName(%q, %q, %q) = %q, want %q", tc.prefix, tc.sep, tc.tool, got, tc.want)
		}
		if !ValidMCPToolName(got) || len(got) > MaxExposedToolNameLen {
			t.Fatalf("invalid exposed name %q (len=%d)", got, len(got))
		}
	}
}

func TestFormatExposedName_DeterministicTruncationAndHash(t *testing.T) {
	longNode := "very-long-production-windows-workstation-01"
	first := FormatExposedName(longNode, DeviceSeparator, "computer_action_status", MaxExposedToolNameLen)
	second := FormatExposedName(longNode, DeviceSeparator, "computer_action_status", MaxExposedToolNameLen)
	other := FormatExposedName(longNode, DeviceSeparator, "computer_list_windows", MaxExposedToolNameLen)
	if first != second {
		t.Fatalf("not deterministic: %q != %q", first, second)
	}
	if first == other {
		t.Fatalf("distinct tools collided: %q", first)
	}
	for _, name := range []string{first, other} {
		if !ValidMCPToolName(name) {
			t.Fatalf("invalid MCP tool name %q", name)
		}
		if len("mcp_xmesh_"+name) > 64 || len("mcp_12345678901_"+name) > 64 {
			t.Fatalf("exceeds 64 chars with prefix: %q (len=%d)", name, len(name))
		}
	}

	// Backend with long tool name preserves backend prefix and hashes deterministically.
	b1 := FormatExposedName("ida", "_", "extremely_long_upstream_tool_name_that_exceeds_limit_one", MaxExposedToolNameLen)
	b2 := FormatExposedName("ida", "_", "extremely_long_upstream_tool_name_that_exceeds_limit_two", MaxExposedToolNameLen)
	if b1 == b2 || !ValidMCPToolName(b1) || len(b1) > MaxExposedToolNameLen {
		t.Fatalf("backend truncation failed: %q vs %q", b1, b2)
	}
}

func TestSplitDevicePrefix(t *testing.T) {
	for _, tc := range []struct {
		in     string
		device string
		tool   string
		ok     bool
	}{
		{"local__fs_read", "local", "fs_read", true},
		{"win-dev-01__exec_run", "win-dev-01", "exec_run", true},
		{"local/fs.read", "local", "fs.read", true},
		{"fs_read", "", "", false},
	} {
		d, tool, ok := SplitDevicePrefix(tc.in)
		if d != tc.device || tool != tc.tool || ok != tc.ok {
			t.Fatalf("SplitDevicePrefix(%q) = (%q, %q, %v), want (%q, %q, %v)", tc.in, d, tool, ok, tc.device, tc.tool, tc.ok)
		}
	}
}
