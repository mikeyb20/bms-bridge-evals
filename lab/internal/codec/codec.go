// Package codec is the eval side's reference encoder and decoder for Modbus
// point values. Sims use Encode to turn an engineering value into raw
// registers; the probe and later the decode-vector evals (AC-05) use Decode
// to say what the bridge *should* show for those registers.
//
// It is written from the device-map contract, not from bridge code, so a
// bridge decoding bug shows up as a disagreement instead of being copied.
//
// Conventions (contracts/device-map.schema.json):
//   - engineering = raw * scale + offset   (scale default 1, offset default 0)
//   - invert flips a bool after reading: invert:true on an NC contact means
//     raw 0 (open) reads as true (tripped)
//   - byte_order: byte order inside each 16-bit register
//   - word_order: register order inside a 32-bit value
//     big/big = ABCD, big/little = CDAB, little/big = BADC, little/little = DCBA
package codec

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/mikeyb20/bms-bridge-evals/lab/internal/devmap"
)

// Order is a resolved byte/word order pair.
type Order struct {
	ByteLittle bool
	WordLittle bool
}

// OrderOf resolves a device's encoding (default big/big).
func OrderOf(e *devmap.Encoding) Order {
	if e == nil {
		return Order{}
	}
	return Order{ByteLittle: e.ByteOrder == "little", WordLittle: e.WordOrder == "little"}
}

// String names the order the way field techs do: ABCD, CDAB, BADC, DCBA.
func (o Order) String() string {
	switch {
	case !o.ByteLittle && !o.WordLittle:
		return "ABCD"
	case !o.ByteLittle && o.WordLittle:
		return "CDAB"
	case o.ByteLittle && !o.WordLittle:
		return "BADC"
	default:
		return "DCBA"
	}
}

// ParseOrder is the inverse of String.
func ParseOrder(s string) (Order, error) {
	for _, o := range []Order{{}, {WordLittle: true}, {ByteLittle: true}, {ByteLittle: true, WordLittle: true}} {
		if o.String() == s {
			return o, nil
		}
	}
	return Order{}, fmt.Errorf("byte/word order %q: want ABCD, CDAB, BADC or DCBA", s)
}

// EncodeBool returns the raw bit for an engineering bool.
func EncodeBool(p devmap.Point, v bool) bool { return v != p.Invert }

// DecodeBool returns the engineering bool for a raw bit.
func DecodeBool(p devmap.Point, raw bool) bool { return raw != p.Invert }

// Encode turns an engineering value into p.Regs() registers. It fails if the
// value can't be represented (out of range for the type, NaN into an int).
func Encode(p devmap.Point, o Order, eng float64) ([]uint16, error) {
	rawF := (eng - p.OffsetOr0()) / p.ScaleOr1()
	var word32 uint32
	switch p.Source.Type {
	case "float32":
		word32 = math.Float32bits(float32(rawF))
		return split32(word32, o), nil
	}
	if math.IsNaN(rawF) || math.IsInf(rawF, 0) {
		return nil, fmt.Errorf("point %s: %v can't encode as %s", p.ID, eng, p.Source.Type)
	}
	r := math.Round(rawF)
	switch p.Source.Type {
	case "int16":
		if r < math.MinInt16 || r > math.MaxInt16 {
			return nil, rangeErr(p, eng, r)
		}
		return []uint16{swapBytes(uint16(int16(r)), o)}, nil
	case "uint16":
		if r < 0 || r > math.MaxUint16 {
			return nil, rangeErr(p, eng, r)
		}
		return []uint16{swapBytes(uint16(r), o)}, nil
	case "int32":
		if r < math.MinInt32 || r > math.MaxInt32 {
			return nil, rangeErr(p, eng, r)
		}
		return split32(uint32(int32(r)), o), nil
	case "uint32":
		if r < 0 || r > math.MaxUint32 {
			return nil, rangeErr(p, eng, r)
		}
		return split32(uint32(r), o), nil
	}
	return nil, fmt.Errorf("point %s: type %s is not a register type", p.ID, p.Source.Type)
}

// Decode turns registers into the engineering value.
func Decode(p devmap.Point, o Order, regs []uint16) (float64, error) {
	if len(regs) != p.Regs() {
		return 0, fmt.Errorf("point %s: want %d registers, got %d", p.ID, p.Regs(), len(regs))
	}
	var raw float64
	switch p.Source.Type {
	case "int16":
		raw = float64(int16(swapBytes(regs[0], o)))
	case "uint16":
		raw = float64(swapBytes(regs[0], o))
	case "int32":
		raw = float64(int32(join32(regs, o)))
	case "uint32":
		raw = float64(join32(regs, o))
	case "float32":
		raw = float64(math.Float32frombits(join32(regs, o)))
	default:
		return 0, fmt.Errorf("point %s: type %s is not a register type", p.ID, p.Source.Type)
	}
	return raw*p.ScaleOr1() + p.OffsetOr0(), nil
}

// Quantum is the smallest step the point can represent in engineering
// units, used as the comparison tolerance (half of it) by the probe.
func Quantum(p devmap.Point, eng float64) float64 {
	if p.Source.Type == "float32" {
		// one float32 ULP at this magnitude, times the scale
		raw := (eng - p.OffsetOr0()) / p.ScaleOr1()
		f := float32(raw)
		next := math.Nextafter32(f, float32(math.Inf(1)))
		return math.Abs(float64(next-f) * p.ScaleOr1())
	}
	return math.Abs(p.ScaleOr1())
}

func rangeErr(p devmap.Point, eng, raw float64) error {
	return fmt.Errorf("point %s: %v encodes to raw %v, outside %s", p.ID, eng, raw, p.Source.Type)
}

func swapBytes(w uint16, o Order) uint16 {
	if o.ByteLittle {
		return w<<8 | w>>8
	}
	return w
}

// split32 lays out a 32-bit value (big-endian ABCD) into two registers.
func split32(v uint32, o Order) []uint16 {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], v)
	hi := uint16(b[0])<<8 | uint16(b[1]) // AB
	lo := uint16(b[2])<<8 | uint16(b[3]) // CD
	hi, lo = swapBytes(hi, o), swapBytes(lo, o)
	if o.WordLittle {
		return []uint16{lo, hi}
	}
	return []uint16{hi, lo}
}

func join32(regs []uint16, o Order) uint32 {
	r0, r1 := swapBytes(regs[0], o), swapBytes(regs[1], o)
	if o.WordLittle {
		r0, r1 = r1, r0
	}
	return uint32(r0)<<16 | uint32(r1)
}
