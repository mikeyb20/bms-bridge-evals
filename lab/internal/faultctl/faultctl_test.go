package faultctl

// "faultctl injects and reverts each fault" (M-19 done-when), checked
// against real in-process sims, faultbox and webhook-tap: after each POST
// the wire or the tap shows the fault, after each DELETE it doesn't.

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/simonvetter/modbus"

	"github.com/mikeyb20/bms-bridge-evals/lab/internal/devmap"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/faultbox"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/sim"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/tap"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/timeline"
	"github.com/mikeyb20/bms-bridge-evals/lab/sims"
	"github.com/mikeyb20/bms-bridge-evals/lab/sims/ahu"
	"github.com/mikeyb20/bms-bridge-evals/lab/sims/elevator"
)

type lab struct {
	el       *atomic.Int64
	ctl      *httptest.Server
	box      *faultbox.Box
	tap      *tap.Tap
	tapProxy string
	cmmsHits *atomic.Int64
	mb       map[string]string // device -> modbus addr via faultbox
	gws      map[string]*sim.Gateway
}

func freeAddr(t *testing.T) string {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func startLab(t *testing.T) *lab {
	t.Helper()
	var el atomic.Int64
	clock := func() time.Duration { return time.Duration(el.Load()) }
	L := &lab{el: &el, mb: map[string]string{}, gws: map[string]*sim.Gateway{}}

	type simDef struct {
		name string
		devs []sims.Device
	}
	defs := []simDef{{"ahu-sim", ahu.Devices}, {"elevator-sim", elevator.Devices}}
	var routes []faultbox.Route
	var simAddrs []string
	var gws []*sim.Gateway
	for _, d := range defs {
		var all []*sim.Sim
		for _, dv := range d.devs {
			m, err := devmap.Parse(dv.Map, d.name)
			if err != nil {
				t.Fatal(err)
			}
			tl, err := timeline.Parse(dv.Timeline, d.name, sim.PointKinds(m))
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
		addr := freeAddr(t)
		srv, err := g.Serve(addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { srv.Stop() })
		routes = append(routes, faultbox.Route{Listen: "127.0.0.1:0", Upstream: addr})
		simAddrs = append(simAddrs, addr)
		gws = append(gws, g)
		L.gws[d.name] = g
	}
	box, err := faultbox.Start(routes, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(box.Close)
	L.box = box
	var simURLs []string
	for i, g := range gws {
		hs := httptest.NewServer(g.Handler(defs[i].name, "test", box.Addr(i)))
		t.Cleanup(hs.Close)
		simURLs = append(simURLs, hs.URL)
		for _, m := range g.Maps("") {
			L.mb[m.Device.ID] = box.Addr(i)
		}
	}
	// fake CMMS behind the tap
	var hits atomic.Int64
	cmms := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(201)
	}))
	t.Cleanup(cmms.Close)
	L.cmmsHits = &hits
	u, _ := url.Parse(cmms.URL)
	L.tap = tap.New(u, 1000)
	tapProxy := httptest.NewServer(L.tap)
	t.Cleanup(tapProxy.Close)
	L.tapProxy = tapProxy.URL
	tapAdmin := httptest.NewServer(L.tap.AdminHandler("test"))
	t.Cleanup(tapAdmin.Close)
	fbAdmin := httptest.NewServer(fbHandler(box))
	t.Cleanup(fbAdmin.Close)

	c := New(&HTTPLab{Sims: simURLs, Faultbox: fbAdmin.URL, Tap: tapAdmin.URL})
	L.ctl = httptest.NewServer(c.Handler("test"))
	t.Cleanup(L.ctl.Close)
	return L
}

// fbHandler is faultbox's control endpoint as evalkit serves it.
func fbHandler(box *faultbox.Box) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /control/link", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Route string        `json:"route"`
			Mode  faultbox.Mode `json:"mode"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		if err := box.SetMode(req.Route, req.Mode); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		w.WriteHeader(200)
	})
	return mux
}

func (L *lab) inject(t *testing.T, body string) (Instance, int, string) {
	t.Helper()
	resp, err := http.Post(L.ctl.URL+"/faults", "application/json", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	var inst Instance
	json.Unmarshal(b, &inst)
	return inst, resp.StatusCode, string(b)
}

func (L *lab) revert(t *testing.T, id string) int {
	t.Helper()
	req, _ := http.NewRequest("DELETE", L.ctl.URL+"/faults/"+id, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func (L *lab) read(t *testing.T, device string, unit uint8, f func(*modbus.ModbusClient) error) error {
	t.Helper()
	cl, err := modbus.NewClient(&modbus.ClientConfiguration{URL: "tcp://" + L.mb[device], Timeout: 500 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if err := cl.Open(); err != nil {
		return err
	}
	defer cl.Close()
	cl.SetUnitId(unit)
	return f(cl)
}

func TestLinkDropCutsTheWholeEndpointAndReverts(t *testing.T) {
	L := startLab(t)
	inst, code, body := L.inject(t, `{"fault":"link_drop","target":{"site":"site-001","device":"elevator-2"},"params":{"mode":"reset"}}`)
	if code != 201 || inst.Layer != "network" || inst.ID == "" {
		t.Fatalf("inject: %d %s", code, body)
	}
	for _, u := range []uint8{1, 2} { // both cars: the gateway is gone
		err := L.read(t, "elevator-1", u, func(c *modbus.ModbusClient) error { _, err := c.ReadRegister(0, modbus.INPUT_REGISTER); return err })
		if err == nil {
			t.Errorf("unit %d answered during link_drop", u)
		}
	}
	if err := L.read(t, "ahu-1", 2, func(c *modbus.ModbusClient) error { _, err := c.ReadRegister(100, modbus.INPUT_REGISTER); return err }); err != nil {
		t.Errorf("ahu-1 on another endpoint went down too: %v", err)
	}
	if code := L.revert(t, inst.ID); code != 204 {
		t.Fatalf("revert: %d", code)
	}
	if err := L.read(t, "elevator-1", 1, func(c *modbus.ModbusClient) error { _, err := c.ReadRegister(0, modbus.INPUT_REGISTER); return err }); err != nil {
		t.Errorf("after revert: %v", err)
	}
	if code := L.revert(t, inst.ID); code != 404 {
		t.Errorf("second revert: %d, want 404", code)
	}
}

func TestByteOrderSwapDefaultsToSwappingWords(t *testing.T) {
	L := startLab(t)
	read32 := func() uint32 {
		var v uint32
		if err := L.read(t, "elevator-1", 1, func(c *modbus.ModbusClient) error {
			r, err := c.ReadRegisters(10, 2, modbus.INPUT_REGISTER)
			v = uint32(r[1])<<16 | uint32(r[0]) // CDAB, as the map says
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return v
	}
	if v := read32(); v != 18234 {
		t.Fatalf("run_hours before: %d", v)
	}
	inst, code, body := L.inject(t, `{"fault":"byte_order_swap","target":{"site":"site-001","device":"elevator-1"}}`)
	if code != 201 || inst.Layer != "device" {
		t.Fatalf("inject: %d %s", code, body)
	}
	if v := read32(); v == 18234 {
		t.Error("run_hours still decodes with the map's order during the swap")
	}
	if _, code, _ := L.inject(t, `{"fault":"byte_order_swap","target":{"site":"site-001","device":"elevator-1"},"params":{"word_order":"CDAB"}}`); code != 400 {
		t.Errorf("second swap on the same device: %d, want 400 (conflict)", code)
	}
	L.revert(t, inst.ID)
	if v := read32(); v != 18234 {
		t.Errorf("run_hours after revert: %d", v)
	}
	if _, code, _ := L.inject(t, `{"fault":"byte_order_swap","target":{"site":"site-001","device":"elevator-1"},"params":{"word_order":"CDAB"}}`); code != 400 {
		t.Errorf("swap to the map's own order: %d, want 400", code)
	}
}

func TestDownstreamLinkLostPicksModeFromLinkHealthKind(t *testing.T) {
	L := startLab(t)
	inst1, code, body := L.inject(t, `{"fault":"downstream_link_lost","target":{"site":"site-001","device":"elevator-1"}}`)
	if code != 201 {
		t.Fatalf("car 1: %d %s", code, body)
	}
	inst2, code, body := L.inject(t, `{"fault":"downstream_link_lost","target":{"site":"site-001","device":"elevator-2"}}`)
	if code != 201 {
		t.Fatalf("car 2: %d %s", code, body)
	}
	if _, code, _ := L.inject(t, `{"fault":"downstream_link_lost","target":{"site":"site-001","device":"ahu-1"}}`); code != 400 {
		t.Errorf("ahu-1 has no link_health: %d, want 400", code)
	}
	if st := L.gws["elevator-sim"].Device("elevator-1").Stats(); st.Faults.Downstream != sim.DownLinkHealthBit {
		t.Errorf("car 1 faults: %+v", st.Faults)
	}
	if st := L.gws["elevator-sim"].Device("elevator-2").Stats(); st.Faults.Downstream != sim.DownCounterFrozen {
		t.Errorf("car 2 faults: %+v", st.Faults)
	}
	var ok bool
	L.read(t, "elevator-1", 1, func(c *modbus.ModbusClient) error { var err error; ok, err = c.ReadDiscreteInput(4); return err })
	if ok {
		t.Error("gw_ctrl_comm_ok true during downstream_link_lost")
	}
	L.revert(t, inst1.ID)
	L.revert(t, inst2.ID)
	L.read(t, "elevator-1", 1, func(c *modbus.ModbusClient) error { var err error; ok, err = c.ReadDiscreteInput(4); return err })
	if !ok {
		t.Error("gw_ctrl_comm_ok false after revert")
	}
}

func TestAlarmStormChattersAndReplaysOnlyThatDevice(t *testing.T) {
	L := startLab(t)
	_, code, _ := L.inject(t, `{"fault":"alarm_storm","target":{"site":"site-001","device":"ahu-1"}}`)
	if code != 400 {
		t.Errorf("storm without target.point: %d, want 400", code)
	}
	inst, code, body := L.inject(t, `{"fault":"alarm_storm","target":{"site":"site-001","device":"ahu-1","point":"freeze_stat"},"params":{"period":"0.5s","replay":5},"duration":"60s"}`)
	if code != 201 || inst.ExpiresAt == nil {
		t.Fatalf("inject: %d %s", code, body)
	}
	st := L.gws["ahu-sim"].Device("ahu-1").Stats()
	if st.Faults.Chatter == nil || st.Faults.Chatter.Point != "freeze_stat" || st.Faults.Chatter.Period != "500ms" {
		t.Errorf("sim chatter: %+v", st.Faults)
	}
	send := func(device string) {
		resp, err := http.Post(L.tapProxy+"/api/v1/alarm-events", "application/json",
			bytes.NewReader([]byte(`{"site":"site-001","device":"`+device+`","state":"active"}`)))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	send("ahu-1")
	send("elevator-1")
	if n := L.cmmsHits.Load(); n != 1+5+1 {
		t.Errorf("CMMS got %d, want 1 + 5 replays for ahu-1, 1 for elevator-1", n)
	}
	if code := L.revert(t, inst.ID); code != 204 {
		t.Fatal(code)
	}
	send("ahu-1")
	if n := L.cmmsHits.Load(); n != 8 {
		t.Errorf("after revert CMMS got %d, want 8 (no more replays)", n)
	}
	if st := L.gws["ahu-sim"].Device("ahu-1").Stats(); st.Faults.Chatter != nil {
		t.Error("chatter still on after revert")
	}
}

func TestFaultsOnOneDeviceLayerWithoutClobbering(t *testing.T) {
	L := startLab(t)
	a, _, _ := L.inject(t, `{"fault":"byte_order_swap","target":{"site":"site-001","device":"elevator-1"}}`)
	b, _, _ := L.inject(t, `{"fault":"alarm_storm","target":{"site":"site-001","device":"elevator-1","point":"alarm_button"},"params":{"replay":0}}`)
	f := L.gws["elevator-sim"].Device("elevator-1").Stats().Faults
	if f.WordOrder != "ABCD" || f.Chatter == nil {
		t.Fatalf("both faults should be on: %+v", f)
	}
	L.revert(t, a.ID)
	f = L.gws["elevator-sim"].Device("elevator-1").Stats().Faults
	if f.WordOrder != "" || f.Chatter == nil {
		t.Errorf("reverting the swap must leave the chatter: %+v", f)
	}
	L.revert(t, b.ID)
}

func TestDurationExpiresTheFault(t *testing.T) {
	L := startLab(t)
	_, code, _ := L.inject(t, `{"fault":"link_drop","target":{"site":"site-001","device":"ahu-1"},"duration":"200ms"}`)
	if code != 201 {
		t.Fatal(code)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		var list []Instance
		resp, _ := http.Get(L.ctl.URL + "/faults")
		json.NewDecoder(resp.Body).Decode(&list)
		resp.Body.Close()
		if len(list) == 0 {
			if err := L.read(t, "ahu-1", 2, func(c *modbus.ModbusClient) error { _, err := c.ReadRegister(100, modbus.INPUT_REGISTER); return err }); err != nil {
				t.Errorf("expired, but ahu-1 still unreachable: %v", err)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("fault did not expire")
}

func TestBadRequestsAre400(t *testing.T) {
	L := startLab(t)
	for _, body := range []string{
		`{"fault":"meteor","target":{"site":"site-001","device":"ahu-1"}}`,
		`{"fault":"link_drop","target":{"site":"site-001"}}`,
		`{"fault":"link_drop","target":{"site":"site-001","device":"ahu-9"}}`,
		`{"fault":"link_drop","target":{"site":"site-001","device":"ahu-1"},"params":{"mode":"sideways"}}`,
		`{"fault":"link_drop","target":{"site":"site-001","device":"ahu-1"},"duration":"1h"}`,
		`{"fault":"link_drop","target":{"site":"site-001","device":"ahu-1"},"surprise":1}`,
	} {
		if _, code, msg := L.inject(t, body); code != 400 {
			t.Errorf("%s: %d %s", body, code, msg)
		}
	}
	var list []Instance
	resp, _ := http.Get(L.ctl.URL + "/faults")
	json.NewDecoder(resp.Body).Decode(&list)
	resp.Body.Close()
	if len(list) != 0 {
		t.Errorf("rejected requests left faults: %+v", list)
	}
}
