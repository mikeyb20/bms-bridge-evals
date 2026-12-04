package devmap

import (
	"strings"
	"testing"

	"github.com/mikeyb20/bms-bridge-evals/lab/sims/ahu"
)

func TestAHUMapLoads(t *testing.T) {
	m, err := Parse(ahu.Map, "ahu")
	if err != nil {
		t.Fatal(err)
	}
	if m.Device.Unit() != 2 || len(m.Points) != 6 {
		t.Errorf("unit %d, %d points", m.Device.Unit(), len(m.Points))
	}
}

func TestCheckRejects(t *testing.T) {
	base := string(ahu.Map)
	cases := map[string][2]string{
		"overlap":       {"{table: input, address: 110, type: int16}", "{table: input, address: 101, type: int16}"},
		"bool in regs":  {"{table: coil, address: 0, type: bool}", "{table: holding, address: 0, type: bool}"},
		"float in coil": {"{table: discrete, address: 0, type: bool}", "{table: discrete, address: 0, type: float32}"},
		"bad table":     {"{table: coil,", "{table: coils,"},
		"zero scale":    {"scale: 0.1", "scale: 0"},
		"unknown field": {"invert: true", "inverted: true"},
	}
	for name, c := range cases {
		src := strings.Replace(base, c[0], c[1], 1)
		if src == base {
			t.Fatalf("%s: replacement didn't apply", name)
		}
		if _, err := Parse([]byte(src), name); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestLinkHealthMustNameAPointOfTheRightKind(t *testing.T) {
	base := string(ahu.Map)
	for _, c := range []struct{ lh, want string }{
		{"link_health: {point: nope, kind: bit}", "unknown point"},
		{"link_health: {point: sat, kind: bit}", "needs a bool point"},
		{"link_health: {point: freeze_stat, kind: counter, timeout: 30s}", "needs a register point"},
		{"link_health: {point: sat, kind: counter}", "needs timeout"},
		{"link_health: {point: sat, kind: watchdog}", "not bit|counter"},
	} {
		_, err := Parse([]byte(strings.Replace(base, "points:", c.lh+"\npoints:", 1)), "m")
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want %q", c.lh, err, c.want)
		}
	}
	if _, err := Parse([]byte(strings.Replace(base, "points:", "link_health: {point: freeze_stat, kind: bit}\npoints:", 1)), "m"); err != nil {
		t.Errorf("valid link_health rejected: %v", err)
	}
}
