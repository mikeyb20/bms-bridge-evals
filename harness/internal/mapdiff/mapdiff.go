// Package mapdiff implements map agreement (AC-07): the register map a sim
// publishes must match the bridge's YAML for that device, point for point,
// before any scenario runs. A disagreement means the scenario would test a
// misconfiguration, not the bridge, so the run stops with the diff.
//
// Compared: device identity (site, id), endpoint id (what comm loss rolls
// up to), unit id, byte/word order, link_health point and kind, and per
// point: table, address, type, scale, offset, invert, states. Ignored:
// names, tags, units, ranges and alarms (bridge-side concerns the sim
// doesn't publish), and endpoint addresses (deployment detail).
package mapdiff

import (
	"encoding/json"
	"fmt"
	"sort"

	"go.yaml.in/yaml/v3"
)

// Map is the subset of the device-map contract that must agree.
type Map struct {
	Device struct {
		ID       string `json:"id" yaml:"id"`
		Site     string `json:"site" yaml:"site"`
		UnitID   *int   `json:"unit_id" yaml:"unit_id"`
		Endpoint struct {
			ID string `json:"id" yaml:"id"`
		} `json:"endpoint" yaml:"endpoint"`
		Encoding *struct {
			ByteOrder string `json:"byte_order" yaml:"byte_order"`
			WordOrder string `json:"word_order" yaml:"word_order"`
		} `json:"encoding" yaml:"encoding"`
	} `json:"device" yaml:"device"`
	LinkHealth *struct {
		Point string `json:"point" yaml:"point"`
		Kind  string `json:"kind" yaml:"kind"`
	} `json:"link_health" yaml:"link_health"`
	Points []Point `json:"points" yaml:"points"`
}

// EndpointID is the device's endpoint id (defaults to the device id).
func (m *Map) EndpointID() string {
	if m.Device.Endpoint.ID != "" {
		return m.Device.Endpoint.ID
	}
	return m.Device.ID
}

func linkHealth(m *Map) string {
	if m.LinkHealth == nil {
		return "none"
	}
	return m.LinkHealth.Point + " (" + m.LinkHealth.Kind + ")"
}

// Point is one point's wire-relevant fields. Groups are flattened.
type Point struct {
	ID     string `json:"id" yaml:"id"`
	Source *struct {
		Table   string `json:"table" yaml:"table"`
		Address int    `json:"address" yaml:"address"`
		Type    string `json:"type" yaml:"type"`
	} `json:"source" yaml:"source"`
	Scale  *float64          `json:"scale" yaml:"scale"`
	Offset *float64          `json:"offset" yaml:"offset"`
	Invert bool              `json:"invert" yaml:"invert"`
	States map[string]string `json:"states" yaml:"states"`
	Group  string            `json:"group" yaml:"group"`
	Points []Point           `json:"points" yaml:"points"`
}

// ParseYAML parses a bridge site file (YAML).
func ParseYAML(b []byte) (*Map, error) {
	var m Map
	if err := yaml.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

// ParseJSON parses a sim's /map response.
func ParseJSON(b []byte) (*Map, error) {
	var m Map
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, err
	}
	return &m, nil
}

func flatten(ps []Point) map[string]Point {
	out := map[string]Point{}
	for _, p := range ps {
		if p.Group != "" {
			for k, v := range flatten(p.Points) {
				out[k] = v
			}
			continue
		}
		out[p.ID] = p
	}
	return out
}

func f(v *float64, def float64) float64 {
	if v == nil {
		return def
	}
	return *v
}

func order(m *Map) string {
	b, w := "big", "big"
	if e := m.Device.Encoding; e != nil {
		if e.ByteOrder != "" {
			b = e.ByteOrder
		}
		if e.WordOrder != "" {
			w = e.WordOrder
		}
	}
	return b + "/" + w
}

func unit(m *Map) int {
	if m.Device.UnitID == nil {
		return 1
	}
	return *m.Device.UnitID
}

// Diff returns every disagreement between the sim's map and the bridge's,
// sorted; empty means they agree.
func Diff(sim, bridge *Map) []string {
	var d []string
	add := func(format string, a ...any) { d = append(d, fmt.Sprintf(format, a...)) }
	if sim.Device.Site != bridge.Device.Site || sim.Device.ID != bridge.Device.ID {
		add("device: sim %s/%s, bridge %s/%s", sim.Device.Site, sim.Device.ID, bridge.Device.Site, bridge.Device.ID)
	}
	if sim.EndpointID() != bridge.EndpointID() {
		add("device.endpoint.id: sim %s, bridge %s", sim.EndpointID(), bridge.EndpointID())
	}
	if linkHealth(sim) != linkHealth(bridge) {
		add("link_health: sim %s, bridge %s", linkHealth(sim), linkHealth(bridge))
	}
	if unit(sim) != unit(bridge) {
		add("device.unit_id: sim %d, bridge %d", unit(sim), unit(bridge))
	}
	if order(sim) != order(bridge) {
		add("device.encoding: sim %s, bridge %s", order(sim), order(bridge))
	}
	sp, bp := flatten(sim.Points), flatten(bridge.Points)
	for id, s := range sp {
		b, ok := bp[id]
		if !ok {
			add("point %s: published by the sim, missing from the bridge map", id)
			continue
		}
		if s.Source == nil || b.Source == nil {
			add("point %s: missing source", id)
			continue
		}
		if *s.Source != *b.Source {
			add("point %s: source sim %s %d %s, bridge %s %d %s", id, s.Source.Table, s.Source.Address, s.Source.Type, b.Source.Table, b.Source.Address, b.Source.Type)
		}
		if f(s.Scale, 1) != f(b.Scale, 1) {
			add("point %s: scale sim %v, bridge %v", id, f(s.Scale, 1), f(b.Scale, 1))
		}
		if f(s.Offset, 0) != f(b.Offset, 0) {
			add("point %s: offset sim %v, bridge %v", id, f(s.Offset, 0), f(b.Offset, 0))
		}
		if s.Invert != b.Invert {
			add("point %s: invert sim %v, bridge %v", id, s.Invert, b.Invert)
		}
		for k, v := range s.States {
			if b.States[k] != v {
				add("point %s: states[%s] sim %q, bridge %q", id, k, v, b.States[k])
			}
		}
		for k := range b.States {
			if _, ok := s.States[k]; !ok {
				add("point %s: states[%s] only in the bridge map", id, k)
			}
		}
	}
	for id := range bp {
		if _, ok := sp[id]; !ok {
			add("point %s: in the bridge map, not served by the sim", id)
		}
	}
	sort.Strings(d)
	return d
}
