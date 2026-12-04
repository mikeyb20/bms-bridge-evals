// Package scenario defines eval scenarios and the common checks every run
// gets. A scenario talks to the stack only through public interfaces
// (design/13): the bridge status API, the CMMS API, faultbox, webhook-tap,
// sim control, and `bridge validate` in a throwaway container.
package scenario

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/mikeyb20/bms-bridge-evals/harness/internal/api"
	"github.com/mikeyb20/bms-bridge-evals/harness/internal/mapdiff"
	"github.com/mikeyb20/bms-bridge-evals/harness/internal/stack"
	"github.com/mikeyb20/bms-bridge-evals/harness/internal/wait"
)

// Site is the only site in the v1 eval stack.
const Site = "site-001"

// Target is one Modbus endpoint in the eval stack: a faultbox route to one
// sim, and the devices behind it. A link fault hits the endpoint, so every
// device behind it goes down together and the bridge must raise one
// endpoint-level comm loss (_link), not one per device (design/15 S2).
type Target struct {
	Endpoint string   // endpoint id, e.g. ahu-1 or elevator-gw
	Devices  []string // device ids behind it
	Sim      string   // compose service
	Route    string   // faultbox listen address
}

// Targets are the eval endpoints. Scenarios that may hit either pick one
// from the seed (design/13: randomize the target so the bridge can't
// special-case a known scenario).
var Targets = []Target{
	{Endpoint: "ahu-1", Devices: []string{"ahu-1"}, Sim: "ahu-sim", Route: ":1502"},
	{Endpoint: "elevator-gw", Devices: []string{"elevator-1", "elevator-2"}, Sim: "elevator-sim", Route: ":1503"},
}

// AllDevices lists every device id in Targets.
func AllDevices() []string {
	var out []string
	for _, t := range Targets {
		out = append(out, t.Devices...)
	}
	return out
}

// Timing comes from the eval config in use (sites/eval, eval-bridge.yaml).
// If those files change, these must change with them; TestTimingMatchesConfig
// checks it.
type Timing struct {
	Poll           time.Duration // device poll interval
	CommLossCycles int
	DeviceTimeout  time.Duration
	Webhook        time.Duration // notify budget: first try + a couple of backoffs
	Interval       time.Duration // how often assertions re-check
}

// EvalTiming is the compressed timing in sites/eval and eval-bridge.yaml.
var EvalTiming = Timing{Poll: time.Second, CommLossCycles: 3, DeviceTimeout: time.Second, Webhook: 5 * time.Second, Interval: 250 * time.Millisecond}

// CommLossBudget: comm loss after N failed cycles (each up to poll +
// timeout), then the standard on_delay + 3 x poll + webhook budget.
func (t Timing) CommLossBudget() time.Duration {
	detect := time.Duration(t.CommLossCycles) * (t.Poll + t.DeviceTimeout)
	return wait.Budget(detect, t.Poll, t.Webhook)
}

// Env is what a scenario gets.
type Env struct {
	Seed     int64
	Rand     *rand.Rand
	Stack    *stack.Stack
	Bridge   *api.Client
	CMMS     *api.Client
	Faultbox *api.Client
	Tap      *api.Client
	Sims     map[string]*api.Client // by compose service
	Timing   Timing
	Log      func(format string, a ...any)
	SitesDir string // host path of the site files the bridge loaded
}

// Scenario is one eval.
type Scenario struct {
	Name string
	ACs  []string
	// NoBridge starts the stack without the bridge process (pre-flight).
	NoBridge bool
	// Run does the scenario's own steps; the common checks run around it.
	Run func(ctx context.Context, e *Env) error
}

// Fail formats a failure that names the AC, as M-09 requires.
func Fail(ac, format string, a ...any) error {
	return fmt.Errorf("%s: %s", ac, fmt.Sprintf(format, a...))
}

// Baseline: every device up, 0 open WOs, and the sims' maps agree with the
// site files (AC-07). Returns the bridge's boot_id.
func Baseline(ctx context.Context, e *Env) (string, error) {
	if err := MapAgreement(ctx, e); err != nil {
		return "", err
	}
	var boot string
	err := wait.Within(ctx, e.Timing.CommLossBudget(), e.Timing.Interval, "baseline: all devices up", func(ctx context.Context) (bool, string) {
		var st api.Status
		if err := e.Bridge.GetJSON(ctx, "/status", &st); err != nil {
			return false, err.Error()
		}
		boot = st.BootID
		for _, id := range AllDevices() {
			d, ok := st.Device(Site + "/" + id)
			if !ok {
				return false, id + " missing from /status"
			}
			if d.Link != "up" {
				return false, id + " link " + d.Link
			}
		}
		return true, ""
	})
	if err != nil {
		return "", err
	}
	wos, err := api.OpenWorkOrders(ctx, e.CMMS, Site)
	if err != nil {
		return "", err
	}
	if len(wos) != 0 {
		return "", fmt.Errorf("baseline: %d open work orders before any fault: %s", len(wos), describe(wos))
	}
	return boot, nil
}

// MapAgreement diffs every device each sim publishes (GET /maps) against
// the site file the bridge loaded (AC-07), and checks the two sides list
// the same devices.
func MapAgreement(ctx context.Context, e *Env) error {
	for _, t := range Targets {
		c := e.Sims[t.Sim]
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, c.Base+"/maps", nil)
		resp, err := c.HTTP.Do(req)
		if err != nil {
			return Fail("AC-07", "%s /maps: %v", t.Sim, err)
		}
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		var maps []json.RawMessage
		if err := json.Unmarshal(b, &maps); err != nil {
			return Fail("AC-07", "%s /maps: %v", t.Sim, err)
		}
		served := map[string]bool{}
		for _, raw := range maps {
			sim, err := mapdiff.ParseJSON(raw)
			if err != nil {
				return Fail("AC-07", "%s /maps: %v", t.Sim, err)
			}
			id := sim.Device.ID
			served[id] = true
			if sim.EndpointID() != t.Endpoint {
				return Fail("AC-07", "%s serves %s on endpoint %s, harness expects %s", t.Sim, id, sim.EndpointID(), t.Endpoint)
			}
			site, err := readSite(e.SitesDir, id)
			if err != nil {
				return Fail("AC-07", "%v", err)
			}
			if d := mapdiff.Diff(sim, site); len(d) > 0 {
				return Fail("AC-07", "%s map disagrees with the bridge's site file:\n  %s", id, strings.Join(d, "\n  "))
			}
		}
		for _, id := range t.Devices {
			if !served[id] {
				return Fail("AC-07", "%s does not serve %s", t.Sim, id)
			}
		}
		if len(served) != len(t.Devices) {
			return Fail("AC-07", "%s serves %d devices, harness expects %v", t.Sim, len(served), t.Devices)
		}
	}
	return nil
}

// NoWrites (AC-01): faultbox saw only read function codes on every route,
// and no sim refused a write. Runs at the end of every scenario.
func NoWrites(ctx context.Context, e *Env) error {
	routes, err := api.FaultboxStats(ctx, e.Faultbox)
	if err != nil {
		return Fail("AC-01", "faultbox /stats: %v", err)
	}
	for _, r := range routes {
		var bad []string
		for fc, n := range r.FramesByFC {
			switch fc {
			case "01", "02", "03", "04":
			default:
				bad = append(bad, fmt.Sprintf("FC %s x%d", fc, n))
			}
		}
		sort.Strings(bad)
		if r.WriteFrames != 0 || len(bad) > 0 {
			return Fail("AC-01", "faultbox route %s saw non-read frames: %s (write_frames %d)", r.Listen, strings.Join(bad, ", "), r.WriteFrames)
		}
	}
	return nil
}

func describe(wos []api.WorkOrder) string {
	var s []string
	for _, w := range wos {
		s = append(s, fmt.Sprintf("#%d %s %s/%s %s", w.ID, w.Status, w.Point, w.AlarmType, w.Priority))
	}
	return strings.Join(s, "; ")
}
