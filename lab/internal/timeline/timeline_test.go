package timeline

import (
	"strings"
	"testing"
	"time"
)

var pts = map[string]bool{"sat": true, "freeze_stat": false}

const tl = `
seed: 7
initial: {sat: 13.0, freeze_stat: false}
noise: {sat: 0.5}
events:
  - at: 30s
    set: {freeze_stat: true}
  - at: 10s
    set: {sat: 20}
`

func TestPlayback(t *testing.T) {
	x, err := Parse([]byte(tl), "t", pts)
	if err != nil {
		t.Fatal(err)
	}
	v0 := x.At(0)
	if v0["freeze_stat"].Bool || v0["sat"].Num < 12.5 || v0["sat"].Num > 13.5 {
		t.Errorf("t=0: %+v", v0)
	}
	v := x.At(10 * time.Second)
	if v["sat"].Num < 19.5 || v["sat"].Num > 20.5 || v["freeze_stat"].Bool {
		t.Errorf("t=10s (events out of file order must still apply in time order): %+v", v)
	}
	if !x.At(30 * time.Second)["freeze_stat"].Bool {
		t.Error("t=30s: freeze_stat must be tripped")
	}
}

func TestDeterministic(t *testing.T) {
	a, _ := Parse([]byte(tl), "a", pts)
	b, _ := Parse([]byte(tl), "b", pts)
	for _, d := range []time.Duration{0, 1500 * time.Millisecond, time.Hour} {
		// read b twice and in reverse to show order/frequency doesn't matter
		_ = b.At(d + time.Minute)
		if a.At(d)["sat"] != b.At(d)["sat"] {
			t.Errorf("at %s: not deterministic", d)
		}
	}
	// same tick, same value; noise actually varies across ticks
	if a.At(100 * time.Millisecond)["sat"] != a.At(900 * time.Millisecond)["sat"] {
		t.Error("values within one tick must match")
	}
	seen := map[float64]bool{}
	for i := 0; i < 20; i++ {
		seen[a.At(time.Duration(i) * time.Second)["sat"].Num] = true
	}
	if len(seen) < 10 {
		t.Errorf("noise looks stuck: %d distinct values in 20 ticks", len(seen))
	}
	other := strings.Replace(tl, "seed: 7", "seed: 8", 1)
	c, _ := Parse([]byte(other), "c", pts)
	if c.At(0)["sat"] == a.At(0)["sat"] {
		t.Error("different seed should give different noise")
	}
}

func TestRejects(t *testing.T) {
	bad := map[string]string{
		"unknown point":   "initial: {sat: 1, freeze_stat: false, bogus: 1}",
		"missing initial": "initial: {sat: 1}",
		"bool as number":  "initial: {sat: 1, freeze_stat: 3}",
		"number as bool":  "initial: {sat: true, freeze_stat: false}",
		"noise on bool":   "initial: {sat: 1, freeze_stat: false}\nnoise: {freeze_stat: 1}",
		"bad duration":    "initial: {sat: 1, freeze_stat: false}\nevents: [{at: soon, set: {sat: 2}}]",
		"unknown field":   "initial: {sat: 1, freeze_stat: false}\nspeed: 2",
		"empty set":       "initial: {sat: 1, freeze_stat: false}\nevents: [{at: 1s, set: {}}]",
	}
	for name, src := range bad {
		if _, err := Parse([]byte(src), name, pts); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestCounterCountsPerTickFromScriptedBaseAndWraps(t *testing.T) {
	x, err := Parse([]byte(`
seed: 1
initial: {sat: 65534, freeze_stat: false}
counters: {sat: {step: 1, wrap: 65536}}
events:
  - at: 5s
    set: {sat: 100}
`), "t", pts)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		at   time.Duration
		want float64
	}{{0, 65534}, {1 * time.Second, 65535}, {2 * time.Second, 0}, {5 * time.Second, 105}} {
		if got := x.At(c.at)["sat"].Num; got != c.want {
			t.Errorf("t=%s: %v, want %v", c.at, got, c.want)
		}
	}
	for _, bad := range []string{
		"counters: {freeze_stat: {step: 1}}",
		"counters: {sat: {step: 0}}",
		"counters: {sat: {step: 1}}\nnoise: {sat: 1}",
	} {
		if _, err := Parse([]byte("seed: 1\ninitial: {sat: 1, freeze_stat: false}\n"+bad), "t", pts); err == nil {
			t.Errorf("want error for %q", bad)
		}
	}
}
