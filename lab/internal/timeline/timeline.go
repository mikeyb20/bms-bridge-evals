// Package timeline is the script a sim plays: engineering values per point
// over time, plus optional seeded noise.
//
// Determinism rule (design/13 R16): the value of a point at time t is a pure
// function of (timeline file, seed, t). It does not depend on how often or in
// what order anyone reads it, so a failure replays exactly from its seed.
//
// Example:
//
//	seed: 42
//	tick: 1s            # noise changes once per tick (default 1s)
//	initial:
//	  sat: 13.0
//	  freeze_stat: false
//	noise:              # +/- amplitude in engineering units, analog points only
//	  sat: 0.2
//	counters:           # numeric points that count up once per tick
//	  ctrl_heartbeat: {step: 1, wrap: 65536}
//	events:
//	  - at: 30s
//	    set: {freeze_stat: true}
package timeline

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"math"
	"os"
	"sort"
	"time"

	"go.yaml.in/yaml/v3"
)

// File is the on-disk timeline.
type File struct {
	Seed     int64              `yaml:"seed" json:"seed"`
	Tick     Duration           `yaml:"tick,omitempty" json:"tick,omitempty"`
	Initial  map[string]any     `yaml:"initial" json:"initial"`
	Noise    map[string]float64 `yaml:"noise,omitempty" json:"noise,omitempty"`
	Counters map[string]Counter `yaml:"counters,omitempty" json:"counters,omitempty"`
	Events   []Event            `yaml:"events,omitempty" json:"events,omitempty"`
}

// Counter makes a numeric point count: value = (base + step*tick) mod wrap,
// where base is the point's scripted value (initial or last event). It
// models a controller heartbeat register (design/15 S3, link_health kind
// counter). wrap 0 means no wrap.
type Counter struct {
	Step float64 `yaml:"step" json:"step"`
	Wrap float64 `yaml:"wrap,omitempty" json:"wrap,omitempty"`
}

// Event sets one or more points at a time offset from sim start.
type Event struct {
	At  Duration       `yaml:"at" json:"at"`
	Set map[string]any `yaml:"set" json:"set"`
}

// Duration parses Go duration strings ("30s", "1m30s") from YAML.
type Duration struct{ time.Duration }

func (d *Duration) UnmarshalYAML(n *yaml.Node) error {
	var s string
	if err := n.Decode(&s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("line %d: %w", n.Line, err)
	}
	if v < 0 {
		return fmt.Errorf("line %d: negative duration %s", n.Line, s)
	}
	d.Duration = v
	return nil
}

func (d Duration) MarshalJSON() ([]byte, error) { return []byte(`"` + d.String() + `"`), nil }

// Value is a point's scripted value: a bool or a float64.
type Value struct {
	Bool  bool
	Num   float64
	IsNum bool
}

func (v Value) Any() any {
	if v.IsNum {
		return v.Num
	}
	return v.Bool
}

// Timeline is a parsed, checked timeline ready to play.
type Timeline struct {
	f      File
	kinds  map[string]bool // true = numeric
	events []Event         // sorted by At, stable
}

// Load reads and checks a timeline file. points maps every point id the sim
// serves to whether it is numeric (true) or bool (false).
func Load(path string, points map[string]bool) (*Timeline, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(b, path, points)
}

// Parse decodes and checks a timeline. Every served point must have an
// initial value; every referenced point must exist; types must match.
func Parse(b []byte, name string, points map[string]bool) (*Timeline, error) {
	var f File
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if f.Tick.Duration == 0 {
		f.Tick.Duration = time.Second
	}
	check := func(where string, set map[string]any) error {
		for id, v := range set {
			numeric, ok := points[id]
			if !ok {
				return fmt.Errorf("%s: %s: unknown point %q", name, where, id)
			}
			if _, err := toValue(v, numeric); err != nil {
				return fmt.Errorf("%s: %s: point %q: %w", name, where, id, err)
			}
		}
		return nil
	}
	if err := check("initial", f.Initial); err != nil {
		return nil, err
	}
	for id := range points {
		if _, ok := f.Initial[id]; !ok {
			return nil, fmt.Errorf("%s: initial: point %q has no initial value", name, id)
		}
	}
	for id, a := range f.Noise {
		numeric, ok := points[id]
		if !ok || !numeric {
			return nil, fmt.Errorf("%s: noise: %q is not a numeric point", name, id)
		}
		if a < 0 || math.IsNaN(a) {
			return nil, fmt.Errorf("%s: noise: %q amplitude must be >= 0", name, id)
		}
	}
	for id, c := range f.Counters {
		numeric, ok := points[id]
		if !ok || !numeric {
			return nil, fmt.Errorf("%s: counters: %q is not a numeric point", name, id)
		}
		if c.Step <= 0 || c.Wrap < 0 || math.IsNaN(c.Step) || math.IsNaN(c.Wrap) {
			return nil, fmt.Errorf("%s: counters: %q needs step > 0 and wrap >= 0", name, id)
		}
		if _, noisy := f.Noise[id]; noisy {
			return nil, fmt.Errorf("%s: counters: %q can't also have noise", name, id)
		}
	}
	for i, e := range f.Events {
		if len(e.Set) == 0 {
			return nil, fmt.Errorf("%s: events[%d]: empty set", name, i)
		}
		if err := check(fmt.Sprintf("events[%d] (at %s)", i, e.At), e.Set); err != nil {
			return nil, err
		}
	}
	evs := append([]Event(nil), f.Events...)
	sort.SliceStable(evs, func(i, j int) bool { return evs[i].At.Duration < evs[j].At.Duration })
	return &Timeline{f: f, kinds: points, events: evs}, nil
}

// ChangeTimes returns 0 and every distinct event time, sorted: the moments
// the scripted (noise-free) state can change.
func (t *Timeline) ChangeTimes() []time.Duration {
	out := []time.Duration{0}
	for _, e := range t.events {
		if e.At.Duration != out[len(out)-1] {
			out = append(out, e.At.Duration)
		}
	}
	return out
}

// Seed returns the timeline's seed.
func (t *Timeline) Seed() int64 { return t.f.Seed }

// Tick returns the noise tick.
func (t *Timeline) Tick() time.Duration { return t.f.Tick.Duration }

// TickAt returns the tick index for elapsed time d. Two reads in the same
// tick see identical values.
func (t *Timeline) TickAt(d time.Duration) int64 { return int64(d / t.f.Tick.Duration) }

// At returns every point's value after d has elapsed since sim start.
func (t *Timeline) At(d time.Duration) map[string]Value {
	out := make(map[string]Value, len(t.kinds))
	for id, v := range t.f.Initial {
		out[id], _ = toValue(v, t.kinds[id])
	}
	for _, e := range t.events {
		if e.At.Duration > d {
			break
		}
		for id, v := range e.Set {
			out[id], _ = toValue(v, t.kinds[id])
		}
	}
	tick := t.TickAt(d)
	for id, c := range t.f.Counters {
		v := out[id]
		v.Num += c.Step * float64(tick)
		if c.Wrap > 0 {
			v.Num = math.Mod(v.Num, c.Wrap)
		}
		out[id] = v
	}
	for id, amp := range t.f.Noise {
		v := out[id]
		if amp == 0 || math.IsNaN(v.Num) {
			continue
		}
		v.Num += amp * (2*unit(t.f.Seed, id, tick) - 1)
		out[id] = v
	}
	return out
}

// unit returns a deterministic number in [0,1) from (seed, point, tick).
func unit(seed int64, id string, tick int64) float64 {
	h := fnv.New64a()
	var b [16]byte
	binary.LittleEndian.PutUint64(b[:8], uint64(seed))
	binary.LittleEndian.PutUint64(b[8:], uint64(tick))
	h.Write(b[:])
	h.Write([]byte(id))
	return float64(h.Sum64()>>11) / float64(1<<53)
}

func toValue(v any, numeric bool) (Value, error) {
	if numeric {
		switch x := v.(type) {
		case int:
			return Value{Num: float64(x), IsNum: true}, nil
		case int64:
			return Value{Num: float64(x), IsNum: true}, nil
		case float64:
			return Value{Num: x, IsNum: true}, nil
		case string:
			if x == "NaN" || x == "nan" {
				return Value{Num: math.NaN(), IsNum: true}, nil
			}
		}
		return Value{}, fmt.Errorf("want a number, got %T %v", v, v)
	}
	b, ok := v.(bool)
	if !ok {
		return Value{}, fmt.Errorf("want true/false, got %T %v", v, v)
	}
	return Value{Bool: b}, nil
}

// ToValue converts a JSON/YAML scalar to a Value of the given kind
// (numeric or bool). Used by the sim's control overlay.
func ToValue(v any, numeric bool) (Value, error) { return toValue(v, numeric) }
