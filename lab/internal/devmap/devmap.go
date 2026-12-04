// Package devmap mirrors contracts/device-map.schema.json (schema_version 2)
// as Go types. Sims publish their register map in this form at GET /map so
// the harness can diff it against the bridge's YAML before a scenario runs
// (AC-07). Field names and JSON/YAML tags follow the contract exactly.
package devmap

import (
	"bytes"
	"fmt"
	"os"

	"go.yaml.in/yaml/v3"
)

// Map is one device-map document.
type Map struct {
	SchemaVersion int         `json:"schema_version" yaml:"schema_version"`
	Device        Device      `json:"device" yaml:"device"`
	LinkHealth    *LinkHealth `json:"link_health,omitempty" yaml:"link_health,omitempty"`
	Points        []Point     `json:"points" yaml:"points"`
}

// LinkHealth names the point that says whether the gateway can still reach
// the controller behind it (design/15 S3): a bit (false = link down) or a
// counter the controller increments (frozen for timeout = link down).
type LinkHealth struct {
	Point   string `json:"point" yaml:"point"`
	Kind    string `json:"kind" yaml:"kind"`
	Timeout string `json:"timeout,omitempty" yaml:"timeout,omitempty"`
}

// Device is the device block. Only the fields the sims need are modelled;
// the schema allows more (alarms, cmms_priority_map, ...) and the bridge's
// YAML may carry them.
type Device struct {
	ID         string    `json:"id" yaml:"id"`
	Site       string    `json:"site" yaml:"site"`
	AssetID    string    `json:"asset_id,omitempty" yaml:"asset_id,omitempty"`
	Location   string    `json:"location,omitempty" yaml:"location,omitempty"`
	Family     string    `json:"family" yaml:"family"`
	AccessTier string    `json:"access_tier,omitempty" yaml:"access_tier,omitempty"`
	Driver     string    `json:"driver" yaml:"driver"`
	Endpoint   Endpoint  `json:"endpoint" yaml:"endpoint"`
	UnitID     *int      `json:"unit_id,omitempty" yaml:"unit_id,omitempty"`
	Poll       Poll      `json:"poll" yaml:"poll"`
	Encoding   *Encoding `json:"encoding,omitempty" yaml:"encoding,omitempty"`
	Timezone   string    `json:"timezone,omitempty" yaml:"timezone,omitempty"`
}

type Endpoint struct {
	ID            string `json:"id,omitempty" yaml:"id,omitempty"`
	Address       string `json:"address" yaml:"address"`
	MaxConns      int    `json:"max_conns,omitempty" yaml:"max_conns,omitempty"`
	MinRequestGap string `json:"min_request_gap,omitempty" yaml:"min_request_gap,omitempty"`
	Timeout       string `json:"timeout,omitempty" yaml:"timeout,omitempty"`
}

type Poll struct {
	Interval string `json:"interval" yaml:"interval"`
	MaxGap   *int   `json:"max_gap,omitempty" yaml:"max_gap,omitempty"`
}

// Encoding: byte_order is the byte order inside each 16-bit register,
// word_order the register order inside a 32-bit value. big/big = ABCD.
type Encoding struct {
	ByteOrder string `json:"byte_order,omitempty" yaml:"byte_order,omitempty"`
	WordOrder string `json:"word_order,omitempty" yaml:"word_order,omitempty"`
}

// Point is one mapped point. Groups are not used by the sims (they only
// change poll rates, which the sim doesn't care about).
type Point struct {
	ID     string            `json:"id" yaml:"id"`
	Name   string            `json:"name,omitempty" yaml:"name,omitempty"`
	Source Source            `json:"source" yaml:"source"`
	Units  string            `json:"units,omitempty" yaml:"units,omitempty"`
	Scale  *float64          `json:"scale,omitempty" yaml:"scale,omitempty"`
	Offset *float64          `json:"offset,omitempty" yaml:"offset,omitempty"`
	Invert bool              `json:"invert,omitempty" yaml:"invert,omitempty"`
	Range  *Range            `json:"range,omitempty" yaml:"range,omitempty"`
	States map[string]string `json:"states,omitempty" yaml:"states,omitempty"`
	Tags   []string          `json:"tags,omitempty" yaml:"tags,omitempty"`
}

type Source struct {
	Table   string `json:"table" yaml:"table"`
	Address int    `json:"address" yaml:"address"`
	Type    string `json:"type" yaml:"type"`
}

type Range struct {
	Min *float64 `json:"min,omitempty" yaml:"min,omitempty"`
	Max *float64 `json:"max,omitempty" yaml:"max,omitempty"`
}

// ScaleOr1 returns the point's scale, defaulting to 1.
func (p Point) ScaleOr1() float64 {
	if p.Scale == nil {
		return 1
	}
	return *p.Scale
}

// OffsetOr0 returns the point's offset, defaulting to 0.
func (p Point) OffsetOr0() float64 {
	if p.Offset == nil {
		return 0
	}
	return *p.Offset
}

// IsBool reports whether the point is a single-bit point.
func (p Point) IsBool() bool { return p.Source.Type == "bool" }

// Regs is the number of 16-bit registers the point occupies (0 for bits).
func (p Point) Regs() int {
	switch p.Source.Type {
	case "bool":
		return 0
	case "int32", "uint32", "float32":
		return 2
	default:
		return 1
	}
}

// Unit returns the configured unit id, defaulting to 1.
func (d Device) Unit() uint8 {
	if d.UnitID == nil {
		return 1
	}
	return uint8(*d.UnitID)
}

// Load reads a device map from a YAML (or JSON) file and checks the
// invariants the sim relies on. It is not a full schema validation; CI
// validates the shipped maps against the contract schema.
func Load(path string) (*Map, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return Parse(b, path)
}

// Parse decodes and checks a device map.
func Parse(b []byte, name string) (*Map, error) {
	var m Map
	dec := yaml.NewDecoder(bytes.NewReader(b))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if err := m.Check(); err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return &m, nil
}

// Check validates the invariants the sim needs: schema version, valid
// tables and types, bools only in bit tables, registers not overlapping.
func (m *Map) Check() error {
	if m.SchemaVersion != 2 {
		return fmt.Errorf("schema_version: want 2, got %d", m.SchemaVersion)
	}
	if m.Device.ID == "" || m.Device.Site == "" {
		return fmt.Errorf("device: id and site are required")
	}
	type cell struct {
		table string
		addr  int
	}
	used := map[cell]string{}
	ids := map[string]bool{}
	for _, p := range m.Points {
		if ids[p.ID] {
			return fmt.Errorf("point %q: duplicate id", p.ID)
		}
		ids[p.ID] = true
		bitTable := p.Source.Table == "coil" || p.Source.Table == "discrete"
		switch p.Source.Table {
		case "coil", "discrete", "holding", "input":
		default:
			return fmt.Errorf("point %q: source.table %q invalid", p.ID, p.Source.Table)
		}
		switch p.Source.Type {
		case "bool", "int16", "uint16", "int32", "uint32", "float32":
		default:
			return fmt.Errorf("point %q: source.type %q invalid", p.ID, p.Source.Type)
		}
		if bitTable != p.IsBool() {
			return fmt.Errorf("point %q: type %s not allowed in table %s (bit tables hold bool only, register tables no bool in v1)", p.ID, p.Source.Type, p.Source.Table)
		}
		if p.Source.Address < 0 || p.Source.Address > 65535 {
			return fmt.Errorf("point %q: source.address %d out of 0..65535", p.ID, p.Source.Address)
		}
		if p.Scale != nil && *p.Scale == 0 {
			return fmt.Errorf("point %q: scale must not be 0", p.ID)
		}
		n := p.Regs()
		if n == 0 {
			n = 1
		}
		if p.Source.Address+n-1 > 65535 {
			return fmt.Errorf("point %q: runs past address 65535", p.ID)
		}
		for i := 0; i < n; i++ {
			c := cell{p.Source.Table, p.Source.Address + i}
			if other, ok := used[c]; ok {
				return fmt.Errorf("point %q: %s address %d overlaps point %q", p.ID, c.table, c.addr, other)
			}
			used[c] = p.ID
		}
	}
	if lh := m.LinkHealth; lh != nil {
		p := m.PointByID(lh.Point)
		switch {
		case p == nil:
			return fmt.Errorf("link_health: unknown point %q", lh.Point)
		case lh.Kind == "bit" && !p.IsBool():
			return fmt.Errorf("link_health: kind bit needs a bool point, %q is %s", lh.Point, p.Source.Type)
		case lh.Kind == "counter" && p.IsBool():
			return fmt.Errorf("link_health: kind counter needs a register point, %q is bool", lh.Point)
		case lh.Kind == "counter" && lh.Timeout == "":
			return fmt.Errorf("link_health: kind counter needs timeout")
		case lh.Kind != "bit" && lh.Kind != "counter":
			return fmt.Errorf("link_health: kind %q is not bit|counter", lh.Kind)
		}
	}
	if e := m.Device.Encoding; e != nil {
		for _, v := range []string{e.ByteOrder, e.WordOrder} {
			if v != "" && v != "big" && v != "little" {
				return fmt.Errorf("device.encoding: %q is not big|little", v)
			}
		}
	}
	return nil
}

// PointByID returns the point with id, or nil.
func (m *Map) PointByID(id string) *Point {
	for i := range m.Points {
		if m.Points[i].ID == id {
			return &m.Points[i]
		}
	}
	return nil
}
