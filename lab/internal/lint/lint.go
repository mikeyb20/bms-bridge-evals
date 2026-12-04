// Package lint is scenario-lint (design/13 rev 4.2): it rejects a timeline
// that makes a device do something no real one can, before any run.
//
// Why: v1 sims play scripted timelines, not a physics or state-machine
// model. A script can say "running with the doors open". If an eval ran
// that, the bridge would be judged on a situation that never happens, and
// a pass or fail would mean nothing. Linting gives the same guarantee as a
// full elevator state machine at a fraction of the code.
//
// Rules work on state labels from the map (door_state "open", mode
// "fire_phase_1"), so they read like the field rule they encode. A rule
// only applies when the map has every point it names.
package lint

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mikeyb20/bms-bridge-evals/lab/internal/devmap"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/timeline"
)

// Problem is one impossible stretch of a timeline.
type Problem struct {
	Rule   string        `json:"rule"`
	Device string        `json:"device"`
	At     time.Duration `json:"at"`
	For    time.Duration `json:"for"` // -1 = to the end of the script
	Detail string        `json:"detail"`
}

func (p Problem) String() string {
	span := "until the end"
	if p.For >= 0 {
		span = "for " + p.For.String()
	}
	return fmt.Sprintf("%s: %s at %s %s: %s", p.Device, p.Rule, p.At, span, p.Detail)
}

// state is one instant's values: labels for enum points, "true"/"false"
// for bools, the number as text otherwise.
type state map[string]string

// Rule is one impossibility.
type Rule struct {
	ID     string
	Family string
	Points []string
	// Grace is how long the state may last before it counts (a fan takes
	// seconds to spin down after its command drops).
	Grace time.Duration
	Bad   func(s state) (bool, string)
	Why   string
}

func in(v string, set ...string) bool {
	for _, x := range set {
		if v == x {
			return true
		}
	}
	return false
}

// Rules are the v1 rules.
var Rules = []Rule{
	{
		ID: "running-doors-not-closed", Family: "elevator", Points: []string{"running", "door_state"},
		Why: "a car cannot run with its doors not closed: the door lock circuit is in the safety chain",
		Bad: func(s state) (bool, string) {
			return s["running"] == "true" && s["door_state"] != "closed", "running=true, door_state=" + s["door_state"]
		},
	},
	{
		ID: "doors-open-outside-door-zone", Family: "elevator", Points: []string{"door_state", "in_door_zone"},
		Why: "car doors only open inside the door (unlocking) zone at a landing",
		Bad: func(s state) (bool, string) {
			return in(s["door_state"], "opening", "open", "closing") && s["in_door_zone"] == "false", "door_state=" + s["door_state"] + ", in_door_zone=false"
		},
	},
	{
		ID: "running-without-direction", Family: "elevator", Points: []string{"running", "direction"},
		Why: "a running car is travelling up or down",
		Bad: func(s state) (bool, string) {
			return s["running"] == "true" && s["direction"] == "idle", "running=true, direction=idle"
		},
	},
	{
		ID: "phase-1-without-recall-landing", Family: "elevator", Points: []string{"mode", "fire_recall"},
		Why: "Phase I recall always goes to a designated or alternate landing",
		Bad: func(s state) (bool, string) {
			return s["mode"] == "fire_phase_1" && s["fire_recall"] == "none", "mode=fire_phase_1, fire_recall=none"
		},
	},
	{
		ID: "fire-hat-outside-fire-service", Family: "elevator", Points: []string{"fire_hat_flashing", "mode"},
		Why: "the flashing fire hat is a fire service indication; outside fire service it is dark",
		Bad: func(s state) (bool, string) {
			return s["fire_hat_flashing"] == "true" && !in(s["mode"], "fire_phase_1", "fire_phase_2"), "fire_hat_flashing=true, mode=" + s["mode"]
		},
	},
	{
		ID: "fan-proven-with-command-off", Family: "ahu", Points: []string{"fan_status", "fan_cmd"}, Grace: 10 * time.Second,
		Why: "with no hand/auto flag in the map, a fan only runs when commanded; status may lag the command while it spins down",
		Bad: func(s state) (bool, string) {
			return s["fan_status"] == "true" && s["fan_cmd"] == "false", "fan_status=true, fan_cmd=false"
		},
	},
}

func label(p devmap.Point, v timeline.Value) string {
	if !v.IsNum {
		return strconv.FormatBool(v.Bool)
	}
	if l, ok := p.States[strconv.FormatFloat(v.Num, 'f', -1, 64)]; ok {
		return l
	}
	return strconv.FormatFloat(v.Num, 'f', -1, 64)
}

// Check lints one device's timeline.
func Check(m *devmap.Map, tl *timeline.Timeline) []Problem {
	times := tl.ChangeTimes()
	states := make([]state, len(times))
	for i, at := range times {
		vals := tl.At(at)
		s := state{}
		for _, p := range m.Points {
			s[p.ID] = label(p, vals[p.ID])
		}
		states[i] = s
	}
	var out []Problem
	for _, r := range Rules {
		if r.Family != m.Device.Family || !hasAll(m, r.Points) {
			continue
		}
		// Walk the change points; a violation is one stretch of consecutive
		// bad states, reported if it lasts longer than the grace.
		for i := 0; i < len(times); {
			bad, detail := r.Bad(states[i])
			if !bad {
				i++
				continue
			}
			j := i
			for j+1 < len(times) {
				if b, _ := r.Bad(states[j+1]); !b {
					break
				}
				j++
			}
			dur := time.Duration(-1)
			if j+1 < len(times) {
				dur = times[j+1] - times[i]
			}
			if dur < 0 || dur > r.Grace {
				out = append(out, Problem{Rule: r.ID, Device: m.Device.ID, At: times[i], For: dur, Detail: detail + " (" + r.Why + ")"})
			}
			i = j + 1
		}
	}
	sort.SliceStable(out, func(a, b int) bool { return out[a].At < out[b].At })
	return out
}

func hasAll(m *devmap.Map, ids []string) bool {
	for _, id := range ids {
		if m.PointByID(id) == nil {
			return false
		}
	}
	return true
}

// Error is a timeline that failed lint; a sim refuses to start on one.
type Error struct {
	Name     string
	Problems []Problem
}

func (e *Error) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: scenario-lint: %d impossible state(s):", e.Name, len(e.Problems))
	for _, p := range e.Problems {
		b.WriteString("\n  " + p.String())
	}
	return b.String()
}

// Timeline lints tl and returns an *Error naming name if it fails.
func Timeline(m *devmap.Map, tl *timeline.Timeline, name string) error {
	if ps := Check(m, tl); len(ps) > 0 {
		return &Error{Name: name, Problems: ps}
	}
	return nil
}
