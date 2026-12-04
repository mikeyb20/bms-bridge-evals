package lint

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mikeyb20/bms-bridge-evals/lab/internal/devmap"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/sim"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/timeline"
	"github.com/mikeyb20/bms-bridge-evals/lab/sims"
	"github.com/mikeyb20/bms-bridge-evals/lab/sims/ahu"
	"github.com/mikeyb20/bms-bridge-evals/lab/sims/elevator"
)

func builtins(t *testing.T) map[string]*devmap.Map {
	t.Helper()
	out := map[string]*devmap.Map{}
	for _, set := range [][]sims.Device{ahu.Devices, elevator.Devices} {
		for _, d := range set {
			m, err := devmap.Parse(d.Map, "built-in")
			if err != nil {
				t.Fatal(err)
			}
			out[m.Device.ID] = m
		}
	}
	return out
}

func parse(t *testing.T, m *devmap.Map, b []byte, name string) *timeline.Timeline {
	t.Helper()
	tl, err := timeline.Parse(b, name, sim.PointKinds(m))
	if err != nil {
		t.Fatal(err)
	}
	return tl
}

// header reads "# key: value" comment lines at the top of a seeded file.
func header(b []byte) map[string]string {
	h := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "#") {
			break
		}
		if k, v, ok := strings.Cut(strings.TrimSpace(strings.TrimPrefix(line, "#")), ":"); ok {
			h[k] = strings.TrimSpace(v)
		}
	}
	return h
}

// M-19 done-when: lint rejects 3 seeded impossible timelines, each for the
// rule it was seeded to break and for nothing else.
func TestRejectsSeededImpossibleTimelines(t *testing.T) {
	maps := builtins(t)
	files, err := filepath.Glob("testdata/impossible/*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) < 3 {
		t.Fatalf("want at least 3 seeded impossible timelines, have %d", len(files))
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			h := header(b)
			m := maps[h["lint-map"]]
			if m == nil || h["want"] == "" {
				t.Fatalf("header needs '# lint-map: <built-in device>' and '# want: <rule>', got %v", h)
			}
			err = Timeline(m, parse(t, m, b, f), f)
			var le *Error
			if !errors.As(err, &le) {
				t.Fatalf("lint accepted an impossible timeline (err=%v)", err)
			}
			if len(le.Problems) != 1 || le.Problems[0].Rule != h["want"] {
				t.Fatalf("want exactly one %s problem, got:\n%v", h["want"], err)
			}
		})
	}
}

// Every built-in timeline must pass, or the sims would refuse to start.
func TestBuiltinTimelinesAreClean(t *testing.T) {
	for _, set := range [][]sims.Device{ahu.Devices, elevator.Devices} {
		for _, d := range set {
			m, err := devmap.Parse(d.Map, "built-in")
			if err != nil {
				t.Fatal(err)
			}
			if err := Timeline(m, parse(t, m, d.Timeline, m.Device.ID), m.Device.ID); err != nil {
				t.Error(err)
			}
		}
	}
}

// A fan that drops its proof within the grace is a normal spin-down; one
// that holds it past the grace is not.
func TestFanSpinDownGrace(t *testing.T) {
	m := builtins(t)["ahu-1"]
	tl := func(proofLost string) []byte {
		return []byte(`seed: 1
initial: {sat: 13.0, sat_sp: 13.0, fan_cmd: true, fan_status: true, filter_dp: 120.0, freeze_stat: false}
events:
  - {at: 10s, set: {fan_cmd: false}}
  - {at: ` + proofLost + `, set: {fan_status: false}}
`)
	}
	if err := Timeline(m, parse(t, m, tl("18s"), "8s"), "8s spin-down"); err != nil {
		t.Errorf("8 s spin-down is within the 10 s grace, but: %v", err)
	}
	if err := Timeline(m, parse(t, m, tl("25s"), "15s"), "15s spin-down"); err == nil {
		t.Error("15 s of proof with the command off passed lint")
	}
}

// Elevator rules, one good and one bad case each, so a rule that never
// fires (or always fires) is caught.
func TestElevatorRules(t *testing.T) {
	m := builtins(t)["elevator-1"]
	base := map[string]string{
		"car_position": "1", "direction": "0", "door_state": "0", "mode": "0", "fire_recall": "0",
		"fault_code": "0", "run_hours": "1", "starts": "1", "door_cycles": "1", "door_reopens": "1",
		"running": "false", "in_door_zone": "true", "fire_hat_flashing": "false", "alarm_button": "false",
		"gw_ctrl_comm_ok": "true",
	}
	doc := func(set map[string]string) []byte {
		var b strings.Builder
		b.WriteString("seed: 1\ninitial:\n")
		for k, v := range base {
			if s, ok := set[k]; ok {
				v = s
			}
			b.WriteString("  " + k + ": " + v + "\n")
		}
		return []byte(b.String())
	}
	cases := []struct {
		rule string
		bad  map[string]string
		good map[string]string
	}{
		{"running-doors-not-closed", map[string]string{"running": "true", "direction": "1", "door_state": "3"}, map[string]string{"running": "true", "direction": "1"}},
		{"doors-open-outside-door-zone", map[string]string{"door_state": "1", "in_door_zone": "false"}, map[string]string{"door_state": "2"}},
		{"running-without-direction", map[string]string{"running": "true"}, map[string]string{"running": "true", "direction": "2"}},
		{"phase-1-without-recall-landing", map[string]string{"mode": "2"}, map[string]string{"mode": "2", "fire_recall": "1", "fire_hat_flashing": "true"}},
		{"fire-hat-outside-fire-service", map[string]string{"fire_hat_flashing": "true"}, map[string]string{"mode": "3", "fire_hat_flashing": "true"}},
	}
	for _, c := range cases {
		t.Run(c.rule, func(t *testing.T) {
			ps := Check(m, parse(t, m, doc(c.bad), "bad"))
			if len(ps) != 1 || ps[0].Rule != c.rule {
				t.Errorf("bad case: want exactly %s, got %v", c.rule, ps)
			}
			if ps := Check(m, parse(t, m, doc(c.good), "good")); len(ps) != 0 {
				t.Errorf("good case flagged: %v", ps)
			}
		})
	}
}
