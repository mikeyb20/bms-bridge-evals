package sim

import (
	"fmt"
	"time"

	"github.com/mikeyb20/bms-bridge-evals/lab/internal/codec"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/timeline"
)

// Faults are the device-layer faults (design/09) a sim can play. They sit
// on top of the timeline and the control overlay, are set and cleared by
// faultctl (never by the bridge), and are visible in GET /stats so a
// scenario can prove the fault was really on.
//
// What each one does on the wire:
//   - WordOrder: 32-bit values are served in this order instead of the
//     map's. The published /map does not change: the point is that the
//     bridge's map is now wrong, as after a firmware update or gateway swap.
//   - Chatter: one bool point flips every Period, starting with a flip at
//     the moment it is applied. Models a chattering contact.
//   - Downstream: the gateway still answers, but the controller behind it
//     is gone (design/15 S3). Every value freezes at the moment of the
//     fault. With "link_health_bit" the map's link_health bit also reads
//     false; with "counter_frozen" the heartbeat counter just stops, which
//     the freeze already does.
//   - Silent: this unit stops answering; a gateway in front of it returns
//     exception 0x0B for it (gateway target failed to respond) while other
//     units on the same endpoint keep answering (design/15 S2).
type Faults struct {
	WordOrder  string   `json:"word_order,omitempty"`
	Chatter    *Chatter `json:"chatter,omitempty"`
	Downstream string   `json:"downstream,omitempty"`
	Silent     bool     `json:"silent,omitempty"`
}

// Chatter flips Point every Period.
type Chatter struct {
	Point  string `json:"point"`
	Period string `json:"period"`
}

// Downstream modes.
const (
	DownLinkHealthBit = "link_health_bit"
	DownCounterFrozen = "counter_frozen"
)

type faultState struct {
	f            Faults
	order        *codec.Order
	chatterPer   time.Duration
	chatterStart time.Duration
	frozen       map[string]timeline.Value
}

// SetFaults replaces the sim's active faults. Everything is checked first;
// on error nothing changes. An empty Faults clears them all.
func (s *Sim) SetFaults(f Faults) error {
	st := faultState{f: f}
	if f.WordOrder != "" {
		o, err := codec.ParseOrder(f.WordOrder)
		if err != nil {
			return err
		}
		st.order = &o
	}
	now := s.clock()
	if c := f.Chatter; c != nil {
		p := s.point(c.Point)
		if p.ID == "" || !p.IsBool() {
			return fmt.Errorf("chatter: %q is not a bool point of %s", c.Point, s.m.Device.ID)
		}
		d, err := time.ParseDuration(c.Period)
		if err != nil || d < 50*time.Millisecond {
			return fmt.Errorf("chatter: period %q: want a duration >= 50ms", c.Period)
		}
		st.chatterPer, st.chatterStart = d, now
	}
	switch f.Downstream {
	case "":
	case DownLinkHealthBit, DownCounterFrozen:
		lh := s.m.LinkHealth
		if lh == nil {
			return fmt.Errorf("downstream: %s has no link_health point", s.m.Device.ID)
		}
		want := map[string]string{DownLinkHealthBit: "bit", DownCounterFrozen: "counter"}[f.Downstream]
		if lh.Kind != want {
			return fmt.Errorf("downstream: %s needs link_health kind %s, %s has %s", f.Downstream, want, s.m.Device.ID, lh.Kind)
		}
		st.frozen = s.values(now)
		if f.Downstream == DownLinkHealthBit {
			st.frozen[lh.Point] = timeline.Value{Bool: false}
		}
	default:
		return fmt.Errorf("downstream: %q is not %s|%s", f.Downstream, DownLinkHealthBit, DownCounterFrozen)
	}
	s.mu.Lock()
	s.faults = st
	s.stats.Faults = f
	s.mu.Unlock()
	return nil
}

// faulted applies active faults to vals (the timeline plus overlay at d).
func (s *Sim) faulted(vals map[string]timeline.Value, d time.Duration) map[string]timeline.Value {
	s.mu.Lock()
	st := s.faults
	s.mu.Unlock()
	if st.frozen != nil {
		out := make(map[string]timeline.Value, len(st.frozen))
		for k, v := range st.frozen {
			out[k] = v
		}
		return out
	}
	if st.chatterPer > 0 {
		id := st.f.Chatter.Point
		v := vals[id]
		if ((d-st.chatterStart)/st.chatterPer)%2 == 0 {
			v.Bool = !v.Bool
		}
		vals[id] = v
	}
	return vals
}

// wireOrder is the order 32-bit values go out in right now.
func (s *Sim) wireOrder() codec.Order {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.faults.order != nil {
		return *s.faults.order
	}
	return s.order
}

func (s *Sim) silent() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.faults.f.Silent
}
