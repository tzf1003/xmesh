package computer

import (
	"runtime"
	"testing"
)

func TestDefaultEngineByPlatform(t *testing.T) {
	cases := map[string]Engine{"darwin": EngineAgentDesktop, "linux": EngineNative, "windows": EngineNative}
	for goos, want := range cases {
		if got := defaultEngine(goos); got != want {
			t.Fatalf("defaultEngine(%q) = %q, want %q", goos, got, want)
		}
	}
}

// A missing engine file and an empty engine name both select the platform
// default; an explicit native choice written to the state dir overrides it.
func TestEngineDefaultSelection(t *testing.T) {
	want := defaultEngine(runtime.GOOS)
	dir := t.TempDir()
	if e, err := ReadEngine(dir); err != nil || e != want {
		t.Fatalf("missing engine file = %q, %v; want %q", e, err, want)
	}
	if e, err := ParseEngine(""); err != nil || e != want {
		t.Fatalf("empty engine = %q, %v; want %q", e, err, want)
	}
	if err := WriteEngine(dir, EngineNative); err != nil {
		t.Fatal(err)
	}
	if e, err := ReadEngine(dir); err != nil || e != EngineNative {
		t.Fatalf("explicit native must override the default: %q, %v", e, err)
	}
}
