package scenario

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

// EvalTiming must match the compressed config the bridge actually loads.
func TestTimingMatchesConfig(t *testing.T) {
	for _, f := range []string{"../../sites/eval/ahu-1.yaml", "../../sites/eval/elevator-1.yaml"} {
		b, _ := os.ReadFile(f)
		var m struct {
			Device struct {
				Poll     struct{ Interval string }
				Endpoint struct{ Timeout string }
			}
		}
		yaml.Unmarshal(b, &m)
		if d, _ := time.ParseDuration(m.Device.Poll.Interval); d != EvalTiming.Poll {
			t.Errorf("%s poll %s, EvalTiming.Poll %s", f, d, EvalTiming.Poll)
		}
		if d, _ := time.ParseDuration(m.Device.Endpoint.Timeout); d != EvalTiming.DeviceTimeout {
			t.Errorf("%s timeout %s, EvalTiming.DeviceTimeout %s", f, d, EvalTiming.DeviceTimeout)
		}
	}
	b, _ := os.ReadFile("../../sites/eval-bridge.yaml")
	var s struct {
		Poll struct {
			CommLossCycles int `yaml:"comm_loss_cycles"`
		}
	}
	yaml.Unmarshal(b, &s)
	if s.Poll.CommLossCycles != EvalTiming.CommLossCycles {
		t.Errorf("comm_loss_cycles %d vs %d", s.Poll.CommLossCycles, EvalTiming.CommLossCycles)
	}
}

// Each pre-flight dir must differ from sites/eval by exactly one line, so a
// failure is about the seeded error and nothing else.
func TestPreflightDirsHaveOneSeededError(t *testing.T) {
	for _, dir := range []string{"bad-address", "unknown-rule-point", "shared-address"} {
		changed := 0
		files, _ := filepath.Glob("../../sites/eval/*.yaml")
		if len(files) < 3 {
			t.Fatalf("eval site files: %v", files)
		}
		for _, path := range files {
			f := filepath.Base(path)
			a, _ := os.ReadFile("../../sites/eval/" + f)
			b, err := os.ReadFile("../../sites/preflight/" + dir + "/" + f)
			if err != nil {
				t.Fatal(err)
			}
			al, bl := strings.Split(string(a), "\n"), strings.Split(string(b), "\n")
			if len(al) != len(bl) {
				t.Fatalf("%s/%s: line count changed", dir, f)
			}
			for i := range al {
				if al[i] != bl[i] {
					changed++
				}
			}
		}
		if changed != 1 {
			t.Errorf("%s: %d changed lines, want exactly 1", dir, changed)
		}
	}
}

func TestScenarioNamesUniqueAndNamed(t *testing.T) {
	seen := map[string]bool{}
	for _, s := range All {
		if seen[s.Name] || len(s.ACs) == 0 || s.Run == nil {
			t.Errorf("scenario %q: duplicate, no ACs or no Run", s.Name)
		}
		seen[s.Name] = true
	}
}
