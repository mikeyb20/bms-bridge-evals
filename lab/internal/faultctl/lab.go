package faultctl

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"sync"

	"github.com/mikeyb20/bms-bridge-evals/lab/internal/devmap"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/sim"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/tap"
)

// Lab is what faultctl drives. HTTPLab is the real one; it talks to each
// component's internal control API.
type Lab interface {
	// Device finds a device by site and id.
	Device(ctx context.Context, site, id string) (*Device, error)
	SetLink(ctx context.Context, route, mode string) error
	SetSimFaults(ctx context.Context, d *Device, f sim.Faults) error
	SetTapRules(ctx context.Context, rules []tap.Rule) error
}

// Device is a device as a sim publishes it, plus where to reach it.
type Device struct {
	Map    devmap.Map
	SimURL string // sim HTTP base
	Route  string // faultbox listen address of its endpoint, e.g. ":1502"
}

// HTTPLab drives the components over HTTP.
type HTTPLab struct {
	Sims     []string // sim HTTP bases, e.g. http://ahu-sim:8080
	Faultbox string
	Tap      string
	HTTP     *http.Client
}

func (l *HTTPLab) client() *http.Client {
	if l.HTTP != nil {
		return l.HTTP
	}
	return http.DefaultClient
}

// Device asks every sim for its maps. Asked each time, not cached: a sim
// restart must not leave faultctl pointing at stale state.
func (l *HTTPLab) Device(ctx context.Context, site, id string) (*Device, error) {
	var seen []string
	for _, base := range l.Sims {
		var maps []devmap.Map
		if err := l.do(ctx, http.MethodGet, base+"/maps", nil, &maps); err != nil {
			return nil, fmt.Errorf("sim %s: %w", base, err)
		}
		for _, m := range maps {
			seen = append(seen, m.Device.Site+"/"+m.Device.ID)
			if m.Device.Site != site || m.Device.ID != id {
				continue
			}
			_, port, err := net.SplitHostPort(m.Device.Endpoint.Address)
			if err != nil {
				return nil, fmt.Errorf("%s/%s: endpoint address %q: %w", site, id, m.Device.Endpoint.Address, err)
			}
			return &Device{Map: m, SimURL: base, Route: ":" + port}, nil
		}
	}
	sort.Strings(seen)
	return nil, bad("no device %s/%s in the lab (have %v)", site, id, seen)
}

func (l *HTTPLab) SetLink(ctx context.Context, route, mode string) error {
	return l.do(ctx, http.MethodPost, l.Faultbox+"/control/link", map[string]string{"route": route, "mode": mode}, nil)
}

func (l *HTTPLab) SetSimFaults(ctx context.Context, d *Device, f sim.Faults) error {
	return l.do(ctx, http.MethodPut, d.SimURL+"/control/faults?device="+url.QueryEscape(d.Map.Device.ID), f, nil)
}

func (l *HTTPLab) SetTapRules(ctx context.Context, rules []tap.Rule) error {
	if rules == nil {
		rules = []tap.Rule{}
	}
	return l.do(ctx, http.MethodPut, l.Tap+"/control/rules", rules, nil)
}

func (l *HTTPLab) do(ctx context.Context, method, u string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := l.client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		if resp.StatusCode == http.StatusBadRequest {
			return bad("%s %s: %s", method, u, bytes.TrimSpace(b))
		}
		return fmt.Errorf("%s %s: %d %s", method, u, resp.StatusCode, bytes.TrimSpace(b))
	}
	if out != nil {
		return json.NewDecoder(resp.Body).Decode(out)
	}
	return nil
}

// layered keeps the combined device faults and tap rules that the active
// instances want, so applying or undoing one never wipes another's.
type layered struct {
	mu   sync.Mutex
	sims map[string]map[string]sim.Faults // device key -> instance id -> its part
	devs map[string]*Device
	tap  map[string][]tap.Rule // instance id -> rules
}

func (l *layered) init() {
	if l.sims == nil {
		l.sims, l.devs, l.tap = map[string]map[string]sim.Faults{}, map[string]*Device{}, map[string][]tap.Rule{}
	}
}

func devKey(d *Device) string { return d.Map.Device.Site + "/" + d.Map.Device.ID }

// merge combines parts; claims guarantee no two parts set the same field.
func merge(parts map[string]sim.Faults) sim.Faults {
	var f sim.Faults
	ids := make([]string, 0, len(parts))
	for id := range parts {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		p := parts[id]
		if p.WordOrder != "" {
			f.WordOrder = p.WordOrder
		}
		if p.Chatter != nil {
			f.Chatter = p.Chatter
		}
		if p.Downstream != "" {
			f.Downstream = p.Downstream
		}
		f.Silent = f.Silent || p.Silent
	}
	return f
}

func (c *Controller) setSimPart(ctx context.Context, d *Device, id string, part *sim.Faults) error {
	c.layers.mu.Lock()
	c.layers.init()
	k := devKey(d)
	if c.layers.sims[k] == nil {
		c.layers.sims[k] = map[string]sim.Faults{}
	}
	if part == nil {
		delete(c.layers.sims[k], id)
	} else {
		c.layers.sims[k][id] = *part
	}
	f := merge(c.layers.sims[k])
	c.layers.mu.Unlock()
	return c.Lab.SetSimFaults(ctx, d, f)
}

func (c *Controller) setTapPart(ctx context.Context, id string, rules []tap.Rule) error {
	c.layers.mu.Lock()
	c.layers.init()
	if rules == nil {
		delete(c.layers.tap, id)
	} else {
		c.layers.tap[id] = rules
	}
	ids := make([]string, 0, len(c.layers.tap))
	for k := range c.layers.tap {
		ids = append(ids, k)
	}
	sort.Strings(ids)
	var all []tap.Rule
	for _, k := range ids {
		all = append(all, c.layers.tap[k]...)
	}
	c.layers.mu.Unlock()
	return c.Lab.SetTapRules(ctx, all)
}
