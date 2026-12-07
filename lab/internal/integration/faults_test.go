package integration

// M-19 device-layer fault hooks, checked over real Modbus TCP through
// faultbox: what the bridge would see on the wire while each fault is on,
// and that reverting returns the device to its script.

import (
	"errors"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/simonvetter/modbus"

	"github.com/mikeyb20/bms-bridge-evals/lab/internal/devmap"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/faultbox"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/probe"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/sim"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/timeline"
	"github.com/mikeyb20/bms-bridge-evals/lab/sims"
	"github.com/mikeyb20/bms-bridge-evals/lab/sims/elevator"
)

// gwRig is the built-in elevator group: two cars behind one gateway.
type gwRig struct {
	elapsed *atomic.Int64
	gw      *sim.Gateway
	http    *httptest.Server
	mbAddr  string
}

func startGateway(t *testing.T, devs []sims.Device) *gwRig {
	t.Helper()
	var el atomic.Int64
	clock := func() time.Duration { return time.Duration(el.Load()) }
	var all []*sim.Sim
	for _, d := range devs {
		m, err := devmap.Parse(d.Map, "map")
		if err != nil {
			t.Fatal(err)
		}
		tl, err := timeline.Parse(d.Timeline, "timeline", sim.PointKinds(m))
		if err != nil {
			t.Fatal(err)
		}
		s, err := sim.New(m, tl, clock)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, s)
	}
	g, err := sim.NewGateway(all...)
	if err != nil {
		t.Fatal(err)
	}
	addr := freePort(t)
	mbs, err := g.Serve(addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mbs.Stop() })
	box, err := faultbox.Start([]faultbox.Route{{Listen: "127.0.0.1:0", Upstream: addr}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(box.Close)
	hs := httptest.NewServer(g.Handler("elevator-sim", "test", box.Addr(0)))
	t.Cleanup(hs.Close)
	return &gwRig{elapsed: &el, gw: g, http: hs, mbAddr: box.Addr(0)}
}

func client(t *testing.T, addr string, unit uint8) *modbus.ModbusClient {
	t.Helper()
	cl, err := modbus.NewClient(&modbus.ClientConfiguration{URL: "tcp://" + addr, Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if err := cl.Open(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cl.Close() })
	cl.SetUnitId(unit)
	return cl
}

func TestGatewayServesBothCarsAndProbeAgrees(t *testing.T) {
	r := startGateway(t, elevator.Devices)
	reps, err := probe.RunAll(r.http.URL, r.mbAddr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if len(reps) != 2 {
		t.Fatalf("want 2 cars, got %d", len(reps))
	}
	for _, rep := range reps {
		if !rep.OK {
			t.Errorf("%s: %+v", rep.Device, rep.Results)
		}
	}
	// unit 3 is nobody: gateway exception 0x0B
	_, err = client(t, r.mbAddr, 3).ReadRegister(0, modbus.INPUT_REGISTER)
	if !errors.Is(err, modbus.ErrGWTargetFailedToRespond) {
		t.Errorf("unit 3: want gateway target failed (0x0B), got %v", err)
	}
}

func TestByteOrderSwapBreaksOnlyThirtyTwoBitPointsAndReverts(t *testing.T) {
	r := startGateway(t, elevator.Devices)
	car1 := r.gw.Device("elevator-1")
	if err := car1.SetFaults(sim.Faults{WordOrder: "ABCD"}); err != nil { // map says CDAB
		t.Fatal(err)
	}
	rep, err := probe.RunDevice(r.http.URL, "elevator-1", r.mbAddr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	bad := map[string]bool{}
	for _, res := range rep.Results {
		if !res.OK {
			bad[res.Point] = true
		}
	}
	for _, p := range []string{"run_hours", "starts", "door_cycles", "door_reopens"} {
		if !bad[p] {
			t.Errorf("%s decoded fine with the word order swapped", p)
		}
	}
	if len(bad) != 4 {
		t.Errorf("only the four 32-bit counters should break, got %v", bad)
	}
	// the published map must not change: the bridge's map is now the wrong one
	if got := car1.Map("").Device.Encoding.WordOrder; got != "little" {
		t.Errorf("/map word_order changed to %q during the fault", got)
	}
	// car 2 on the same gateway is unaffected
	if rep2, err := probe.RunDevice(r.http.URL, "elevator-2", r.mbAddr, 2*time.Second); err != nil || !rep2.OK {
		t.Errorf("car 2 affected: %v %+v", err, rep2)
	}
	car1.SetFaults(sim.Faults{})
	if rep, err := probe.RunDevice(r.http.URL, "elevator-1", r.mbAddr, 2*time.Second); err != nil || !rep.OK {
		t.Errorf("after revert: %v %+v", err, rep)
	}
}

func TestChatterFlipsEveryPeriodFromTheMomentApplied(t *testing.T) {
	r := startGateway(t, elevator.Devices)
	car1 := r.gw.Device("elevator-1")
	r.elapsed.Store(int64(10 * time.Second))
	if err := car1.SetFaults(sim.Faults{Chatter: &sim.Chatter{Point: "alarm_button", Period: "500ms"}}); err != nil {
		t.Fatal(err)
	}
	cl := client(t, r.mbAddr, 1)
	want := []bool{true, true, false, true, false} // flips at once, then every 500 ms
	for i, at := range []time.Duration{0, 499, 500, 1000, 1500} {
		r.elapsed.Store(int64(10*time.Second + at*time.Millisecond))
		got, err := cl.ReadDiscreteInput(3)
		if err != nil {
			t.Fatal(err)
		}
		if got != want[i] {
			t.Errorf("+%dms: alarm_button %v, want %v", at, got, want[i])
		}
	}
	if err := car1.SetFaults(sim.Faults{Chatter: &sim.Chatter{Point: "car_position", Period: "1s"}}); err == nil {
		t.Error("chatter on a register point: want error")
	}
	car1.SetFaults(sim.Faults{})
	if got, _ := cl.ReadDiscreteInput(3); got {
		t.Error("alarm_button still true after revert")
	}
}

func TestDownstreamLinkLostFreezesValuesAndDropsLinkHealth(t *testing.T) {
	r := startGateway(t, elevator.Devices)
	car1, car2 := r.gw.Device("elevator-1"), r.gw.Device("elevator-2")
	c1, c2 := client(t, r.mbAddr, 1), client(t, r.mbAddr, 2)

	r.elapsed.Store(int64(5 * time.Second))
	hb, _ := c2.ReadRegister(20, modbus.INPUT_REGISTER)
	if hb != 5 {
		t.Fatalf("heartbeat at 5s: %d, want 5 (1 per second)", hb)
	}
	if err := car1.SetFaults(sim.Faults{Downstream: sim.DownCounterFrozen}); err == nil {
		t.Error("counter_frozen on a bit-kind device: want error")
	}
	if err := car1.SetFaults(sim.Faults{Downstream: sim.DownLinkHealthBit}); err != nil {
		t.Fatal(err)
	}
	if err := car2.SetFaults(sim.Faults{Downstream: sim.DownCounterFrozen}); err != nil {
		t.Fatal(err)
	}
	// a scripted change after the fault must not reach the wire
	if err := car1.Override(map[string]any{"alarm_button": true}); err != nil {
		t.Fatal(err)
	}
	r.elapsed.Store(int64(60 * time.Second))
	if ok, _ := c1.ReadDiscreteInput(4); ok {
		t.Error("car 1 gw_ctrl_comm_ok still true")
	}
	if ab, _ := c1.ReadDiscreteInput(3); ab {
		t.Error("car 1 value changed while frozen")
	}
	if hb, _ := c2.ReadRegister(20, modbus.INPUT_REGISTER); hb != 5 {
		t.Errorf("car 2 heartbeat moved while frozen: %d", hb)
	}
	car1.SetFaults(sim.Faults{})
	car2.SetFaults(sim.Faults{})
	if ok, _ := c1.ReadDiscreteInput(4); !ok {
		t.Error("car 1 link_health still false after revert")
	}
	if ab, _ := c1.ReadDiscreteInput(3); !ab {
		t.Error("car 1 overlay lost after revert")
	}
	if hb, _ := c2.ReadRegister(20, modbus.INPUT_REGISTER); hb != 60 {
		t.Errorf("car 2 heartbeat after revert: %d, want 60", hb)
	}
}

func TestSilentUnitGetsGatewayExceptionWhileTheOtherAnswers(t *testing.T) {
	r := startGateway(t, elevator.Devices)
	if err := r.gw.Device("elevator-2").SetFaults(sim.Faults{Silent: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := client(t, r.mbAddr, 2).ReadRegister(0, modbus.INPUT_REGISTER); !errors.Is(err, modbus.ErrGWTargetFailedToRespond) {
		t.Errorf("silent car 2: want 0x0B, got %v", err)
	}
	if _, err := client(t, r.mbAddr, 1).ReadRegister(0, modbus.INPUT_REGISTER); err != nil {
		t.Errorf("car 1 should still answer: %v", err)
	}
	st := r.gw.Device("elevator-2").Stats()
	if st.SilentRefused == 0 || !st.Faults.Silent {
		t.Errorf("stats don't show the fault: %+v", st)
	}
}
