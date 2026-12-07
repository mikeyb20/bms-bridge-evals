package sim

import (
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/simonvetter/modbus"

	"github.com/mikeyb20/bms-bridge-evals/lab/internal/devmap"
)

// Gateway is one Modbus TCP endpoint in front of one or more devices, each
// on its own unit id: an elevator group gateway with several cars behind
// it, or (with one device) a controller that speaks Modbus TCP directly.
// A request for a unit nobody serves gets exception 0x0B, as from a real
// gateway. Gateway-tier faults (one unit silent while the rest answer,
// design/15 S2) are device faults on the unit's Sim.
type Gateway struct {
	byUnit map[uint8]*Sim
	order  []*Sim // in the order given, for listings
}

// NewGateway puts sims behind one endpoint. Unit ids and device ids must be
// unique, and every device must name the same endpoint id, because that id
// is what the bridge rolls comm loss up to (S2).
func NewGateway(sims ...*Sim) (*Gateway, error) {
	if len(sims) == 0 {
		return nil, fmt.Errorf("gateway: no devices")
	}
	g := &Gateway{byUnit: map[uint8]*Sim{}, order: sims}
	ids := map[string]bool{}
	ep := sims[0].m.Device.Endpoint.ID
	for _, s := range sims {
		d := s.m.Device
		if _, dup := g.byUnit[s.unit]; dup {
			return nil, fmt.Errorf("gateway: unit %d used twice", s.unit)
		}
		if ids[d.ID] {
			return nil, fmt.Errorf("gateway: device %q used twice", d.ID)
		}
		if len(sims) > 1 && d.Endpoint.ID != ep {
			return nil, fmt.Errorf("gateway: %s has endpoint id %q, %s has %q; devices behind one gateway share it", d.ID, d.Endpoint.ID, sims[0].m.Device.ID, ep)
		}
		ids[d.ID] = true
		g.byUnit[s.unit] = s
	}
	return g, nil
}

// Device returns the sim for device id, or nil.
func (g *Gateway) Device(id string) *Sim {
	for _, s := range g.order {
		if s.m.Device.ID == id {
			return s
		}
	}
	return nil
}

func (g *Gateway) unit(u uint8) (*Sim, error) {
	if s, ok := g.byUnit[u]; ok {
		return s, nil
	}
	// Count the miss on the first device so it shows in /stats.
	s := g.order[0]
	s.mu.Lock()
	s.stats.WrongUnit++
	s.mu.Unlock()
	return nil, modbus.ErrGWTargetFailedToRespond
}

func (g *Gateway) HandleCoils(req *modbus.CoilsRequest) ([]bool, error) {
	s, err := g.unit(req.UnitId)
	if err != nil {
		return nil, err
	}
	return s.HandleCoils(req)
}

func (g *Gateway) HandleDiscreteInputs(req *modbus.DiscreteInputsRequest) ([]bool, error) {
	s, err := g.unit(req.UnitId)
	if err != nil {
		return nil, err
	}
	return s.HandleDiscreteInputs(req)
}

func (g *Gateway) HandleHoldingRegisters(req *modbus.HoldingRegistersRequest) ([]uint16, error) {
	s, err := g.unit(req.UnitId)
	if err != nil {
		return nil, err
	}
	return s.HandleHoldingRegisters(req)
}

func (g *Gateway) HandleInputRegisters(req *modbus.InputRegistersRequest) ([]uint16, error) {
	s, err := g.unit(req.UnitId)
	if err != nil {
		return nil, err
	}
	return s.HandleInputRegisters(req)
}

// Serve starts the Modbus TCP listener on addr (e.g. ":502").
func (g *Gateway) Serve(addr string) (*modbus.ModbusServer, error) {
	srv, err := modbus.NewServer(&modbus.ServerConfiguration{
		URL:        "tcp://" + addr,
		Timeout:    120 * time.Second,
		MaxClients: 16,
	}, g)
	if err != nil {
		return nil, err
	}
	return srv, srv.Start()
}

// Maps returns every device's published map, endpoint.address set to
// advertise.
func (g *Gateway) Maps(advertise string) []devmap.Map {
	out := make([]devmap.Map, 0, len(g.order))
	for _, s := range g.order {
		out = append(out, s.Map(advertise))
	}
	return out
}

// Handler serves the sim's HTTP side. Every per-device path takes
// ?device=<id>, which may be left out when the gateway has one device.
//
//	GET    /healthz
//	GET    /maps                    every device's map
//	GET    /map?device=             one device's map
//	GET    /timeline?device=        scripted values now (with overlay and faults)
//	GET    /stats                   {device id: Stats}
//	POST   /control/set?device=     {"values": {point: value}}  (overlay)
//	DELETE /control/set?device=
//	PUT    /control/faults?device=  Faults (replaces)  (faultctl only)
//	DELETE /control/faults?device=
//
// The control paths are eval-side only; the bridge never calls them.
func (g *Gateway) Handler(component, version, advertise string) http.Handler {
	mux := http.NewServeMux()
	dev := func(w http.ResponseWriter, r *http.Request) *Sim {
		id := r.URL.Query().Get("device")
		if id == "" {
			if len(g.order) == 1 {
				return g.order[0]
			}
			http.Error(w, "this gateway has several devices: add ?device=<id>", http.StatusBadRequest)
			return nil
		}
		s := g.Device(id)
		if s == nil {
			http.Error(w, fmt.Sprintf("no device %q here", id), http.StatusNotFound)
		}
		return s
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]string{"component": component, "status": "ok", "version": version})
	})
	mux.HandleFunc("GET /maps", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, g.Maps(advertise))
	})
	mux.HandleFunc("GET /map", func(w http.ResponseWriter, r *http.Request) {
		if s := dev(w, r); s != nil {
			writeJSON(w, s.Map(advertise))
		}
	})
	mux.HandleFunc("GET /timeline", func(w http.ResponseWriter, r *http.Request) {
		if s := dev(w, r); s != nil {
			writeJSON(w, s.Now())
		}
	})
	mux.HandleFunc("GET /stats", func(w http.ResponseWriter, _ *http.Request) {
		out := map[string]Stats{}
		for _, s := range g.order {
			out[s.m.Device.ID] = s.Stats()
		}
		writeJSON(w, out)
	})
	mux.HandleFunc("POST /control/set", func(w http.ResponseWriter, r *http.Request) {
		s := dev(w, r)
		if s == nil {
			return
		}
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
	mux.HandleFunc("DELETE /control/set", func(w http.ResponseWriter, r *http.Request) {
		if s := dev(w, r); s != nil {
			s.ClearOverrides()
			writeJSON(w, s.Now())
		}
	})
	mux.HandleFunc("PUT /control/faults", func(w http.ResponseWriter, r *http.Request) {
		s := dev(w, r)
		if s == nil {
			return
		}
		var f Faults
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&f); err != nil {
			http.Error(w, "faults: "+err.Error(), http.StatusBadRequest)
			return
		}
		if err := s.SetFaults(f); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, s.Stats())
	})
	mux.HandleFunc("DELETE /control/faults", func(w http.ResponseWriter, r *http.Request) {
		if s := dev(w, r); s != nil {
			_ = s.SetFaults(Faults{})
			writeJSON(w, s.Stats())
		}
	})
	return mux
}

// Stats returns a copy of the sim's counters and active faults.
func (s *Sim) Stats() Stats {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.stats
	st.ReadsByFC = make(map[string]int64, len(s.stats.ReadsByFC))
	for k, v := range s.stats.ReadsByFC {
		st.ReadsByFC[k] = v
	}
	return st
}
