package integration

import (
	"testing"
	"time"

	"github.com/simonvetter/modbus"

	"github.com/mikeyb20/bms-bridge-evals/lab/sims/elevator"
)

// Fire service Phase I recall: car returns to G with doors open, recall to
// main landing, then a hoistway detector also trips.
const elevScript = `
seed: 5
initial: {car_position: 3, direction: 2, door_state: 0, mode: 0, fire_recall: 0, fault_code: 0,
          run_hours: 18234, starts: 412007, door_cycles: 845113, door_reopens: 20311,
          running: true, in_door_zone: false, fire_hat_flashing: false, alarm_button: false, gw_ctrl_comm_ok: true}
events:
  - at: 5s
    set: {mode: 2, fire_recall: 1}
  - at: 15s
    set: {car_position: 1, direction: 0, running: false, in_door_zone: true, door_state: 2, starts: 412008}
  - at: 20s
    set: {fire_hat_flashing: true}
`

func TestElevatorPointsReadScriptedValuesThroughFaultbox(t *testing.T) {
	r := startMap(t, elevator.Devices[0].Map, elevScript)
	for _, at := range []time.Duration{0, 6 * time.Second, 16 * time.Second, 21 * time.Second} {
		r.elapsed.Store(int64(at))
		rep, err := probePoints(t, r)
		if err != nil {
			t.Fatalf("t=%s: %v", at, err)
		}
		if len(rep) != 15 {
			t.Fatalf("want 15 gateway points, got %d", len(rep))
		}
		for _, res := range rep {
			if !res.OK {
				t.Errorf("t=%s %s: got %v want %v raw %s", at, res.Point, res.Got, res.Want, res.Raw)
			}
		}
	}
}

func TestElevatorCountersAreCDABOnTheWire(t *testing.T) {
	// starts = 412008 = 0x00064968; CDAB puts the low word first: [4968 0006]
	r := startMap(t, elevator.Devices[0].Map, elevScript)
	r.elapsed.Store(int64(16 * time.Second))
	c, _ := modbus.NewClient(&modbus.ClientConfiguration{URL: "tcp://" + r.mbAddr, Timeout: time.Second})
	if err := c.Open(); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetUnitId(1)
	regs, err := c.ReadRegisters(12, 2, modbus.INPUT_REGISTER)
	if err != nil || regs[0] != 0x4968 || regs[1] != 0x0006 {
		t.Errorf("starts raw: %04x %v, want [4968 0006]", regs, err)
	}
	mode, err := c.ReadRegister(3, modbus.INPUT_REGISTER)
	if err != nil || mode != 2 {
		t.Errorf("mode raw: %d %v, want 2 (fire_phase_1)", mode, err)
	}
}

func TestControlOverlayDrivesTheWireNow(t *testing.T) {
	r := startMap(t, elevator.Devices[0].Map, elevScript)
	if err := r.sim.Override(map[string]any{"mode": 3.0, "alarm_button": true}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []map[string]any{{"nope": 1.0}, {"mode": true}, {"running": 1.0}, {"starts": -5.0}} {
		if err := r.sim.Override(bad); err == nil {
			t.Errorf("override %v: want error", bad)
		}
	}
	res, err := probePoints(t, r)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]any{}
	for _, x := range res {
		if !x.OK {
			t.Errorf("%s: probe mismatch %v vs %v", x.Point, x.Got, x.Want)
		}
		got[x.Point] = x.Got
	}
	if got["mode"] != 3.0 || got["alarm_button"] != true {
		t.Errorf("overlay not on the wire: %v", got)
	}
	r.sim.ClearOverrides()
	res, _ = probePoints(t, r)
	for _, x := range res {
		if x.Point == "mode" && x.Got != 0.0 {
			t.Errorf("after clear, mode = %v, want timeline value 0", x.Got)
		}
	}
}
