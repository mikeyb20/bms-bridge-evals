package codec

import (
	"math"
	"testing"

	"github.com/mikeyb20/bms-bridge-evals/lab/internal/devmap"
)

func f(v float64) *float64 { return &v }

// Known byte layouts for 12.5 (float32 0x41480000) in every order. These are
// hand-written from the Modbus convention, not computed by the code under
// test, so a symmetric encode/decode bug can't hide.
func TestFloat32Layouts(t *testing.T) {
	p := devmap.Point{ID: "sat", Source: devmap.Source{Table: "input", Address: 100, Type: "float32"}}
	cases := []struct {
		o    Order
		want []uint16
		name string
	}{
		{Order{}, []uint16{0x4148, 0x0000}, "ABCD"},
		{Order{WordLittle: true}, []uint16{0x0000, 0x4148}, "CDAB"},
		{Order{ByteLittle: true}, []uint16{0x4841, 0x0000}, "BADC"},
		{Order{ByteLittle: true, WordLittle: true}, []uint16{0x0000, 0x4841}, "DCBA"},
	}
	for _, c := range cases {
		got, err := Encode(p, c.o, 12.5)
		if err != nil {
			t.Fatal(err)
		}
		if got[0] != c.want[0] || got[1] != c.want[1] {
			t.Errorf("%s: got %04x %04x, want %04x %04x", c.name, got[0], got[1], c.want[0], c.want[1])
		}
		if c.o.String() != c.name {
			t.Errorf("Order.String: got %s want %s", c.o, c.name)
		}
		back, _ := Decode(p, c.o, got)
		if back != 12.5 {
			t.Errorf("%s: decode got %v", c.name, back)
		}
	}
}

func TestScaledInt16(t *testing.T) {
	// design/06: filter_dp int16, scale 0.1 -> 123.4 Pa is raw 1234 = 0x04D2
	p := devmap.Point{ID: "filter_dp", Source: devmap.Source{Table: "input", Address: 110, Type: "int16"}, Scale: f(0.1)}
	got, err := Encode(p, Order{}, 123.4)
	if err != nil || got[0] != 0x04D2 {
		t.Fatalf("got %04x %v, want 04d2", got, err)
	}
	v, _ := Decode(p, Order{}, got)
	if math.Abs(v-123.4) > Quantum(p, v)/2 {
		t.Errorf("decode %v", v)
	}
	// negative values and byte swap
	got, _ = Encode(p, Order{ByteLittle: true}, -0.1) // raw -1 = 0xFFFF either way
	if got[0] != 0xFFFF {
		t.Errorf("-0.1: got %04x", got[0])
	}
	if _, err := Encode(p, Order{}, 4000); err == nil {
		t.Error("4000 Pa = raw 40000 overflows int16; want error")
	}
}

func TestOffsetUint32(t *testing.T) {
	p := devmap.Point{ID: "run_hours", Source: devmap.Source{Table: "input", Address: 200, Type: "uint32"}, Offset: f(-10)}
	got, err := Encode(p, Order{WordLittle: true}, 70000-10)
	if err != nil {
		t.Fatal(err)
	}
	// raw 70000 = 0x00011170 -> CDAB = [0x1170, 0x0001]
	if got[0] != 0x1170 || got[1] != 0x0001 {
		t.Errorf("got %04x %04x", got[0], got[1])
	}
	if _, err := Encode(p, Order{}, -20); err == nil {
		t.Error("negative raw into uint32: want error")
	}
}

func TestInvert(t *testing.T) {
	p := devmap.Point{ID: "freeze_stat", Source: devmap.Source{Table: "discrete", Type: "bool"}, Invert: true}
	if EncodeBool(p, true) != false {
		t.Error("NC contact: tripped (true) must be raw open (false)")
	}
	if DecodeBool(p, false) != true {
		t.Error("raw open must decode to tripped")
	}
}

func TestEncodeNaNIntoInt(t *testing.T) {
	p := devmap.Point{ID: "x", Source: devmap.Source{Table: "input", Type: "uint16"}}
	if _, err := Encode(p, Order{}, math.NaN()); err == nil {
		t.Error("NaN into uint16: want error")
	}
	fp := devmap.Point{ID: "y", Source: devmap.Source{Table: "input", Type: "float32"}}
	regs, err := Encode(fp, Order{}, math.NaN())
	if err != nil {
		t.Fatal(err)
	}
	v, _ := Decode(fp, Order{}, regs)
	if !math.IsNaN(v) {
		t.Error("NaN must survive float32 round trip (range rule needs it)")
	}
}
