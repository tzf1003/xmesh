package filelimit

import (
	"math"
	"testing"
)

func TestParse(t *testing.T) {
	for raw, want := range map[string]int64{"": 1 << 30, "unlimited": 0, "1": 1, "3B": 3, "2KiB": 2048, "4MiB": 4 << 20, "12GiB": 12 << 30, "1TiB": 1 << 40, "9223372036854775807": math.MaxInt64} {
		if got, err := Parse(raw); err != nil || got != want {
			t.Errorf("Parse(%q) = %d, %v, want %d", raw, got, err, want)
		}
	}
	for _, raw := range []string{"0", "-3B", "1KB", "16GiB ", "8388608TiB", "9223372036854775808", "18446744073709551616"} {
		if _, err := Parse(raw); err == nil {
			t.Errorf("unexpectedly accepted %q", raw)
		}
	}
}
