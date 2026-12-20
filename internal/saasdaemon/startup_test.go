package saasdaemon

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
)

func TestStartupOnlyChangesOwnedLoginRegistration(t *testing.T) {
	for _, platform := range []string{"linux", "darwin", "windows"} {
		t.Run(platform, func(t *testing.T) {
			s := service{platform: platform, directory: t.TempDir(), user: "123", name: "test", origin: "https://example.test", executable: "/opt/example"}
			calls := 0
			s.scheduler = func(_ context.Context, got service, op operation) (taskInfo, error) {
				calls++
				if got.name != s.name || op != startupOff {
					t.Fatal("unexpected startup operation")
				}
				return taskInfo{present: true, state: taskDisabled}, nil
			}
			s.run = func(_ context.Context, cmd, input string, args ...string) (string, error) {
				calls++
				line := strings.Join(args, " ")
				switch line {
				case "disable gui/123/test", "--user disable test.service":
					return "", nil
				case "print-disabled gui/123":
					return `"test" => disabled`, nil
				case "--user is-enabled test.service":
					return "disabled", fmt.Errorf("disabled")
				default:
					t.Fatal("unexpected command")
				}
				return "", nil
			}
			off := false
			if platform != "windows" {
				if v, e := s.startup(t.Context(), &off); e != nil || v["supported"] != false || calls != 0 {
					t.Fatal("external service modified")
				}
				if err := os.WriteFile(s.path(), s.definition(), 0600); err != nil {
					t.Fatal(err)
				}
			}
			result, err := s.startup(t.Context(), &off)
			if err != nil || result["enabled"] != false || result["supported"] != true {
				t.Fatal(err, result)
			}
		})
	}
}
