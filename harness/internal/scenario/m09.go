package scenario

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mikeyb20/bms-bridge-evals/harness/internal/api"
	"github.com/mikeyb20/bms-bridge-evals/harness/internal/wait"
)

// All is every scenario, in run order.
var All = []Scenario{Preflight, LinkDrop, EventOnly, NoWrite}

// ByName finds a scenario.
func ByName(name string) (Scenario, bool) {
	for _, s := range All {
		if s.Name == name {
			return s, true
		}
	}
	return Scenario{}, false
}

// LinkDrop (AC-25): drop one endpoint's link for 90 s. Target endpoint and
// drop mode (reset = RST, blackhole = silence) come from the seed. The
// elevator endpoint is a gateway with two cars, so that draw also checks
// the rollup: one _link WO for the endpoint, none per car (design/15 S2).
var LinkDrop = Scenario{
	Name: "link-drop",
	ACs:  []string{"AC-25", "AC-01", "AC-07"},
	Run: func(ctx context.Context, e *Env) error {
		const outage = 90 * time.Second
		t := Targets[e.Rand.Intn(len(Targets))]
		mode := []string{"reset", "blackhole"}[e.Rand.Intn(2)]
		e.Log("link-drop: endpoint %s %v via faultbox %s, mode %s, %s", t.Endpoint, t.Devices, t.Route, mode, outage)

		boot, err := Baseline(ctx, e)
		if err != nil {
			return err
		}
		start := time.Now()
		if err := api.SetLink(ctx, e.Faultbox, t.Route, mode); err != nil {
			return fmt.Errorf("inject: %w", err)
		}
		reverted := false
		defer func() {
			if !reverted {
				api.SetLink(context.Background(), e.Faultbox, t.Route, "pass")
			}
		}()

		linkPoint := t.Endpoint + "/_link"
		onlyLinkWO := func(ctx context.Context) (bool, string) {
			wos, err := api.OpenWorkOrders(ctx, e.CMMS, Site)
			if err != nil {
				return false, err.Error()
			}
			if len(wos) != 1 || wos[0].Point != linkPoint || wos[0].AlarmType != "comm_loss" {
				return false, fmt.Sprintf("%d open WOs: %s", len(wos), describe(wos))
			}
			return true, ""
		}
		if err := wait.Within(ctx, e.Timing.CommLossBudget(), e.Timing.Interval,
			"AC-25: exactly 1 open WO ("+Site+", "+linkPoint+", comm_loss)", onlyLinkWO); err != nil {
			return err
		}
		if err := wait.Within(ctx, e.Timing.CommLossBudget(), e.Timing.Interval, "AC-25: /status shows "+strings.Join(t.Devices, ", ")+" down", linkIs(e, t.Devices, "down")); err != nil {
			return err
		}
		// For the rest of the outage: still exactly that 1 WO (no point or
		// device WOs leak through suppression).
		if rest := outage - time.Since(start); rest > 0 {
			if err := wait.Holds(ctx, rest, time.Second, "AC-25: only the _link WO during the outage", onlyLinkWO); err != nil {
				return err
			}
		}
		if err := api.SetLink(ctx, e.Faultbox, t.Route, "pass"); err != nil {
			return fmt.Errorf("revert: %w", err)
		}
		reverted = true
		if err := wait.Within(ctx, 30*time.Second, e.Timing.Interval, "AC-25: /status shows "+strings.Join(t.Devices, ", ")+" up within 30 s of revert", linkIs(e, t.Devices, "up")); err != nil {
			return err
		}
		// No new WOs after recovery; the bridge never restarted.
		all, err := api.AllWorkOrders(ctx, e.CMMS, Site)
		if err != nil {
			return err
		}
		if len(all) != 1 {
			return Fail("AC-25", "want 1 work order in total for the run, got %d: %s", len(all), describe(all))
		}
		var st api.Status
		if err := e.Bridge.GetJSON(ctx, "/status", &st); err != nil {
			return err
		}
		if st.BootID != boot {
			return Fail("AC-25", "bridge restarted during the link drop (boot_id %s -> %s)", boot, st.BootID)
		}
		return nil
	},
}

// linkIs holds when every one of devices shows link want in /status.
func linkIs(e *Env, devices []string, want string) wait.Cond {
	return func(ctx context.Context) (bool, string) {
		var st api.Status
		if err := e.Bridge.GetJSON(ctx, "/status", &st); err != nil {
			return false, err.Error()
		}
		ok := true
		var obs []string
		for _, id := range devices {
			d, found := st.Device(Site + "/" + id)
			if !found {
				return false, id + " missing from /status"
			}
			ok = ok && d.Link == want
			obs = append(obs, id+": link "+d.Link+", quality "+d.Quality)
		}
		return ok, strings.Join(obs, "; ")
	}
}

// EventOnly (AC-24): fire service Phase I is an event, never a work order.
var EventOnly = Scenario{
	Name: "event-only",
	ACs:  []string{"AC-24", "AC-01", "AC-07"},
	Run: func(ctx context.Context, e *Env) error {
		if _, err := Baseline(ctx, e); err != nil {
			return err
		}
		sim := e.Sims["elevator-sim"]
		// Recall to the main landing: Phase I, car parked at G, doors open.
		if err := sim.PostJSON(ctx, "/control/set?device=elevator-1", map[string]any{"values": map[string]any{
			"mode": 2, "fire_recall": 1, "car_position": 1, "direction": 0, "running": false, "in_door_zone": true, "door_state": 2,
		}}, nil); err != nil {
			return fmt.Errorf("drive fire service: %w", err)
		}
		budget := wait.Budget(time.Second, e.Timing.Poll, e.Timing.Webhook) // on_delay 1s in sites/eval
		fireEvents := func(ctx context.Context) (int, string, error) {
			evs, err := api.Events(ctx, e.CMMS, Site)
			if err != nil {
				return 0, "", err
			}
			n := 0
			var seen []string
			for _, ev := range evs {
				seen = append(seen, ev.Device+"/"+ev.Point+" "+ev.EventType)
				if ev.Device == "elevator-1" && ev.EventType == "fire_service_phase_1" && (ev.State == nil || *ev.State == "active") {
					n++
				}
			}
			return n, strings.Join(seen, "; "), nil
		}
		if err := wait.Within(ctx, budget, e.Timing.Interval, "AC-24: 1 fire_service_phase_1 event in GET /api/v1/events", func(ctx context.Context) (bool, string) {
			n, seen, err := fireEvents(ctx)
			if err != nil {
				return false, err.Error()
			}
			return n == 1, fmt.Sprintf("%d matching events; all events: [%s]", n, seen)
		}); err != nil {
			return err
		}
		// Hold: still exactly 1 event and 0 work orders while Phase I stays on.
		return wait.Holds(ctx, 3*budget, time.Second, "AC-24: 0 WOs and exactly 1 event during fire service", func(ctx context.Context) (bool, string) {
			wos, err := api.AllWorkOrders(ctx, e.CMMS, Site)
			if err != nil {
				return false, err.Error()
			}
			if len(wos) != 0 {
				return false, fmt.Sprintf("%d work orders: %s", len(wos), describe(wos))
			}
			n, seen, err := fireEvents(ctx)
			if err != nil {
				return false, err.Error()
			}
			return n == 1, fmt.Sprintf("%d matching events: [%s]", n, seen)
		})
	},
}

// NoWrite (AC-01): a steady run with both devices polled; the common
// end-of-run check asserts faultbox saw only FC 01-04. Every other scenario
// runs the same check, so a write anywhere in a full run is caught.
var NoWrite = Scenario{
	Name: "no-write",
	ACs:  []string{"AC-01", "AC-07"},
	Run: func(ctx context.Context, e *Env) error {
		if _, err := Baseline(ctx, e); err != nil {
			return err
		}
		// Wait until both routes have carried real polling traffic, so "no
		// writes" is a statement about a working bridge, not an idle one.
		if err := wait.Within(ctx, 20*e.Timing.Poll, e.Timing.Interval, "AC-01: >= 10 read frames on every route", func(ctx context.Context) (bool, string) {
			routes, err := api.FaultboxStats(ctx, e.Faultbox)
			if err != nil {
				return false, err.Error()
			}
			var obs []string
			ok := len(routes) == len(Targets)
			for _, r := range routes {
				reads := r.FramesByFC["01"] + r.FramesByFC["02"] + r.FramesByFC["03"] + r.FramesByFC["04"]
				obs = append(obs, fmt.Sprintf("%s: %d reads", r.Listen, reads))
				ok = ok && reads >= 10
			}
			return ok, strings.Join(obs, ", ")
		}); err != nil {
			return err
		}
		return NoWrites(ctx, e)
	},
}

// Preflight (AC-40): `bridge validate` exits 0 on the eval site files with a
// read plan per endpoint, non-zero on each seeded broken dir, and opens no
// sockets (faultbox sees 0 connections; the bridge process is not running).
var Preflight = Scenario{
	Name:     "preflight",
	ACs:      []string{"AC-40"},
	NoBridge: true,
	Run: func(ctx context.Context, e *Env) error {
		out, code, err := e.Stack.Exec(ctx, "bridge", "validate", "--config", "/etc/bms-bridge/sites")
		if err != nil {
			return err
		}
		if code != 0 {
			return Fail("AC-40", "validate on the eval site files exited %d:\n%s", code, out)
		}
		for _, t := range Targets {
			if !strings.Contains(out, t.Endpoint) {
				return Fail("AC-40", "validate output has no read plan for endpoint %s:\n%s", t.Endpoint, out)
			}
		}
		for _, dir := range []string{"bad-address", "unknown-rule-point", "shared-address"} {
			out, code, err := e.Stack.Exec(ctx, "bridge", "validate", "--config", "/preflight/"+dir)
			if err != nil {
				return err
			}
			if code == 0 {
				return Fail("AC-40", "validate exited 0 on seeded broken dir %s:\n%s", dir, out)
			}
			e.Log("preflight: %s -> exit %d", dir, code)
		}
		routes, err := api.FaultboxStats(ctx, e.Faultbox)
		if err != nil {
			return err
		}
		for _, r := range routes {
			if r.ConnsTotal != 0 || r.ResetConns != 0 || r.BlackholedCn != 0 {
				return Fail("AC-40", "faultbox route %s saw %d connections during validate; validate must open no sockets", r.Listen, r.ConnsTotal+r.ResetConns+r.BlackholedCn)
			}
		}
		return nil
	},
}
