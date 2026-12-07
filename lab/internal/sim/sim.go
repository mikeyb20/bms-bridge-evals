// Package sim is a generic scripted Modbus TCP device: it serves the points
// of one device map, with values from a timeline, through
// github.com/simonvetter/modbus. Families (AHU, elevator) are just a map
// plus a default timeline.
//
// Behaviour a real device has that the sim copies:
//   - reads (FC 01-04) of unmapped addresses inside a request return 0,
//     like most controllers with a sparse map (a strict-gap fault comes later)
//   - writes (FC 05/06/15/16) are refused with exception 01 and counted; the
//     bridge must never send one (AC-01, counted independently by faultbox)
//   - a request for another unit id gets exception 0x0B (gateway target
//     failed to respond), what a gateway returns for an absent unit
//   - every value in one request comes from one instant, so a 32-bit value
//     is never torn across a timeline change
package sim

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"sync"
	"time"

	"github.com/simonvetter/modbus"

	"github.com/mikeyb20/bms-bridge-evals/lab/internal/codec"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/devmap"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/timeline"
)

// Clock returns the time elapsed since the timeline started.
type Clock func() time.Duration

// WallClock starts a clock at now.
func WallClock() Clock {
	start := time.Now()
	return func() time.Duration { return time.Since(start) }
}

type cell struct {
	point devmap.Point
	index int // register index within the point (0 for bits)
}

// Sim serves one device.
type Sim struct {
	m     *devmap.Map
	tl    *timeline.Timeline
	clock Clock
	order codec.Order
	unit  uint8

	tables map[string]map[uint16]cell // table -> address -> cell

	mu        sync.Mutex
	stats     Stats
	overrides map[string]timeline.Value // control overlay, wins over the timeline
}

// Stats counts what the sim was asked to do.
type Stats struct {
	ReadsByFC      map[string]int64 `json:"reads_by_fc"`
	WritesRefused  int64            `json:"writes_refused"`
	WrongUnit      int64            `json:"wrong_unit"`
	EncodeFailures int64            `json:"encode_failures"`
}

// New builds a sim. Every timeline value at t=0 must encode, so a timeline
// that can't be served fails here, not halfway through a scenario.
func New(m *devmap.Map, tl *timeline.Timeline, clock Clock) (*Sim, error) {
	s := &Sim{
		m: m, tl: tl, clock: clock,
		order:     codec.OrderOf(m.Device.Encoding),
		unit:      m.Device.Unit(),
		tables:    map[string]map[uint16]cell{},
		stats:     Stats{ReadsByFC: map[string]int64{}},
		overrides: map[string]timeline.Value{},
	}
	for _, p := range m.Points {
		t := s.tables[p.Source.Table]
		if t == nil {
			t = map[uint16]cell{}
			s.tables[p.Source.Table] = t
		}
		n := p.Regs()
		if n == 0 {
			n = 1
		}
		for i := 0; i < n; i++ {
			t[uint16(p.Source.Address+i)] = cell{point: p, index: i}
		}
	}
	for id, v := range tl.At(0) {
		p := s.point(id)
		if v.IsNum {
			if _, err := codec.Encode(p, s.order, v.Num); err != nil {
				return nil, fmt.Errorf("timeline initial: %w", err)
			}
		}
	}
	return s, nil
}

// PointKinds lists the map's points as numeric (true) or bool (false), the
// input timeline.Parse needs.
func PointKinds(m *devmap.Map) map[string]bool {
	out := map[string]bool{}
	for _, p := range m.Points {
		out[p.ID] = !p.IsBool()
	}
	return out
}

func (s *Sim) point(id string) devmap.Point {
	for _, p := range s.m.Points {
		if p.ID == id {
			return p
		}
	}
	return devmap.Point{}
}

func (s *Sim) count(fc string) {
	s.mu.Lock()
	s.stats.ReadsByFC[fc]++
	s.mu.Unlock()
}

func (s *Sim) refuse(isWrite bool, unit uint8) error {
	if unit != s.unit {
		s.mu.Lock()
		s.stats.WrongUnit++
		s.mu.Unlock()
		return modbus.ErrGWTargetFailedToRespond
	}
	if isWrite {
		s.mu.Lock()
		s.stats.WritesRefused++
		s.mu.Unlock()
		return modbus.ErrIllegalFunction
	}
	return nil
}

func (s *Sim) bits(table string, addr, qty uint16) []bool {
	vals := s.values(s.clock())
	out := make([]bool, qty)
	for i := range out {
		c, ok := s.tables[table][addr+uint16(i)]
		if !ok {
			continue
		}
		out[i] = codec.EncodeBool(c.point, vals[c.point.ID].Bool)
	}
	return out
}

func (s *Sim) regs(table string, addr, qty uint16) []uint16 {
	vals := s.values(s.clock())
	out := make([]uint16, qty)
	cache := map[string][]uint16{}
	for i := range out {
		c, ok := s.tables[table][addr+uint16(i)]
		if !ok {
			continue
		}
		r, ok := cache[c.point.ID]
		if !ok {
			var err error
			r, err = codec.Encode(c.point, s.order, vals[c.point.ID].Num)
			if err != nil {
				// A value the type can't hold mid-run: serve 0 and count it
				// so the harness can fail the scenario as a sim bug.
				s.mu.Lock()
				s.stats.EncodeFailures++
				s.mu.Unlock()
				r = make([]uint16, c.point.Regs())
			}
			cache[c.point.ID] = r
		}
		out[i] = r[c.index]
	}
	return out
}

// HandleCoils implements modbus.RequestHandler (FC 01, 05, 15).
func (s *Sim) HandleCoils(req *modbus.CoilsRequest) ([]bool, error) {
	if err := s.refuse(req.IsWrite, req.UnitId); err != nil {
		return nil, err
	}
	s.count("01")
	return s.bits("coil", req.Addr, req.Quantity), nil
}

// HandleDiscreteInputs implements modbus.RequestHandler (FC 02).
func (s *Sim) HandleDiscreteInputs(req *modbus.DiscreteInputsRequest) ([]bool, error) {
	if err := s.refuse(false, req.UnitId); err != nil {
		return nil, err
	}
	s.count("02")
	return s.bits("discrete", req.Addr, req.Quantity), nil
}

// HandleHoldingRegisters implements modbus.RequestHandler (FC 03, 06, 16).
func (s *Sim) HandleHoldingRegisters(req *modbus.HoldingRegistersRequest) ([]uint16, error) {
	if err := s.refuse(req.IsWrite, req.UnitId); err != nil {
		return nil, err
	}
	s.count("03")
	return s.regs("holding", req.Addr, req.Quantity), nil
}

// HandleInputRegisters implements modbus.RequestHandler (FC 04).
func (s *Sim) HandleInputRegisters(req *modbus.InputRegistersRequest) ([]uint16, error) {
	if err := s.refuse(false, req.UnitId); err != nil {
		return nil, err
	}
	s.count("04")
	return s.regs("input", req.Addr, req.Quantity), nil
}

// values is the timeline at d with the control overlay applied.
func (s *Sim) values(d time.Duration) map[string]timeline.Value {
	vals := s.tl.At(d)
	s.mu.Lock()
	for id, v := range s.overrides {
		vals[id] = v
	}
	s.mu.Unlock()
	return vals
}

// Override sets point values from now on, on top of the timeline, until
// cleared. This is how a scenario drives the device at a moment it
// chooses ("fire service starts now") instead of at a timeline offset that
// races the stack's start-up. All values are checked first; on any error
// nothing changes.
func (s *Sim) Override(set map[string]any) error {
	vals := map[string]timeline.Value{}
	for id, raw := range set {
		p := s.point(id)
		if p.ID == "" {
			return fmt.Errorf("unknown point %q", id)
		}
		v, err := timeline.ToValue(raw, !p.IsBool())
		if err != nil {
			return fmt.Errorf("point %q: %w", id, err)
		}
		if v.IsNum {
			if _, err := codec.Encode(p, s.order, v.Num); err != nil {
				return err
			}
		}
		vals[id] = v
	}
	s.mu.Lock()
	for id, v := range vals {
		s.overrides[id] = v
	}
	s.mu.Unlock()
	return nil
}

// ClearOverrides returns every point to its timeline value.
func (s *Sim) ClearOverrides() {
	s.mu.Lock()
	s.overrides = map[string]timeline.Value{}
	s.mu.Unlock()
}

// Serve starts the Modbus TCP listener on addr (e.g. ":502").
func (s *Sim) Serve(addr string) (*modbus.ModbusServer, error) {
	srv, err := modbus.NewServer(&modbus.ServerConfiguration{
		URL:        "tcp://" + addr,
		Timeout:    120 * time.Second,
		MaxClients: 16,
	}, s)
	if err != nil {
		return nil, err
	}
	return srv, srv.Start()
}

// Snapshot is what GET /timeline returns: the scripted engineering values
// right now. NaN is sent as the string "NaN" (JSON has no NaN).
type Snapshot struct {
	ElapsedMS int64          `json:"elapsed_ms"`
	Tick      int64          `json:"tick"`
	Seed      int64          `json:"seed"`
	Values    map[string]any `json:"values"`
}

// Now returns the current snapshot.
func (s *Sim) Now() Snapshot {
	d := s.clock()
	out := Snapshot{ElapsedMS: d.Milliseconds(), Tick: s.tl.TickAt(d), Seed: s.tl.Seed(), Values: map[string]any{}}
	for id, v := range s.values(d) {
		if v.IsNum && math.IsNaN(v.Num) {
			out.Values[id] = "NaN"
			continue
		}
		out.Values[id] = v.Any()
	}
	return out
}

// Map returns the published map with endpoint.address set to advertise
// (the address the bridge should use, normally faultbox:<port>).
func (s *Sim) Map(advertise string) devmap.Map {
	m := *s.m
	if advertise != "" {
		m.Device.Endpoint.Address = advertise
	}
	return m
}

// Handler serves GET /healthz, /map, /timeline and /stats.
func (s *Sim) Handler(component, version, advertise string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]string{"component": component, "status": "ok", "version": version})
	})
	mux.HandleFunc("GET /map", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, s.Map(advertise))
	})
	mux.HandleFunc("GET /timeline", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, s.Now())
	})
	// Device-layer control (eval-side only; the bridge never calls it).
	// Body: {"values": {"mode": 2, "fire_recall": 1}}
	mux.HandleFunc("POST /control/set", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Values map[string]any `json:"values"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&req); err != nil || len(req.Values) == 0 {
			http.Error(w, "want {\"values\": {point: value}}", http.StatusBadRequest)
			return
		}
		if err := s.Override(req.Values); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, s.Now())
	})
	mux.HandleFunc("DELETE /control/set", func(w http.ResponseWriter, _ *http.Request) {
		s.ClearOverrides()
		writeJSON(w, s.Now())
	})
	mux.HandleFunc("GET /stats", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		st := Stats{ReadsByFC: map[string]int64{}, WritesRefused: s.stats.WritesRefused, WrongUnit: s.stats.WrongUnit, EncodeFailures: s.stats.EncodeFailures}
		for k, v := range s.stats.ReadsByFC {
			st.ReadsByFC[k] = v
		}
		s.mu.Unlock()
		writeJSON(w, st)
	})
	return mux
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}
