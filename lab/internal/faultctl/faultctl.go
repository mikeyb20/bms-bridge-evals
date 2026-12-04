// Package faultctl is the public fault API (contracts/faultctl.openapi.yaml
// v0.1.1): one place that turns "drop ahu-1's link for 90 s" into the right
// calls on faultbox, the sims and webhook-tap, keeps track of what is
// active, and undoes it.
//
// Every fault declares its injection layer (design/09):
//
//	link_drop             network    faultbox route -> reset | blackhole
//	byte_order_swap       device     sim serves 32-bit values in another word order
//	downstream_link_lost  device     sim freezes, link_health bit drops or heartbeat stops
//	alarm_storm           device     sim chatters one bool point, and webhook-tap
//	                                 replays each of that device's deliveries
//
// The bridge never calls faultctl and has no idea it exists. Evals, the demo
// and the fault-lab panel all use this same API.
package faultctl

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// Target names what a fault hits.
type Target struct {
	Site   string `json:"site"`
	Device string `json:"device"`
	Point  string `json:"point,omitempty"`
}

// Request is POST /faults.
type Request struct {
	Fault    string          `json:"fault"`
	Target   Target          `json:"target"`
	Params   json.RawMessage `json:"params,omitempty"`
	Duration string          `json:"duration,omitempty"`
}

// Instance is an active fault.
type Instance struct {
	ID        string          `json:"id"`
	Fault     string          `json:"fault"`
	Target    Target          `json:"target"`
	Layer     string          `json:"layer"`
	Params    json.RawMessage `json:"params,omitempty"`
	StartedAt time.Time       `json:"started_at"`
	ExpiresAt *time.Time      `json:"expires_at"`

	undo  func(context.Context) error
	timer *time.Timer
}

// Fault is one kind of fault (design/09's interface, minus the params
// schema, which lives in the contract).
type Fault interface {
	Name() string
	Layer() string
	// Apply injects the fault and returns how to undo it. It must check
	// everything it can before changing anything.
	Apply(ctx context.Context, c *Controller, t Target, params json.RawMessage) (undo func(context.Context) error, err error)
}

// ErrBadRequest marks a client error (unknown fault, bad params, conflict).
type ErrBadRequest struct{ Msg string }

func (e ErrBadRequest) Error() string { return e.Msg }

func bad(format string, a ...any) error { return ErrBadRequest{fmt.Sprintf(format, a...)} }

// Controller holds the active faults and the lab it drives.
type Controller struct {
	Lab    Lab
	now    func() time.Time
	faults map[string]Fault

	mu     sync.Mutex
	active map[string]*Instance
	seq    int
	// claims stops two faults fighting over one knob: key -> instance id.
	claims map[string]string
	layers layered
}

// New returns a controller with the v1 faults registered.
func New(lab Lab) *Controller {
	c := &Controller{Lab: lab, now: time.Now, faults: map[string]Fault{}, active: map[string]*Instance{}, claims: map[string]string{}}
	for _, f := range []Fault{linkDrop{}, byteOrderSwap{}, downstreamLinkLost{}, alarmStorm{}} {
		c.faults[f.Name()] = f
	}
	return c
}

// Names lists the registered faults.
func (c *Controller) Names() []string {
	var out []string
	for n := range c.faults {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// claim reserves knobs for instance id; all or none.
func (c *Controller) claim(id string, keys ...string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, k := range keys {
		if other, ok := c.claims[k]; ok {
			return bad("%s is already faulted by %s; delete that first", k, other)
		}
	}
	for _, k := range keys {
		c.claims[k] = id
	}
	return nil
}

func (c *Controller) release(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, v := range c.claims {
		if v == id {
			delete(c.claims, k)
		}
	}
}

// Inject applies a fault.
func (c *Controller) Inject(ctx context.Context, req Request) (*Instance, error) {
	f, ok := c.faults[req.Fault]
	if !ok {
		return nil, bad("unknown fault %q (have %s)", req.Fault, strings.Join(c.Names(), ", "))
	}
	if req.Target.Site == "" || req.Target.Device == "" {
		return nil, bad("target.site and target.device are required")
	}
	var dur time.Duration
	if req.Duration != "" {
		d, err := parseDuration(req.Duration)
		if err != nil || d <= 0 {
			return nil, bad("duration %q: want e.g. 90s, 500ms, 2m", req.Duration)
		}
		dur = d
	}
	c.mu.Lock()
	c.seq++
	id := fmt.Sprintf("f%d", c.seq)
	c.mu.Unlock()
	ctx = withInstanceID(ctx, id)
	undo, err := f.Apply(ctx, c, req.Target, req.Params)
	if err != nil {
		c.release(id)
		return nil, err
	}
	inst := &Instance{ID: id, Fault: req.Fault, Target: req.Target, Layer: f.Layer(), Params: req.Params, StartedAt: c.now().UTC(), undo: undo}
	if dur > 0 {
		exp := inst.StartedAt.Add(dur)
		inst.ExpiresAt = &exp
		inst.timer = time.AfterFunc(dur, func() { c.Revert(context.Background(), id) })
	}
	c.mu.Lock()
	c.active[id] = inst
	c.mu.Unlock()
	return inst, nil
}

// Revert undoes one fault. It reports false if no such fault is active. If
// undoing fails the fault stays listed.
func (c *Controller) Revert(ctx context.Context, id string) (bool, error) {
	c.mu.Lock()
	inst, ok := c.active[id]
	delete(c.active, id)
	c.mu.Unlock()
	if !ok {
		return false, nil
	}
	if inst.timer != nil {
		inst.timer.Stop()
	}
	if err := inst.undo(ctx); err != nil {
		// Still (possibly) on: keep it listed so the caller sees it and can
		// try again, rather than believing the lab is clean.
		c.mu.Lock()
		c.active[id] = inst
		c.mu.Unlock()
		return true, err
	}
	c.release(id)
	return true, nil
}

// List returns active faults, oldest first.
func (c *Controller) List() []*Instance {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]*Instance, 0, len(c.active))
	for _, i := range c.active {
		out = append(out, i)
	}
	sort.Slice(out, func(a, b int) bool {
		return out[a].StartedAt.Before(out[b].StartedAt) || (out[a].StartedAt.Equal(out[b].StartedAt) && out[a].ID < out[b].ID)
	})
	return out
}

// parseDuration accepts the contract's pattern ^[0-9]+(ms|s|m)$.
func parseDuration(s string) (time.Duration, error) {
	n := strings.TrimRight(s, "ms")
	if n == "" || strings.Trim(n, "0123456789") != "" {
		return 0, fmt.Errorf("bad duration")
	}
	unit := s[len(n):]
	if unit != "ms" && unit != "s" && unit != "m" {
		return 0, fmt.Errorf("bad duration")
	}
	return time.ParseDuration(s)
}

type ctxKey struct{}

func withInstanceID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, ctxKey{}, id)
}

func instanceID(ctx context.Context) string {
	id, _ := ctx.Value(ctxKey{}).(string)
	return id
}
