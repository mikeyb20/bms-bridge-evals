// Package integration runs the M-03 done-when in-process: a real Modbus TCP
// client reads every AHU core point through faultbox and gets the scripted
// value; /map validates against the contract schema (checked in CI by
// scripts/check_sim_maps.py on the same bytes).
package integration

import (
	"encoding/json"
	"net"
	"net/http"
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
	"github.com/mikeyb20/bms-bridge-evals/lab/sims/ahu"
)

// A scripted timeline with a change in every core point, so "reads the
// scripted value" is tested at more than one value per point.
const script = `
seed: 99
initial: {sat: 13.0, sat_sp: 13.0, fan_cmd: true, fan_status: true, filter_dp: 120.0, freeze_stat: false}
noise: {sat: 0.3, filter_dp: 1.5}
events:
  - at: 10s
    set: {freeze_stat: true, fan_status: false, sat: 4.5}
  - at: 20s
    set: {fan_cmd: false, sat_sp: 18.25, filter_dp: 312.7, sat: -2.0}
`

func freePort(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

type rig struct {
	elapsed *atomic.Int64
	sim     *sim.Sim
	http    *httptest.Server
	box     *faultbox.Box
	mbAddr  string
}

func start(t *testing.T, tlSrc string) *rig { return startMap(t, ahu.Map, tlSrc) }

func startMap(t *testing.T, mapSrc []byte, tlSrc string) *rig {
	t.Helper()
	m, err := devmap.Parse(mapSrc, "map")
	if err != nil {
		t.Fatal(err)
	}
	tl, err := timeline.Parse([]byte(tlSrc), "script", sim.PointKinds(m))
	if err != nil {
		t.Fatal(err)
	}
	var el atomic.Int64
	s, err := sim.New(m, tl, func() time.Duration { return time.Duration(el.Load()) })
	if err != nil {
		t.Fatal(err)
	}
	g, err := sim.NewGateway(s)
	if err != nil {
		t.Fatal(err)
	}
	simAddr := freePort(t)
	mbs, err := g.Serve(simAddr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { mbs.Stop() })
	box, err := faultbox.Start([]faultbox.Route{{Listen: "127.0.0.1:0", Upstream: simAddr}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(box.Close)
	hs := httptest.NewServer(g.Handler("ahu-sim", "test", box.Addr(0)))
	t.Cleanup(hs.Close)
	return &rig{elapsed: &el, sim: s, http: hs, box: box, mbAddr: box.Addr(0)}
}

func TestEveryCorePointReadsScriptedValueThroughFaultbox(t *testing.T) {
	r := start(t, script)
	for _, at := range []time.Duration{0, 3 * time.Second, 10 * time.Second, 25 * time.Second} {
		r.elapsed.Store(int64(at))
		rep, err := probe.Run(r.http.URL, r.mbAddr, 2*time.Second)
		if err != nil {
			t.Fatalf("t=%s: %v", at, err)
		}
		if len(rep.Results) != 6 {
			t.Fatalf("t=%s: want 6 core points, got %d", at, len(rep.Results))
		}
		for _, res := range rep.Results {
			if !res.OK {
				t.Errorf("t=%s %s: got %v want %v raw %s", at, res.Point, res.Got, res.Want, res.Raw)
			}
		}
	}
	// spot-check the scripted values directly, independent of the probe's own
	// comparison logic
	r.elapsed.Store(int64(25 * time.Second))
	rep, _ := probe.Run(r.http.URL, r.mbAddr, 2*time.Second)
	got := map[string]any{}
	for _, res := range rep.Results {
		got[res.Point] = res.Got
	}
	if got["freeze_stat"] != true || got["fan_cmd"] != false || got["fan_status"] != false {
		t.Errorf("bits at 25s: %v", got)
	}
	if got["sat_sp"] != 18.25 {
		t.Errorf("sat_sp at 25s: %v (float32 18.25 is exact)", got["sat_sp"])
	}
	if dp, _ := got["filter_dp"].(float64); dp < 310.5 || dp > 314.5 {
		t.Errorf("filter_dp at 25s: %v, want 312.7 +/- 1.5 noise", dp)
	}
}

func TestRawWireLayout(t *testing.T) {
	// Read the raw registers with a plain client to pin the on-wire layout:
	// a bug shared by codec.Encode and codec.Decode would pass the probe but
	// not this. 18.25 = 0x41920000 (ABCD); freeze_stat tripped on an NC
	// contact reads raw false (open).
	r := start(t, script)
	r.elapsed.Store(int64(25 * time.Second))
	c, _ := modbus.NewClient(&modbus.ClientConfiguration{URL: "tcp://" + r.mbAddr, Timeout: time.Second})
	if err := c.Open(); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetUnitId(2)
	regs, err := c.ReadRegisters(100, 2, modbus.HOLDING_REGISTER)
	if err != nil || regs[0] != 0x4192 || regs[1] != 0x0000 {
		t.Errorf("sat_sp raw: %04x %v", regs, err)
	}
	bit, err := c.ReadDiscreteInput(3)
	if err != nil || bit != false {
		t.Errorf("freeze_stat raw: %v %v (tripped NC must read open)", bit, err)
	}
	// a block read across the gap between sat (100-101) and filter_dp (110)
	// returns 0 in the gap, as a sparse real controller does
	blk, err := c.ReadRegisters(100, 11, modbus.INPUT_REGISTER)
	if err != nil || len(blk) != 11 || blk[5] != 0 {
		t.Errorf("block read: %04x %v", blk, err)
	}
}

func TestWritesRefusedAndCountedByFaultbox(t *testing.T) {
	r := start(t, script)
	c, _ := modbus.NewClient(&modbus.ClientConfiguration{URL: "tcp://" + r.mbAddr, Timeout: time.Second})
	if err := c.Open(); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetUnitId(2)
	if err := c.WriteCoil(0, false); err == nil {
		t.Error("FC05 write coil: want exception")
	}
	if err := c.WriteRegister(100, 1); err == nil {
		t.Error("FC06 write register: want exception")
	}
	if _, err := c.ReadCoil(0); err != nil {
		t.Fatal(err)
	}
	st := r.box.Stats()[0]
	if st.WriteFrames != 2 || st.FramesByFC["05"] != 1 || st.FramesByFC["06"] != 1 || st.FramesByFC["01"] != 1 {
		t.Errorf("faultbox counts: %+v", st)
	}
	if st.ConnsMax != 1 {
		t.Errorf("conns_max: %d", st.ConnsMax)
	}
}

func TestWrongUnitGetsGatewayException(t *testing.T) {
	r := start(t, script)
	c, _ := modbus.NewClient(&modbus.ClientConfiguration{URL: "tcp://" + r.mbAddr, Timeout: time.Second})
	if err := c.Open(); err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetUnitId(9)
	if _, err := c.ReadCoil(0); err != modbus.ErrGWTargetFailedToRespond {
		t.Errorf("unit 9: got %v, want gateway target failed to respond", err)
	}
}

func TestMapEndpointIsAdvertised(t *testing.T) {
	r := start(t, script)
	resp, err := r.http.Client().Get(r.http.URL + "/map")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var m devmap.Map
	if err := json.NewDecoder(resp.Body).Decode(&m); err != nil {
		t.Fatal(err)
	}
	if m.Device.Endpoint.Address != r.mbAddr || len(m.Points) != 6 {
		t.Errorf("map: endpoint %q, %d points", m.Device.Endpoint.Address, len(m.Points))
	}
}

// The probe must be able to fail: if the sim serves CDAB but publishes
// ABCD-or-vice-versa, every 32-bit point must come back wrong.
func TestProbeCatchesWordOrderDisagreement(t *testing.T) {
	r := start(t, script)
	published := r.sim.Map(r.mbAddr)
	published.Device.Encoding = &devmap.Encoding{ByteOrder: "big", WordOrder: "little"}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /map", func(w http.ResponseWriter, _ *http.Request) { json.NewEncoder(w).Encode(published) })
	mux.HandleFunc("GET /timeline", func(w http.ResponseWriter, _ *http.Request) { json.NewEncoder(w).Encode(r.sim.Now()) })
	liar := httptest.NewServer(mux)
	defer liar.Close()
	rep, err := probe.Run(liar.URL, r.mbAddr, 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if rep.OK {
		t.Fatal("probe passed although the published word order is wrong")
	}
	bad := map[string]bool{}
	for _, res := range rep.Results {
		if !res.OK {
			bad[res.Point] = true
		}
	}
	if !bad["sat"] || !bad["sat_sp"] || bad["freeze_stat"] {
		t.Errorf("expected only 32-bit points to fail, got %v", bad)
	}
}

func probePoints(t *testing.T, r *rig) ([]probe.Result, error) {
	t.Helper()
	rep, err := probe.Run(r.http.URL, r.mbAddr, 2*time.Second)
	if err != nil {
		return nil, err
	}
	return rep.Results, nil
}
