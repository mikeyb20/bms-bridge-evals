package faultctl

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/mikeyb20/bms-bridge-evals/lab/internal/codec"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/sim"
	"github.com/mikeyb20/bms-bridge-evals/lab/internal/tap"
)

// decodeParams decodes params strictly into v ("" or null = defaults).
func decodeParams(raw json.RawMessage, v any) error {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return bad("params: %v", err)
	}
	return nil
}

// --- link_drop (network) ---------------------------------------------------

// linkDrop cuts the device's endpoint at faultbox. Every device behind that
// endpoint goes with it, as when a real gateway reboots (design/15 S2).
type linkDrop struct{}

func (linkDrop) Name() string  { return "link_drop" }
func (linkDrop) Layer() string { return "network" }

func (linkDrop) Apply(ctx context.Context, c *Controller, t Target, raw json.RawMessage) (func(context.Context) error, error) {
	p := struct {
		Mode string `json:"mode"`
	}{Mode: "reset"}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	if p.Mode != "reset" && p.Mode != "blackhole" {
		return nil, bad("link_drop: mode %q is not reset|blackhole", p.Mode)
	}
	d, err := c.Lab.Device(ctx, t.Site, t.Device)
	if err != nil {
		return nil, err
	}
	id := instanceID(ctx)
	if err := c.claim(id, "link "+d.Route); err != nil {
		return nil, err
	}
	if err := c.Lab.SetLink(ctx, d.Route, p.Mode); err != nil {
		return nil, err
	}
	return func(ctx context.Context) error { return c.Lab.SetLink(ctx, d.Route, "pass") }, nil
}

// --- byte_order_swap (device) ---------------------------------------------

// byteOrderSwap makes the sim serve 32-bit values in another word order
// while its published map stays the same.
type byteOrderSwap struct{}

func (byteOrderSwap) Name() string  { return "byte_order_swap" }
func (byteOrderSwap) Layer() string { return "device" }

func (byteOrderSwap) Apply(ctx context.Context, c *Controller, t Target, raw json.RawMessage) (func(context.Context) error, error) {
	var p struct {
		WordOrder string `json:"word_order"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	d, err := c.Lab.Device(ctx, t.Site, t.Device)
	if err != nil {
		return nil, err
	}
	own := codec.OrderOf(d.Map.Device.Encoding)
	want := own
	want.WordLittle = !own.WordLittle // default: swap the words, keep bytes
	if p.WordOrder != "" {
		o, err := codec.ParseOrder(p.WordOrder)
		if err != nil {
			return nil, bad("byte_order_swap: %v", err)
		}
		if o == own {
			return nil, bad("byte_order_swap: %s already serves %s; that would change nothing", t.Device, own)
		}
		want = o
	}
	if !has32bit(d) {
		return nil, bad("byte_order_swap: %s has no 32-bit points, so a word swap can't show", t.Device)
	}
	return simPart(ctx, c, d, "word order", sim.Faults{WordOrder: want.String()})
}

func has32bit(d *Device) bool {
	for _, p := range d.Map.Points {
		if p.Regs() == 2 {
			return true
		}
	}
	return false
}

// --- downstream_link_lost (device) -----------------------------------------

// downstreamLinkLost: the gateway answers, the controller behind it is gone.
type downstreamLinkLost struct{}

func (downstreamLinkLost) Name() string  { return "downstream_link_lost" }
func (downstreamLinkLost) Layer() string { return "device" }

func (downstreamLinkLost) Apply(ctx context.Context, c *Controller, t Target, raw json.RawMessage) (func(context.Context) error, error) {
	var p struct {
		Mode string `json:"mode"`
	}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	d, err := c.Lab.Device(ctx, t.Site, t.Device)
	if err != nil {
		return nil, err
	}
	lh := d.Map.LinkHealth
	if lh == nil {
		return nil, bad("downstream_link_lost: %s has no link_health point", t.Device)
	}
	natural := map[string]string{"bit": sim.DownLinkHealthBit, "counter": sim.DownCounterFrozen}[lh.Kind]
	if p.Mode == "" {
		p.Mode = natural
	}
	if p.Mode != natural {
		return nil, bad("downstream_link_lost: %s's link_health is a %s, so mode must be %s", t.Device, lh.Kind, natural)
	}
	return simPart(ctx, c, d, "values", sim.Faults{Downstream: p.Mode})
}

// --- alarm_storm (device + transport) --------------------------------------

// alarmStorm chatters one bool point and replays every webhook about that
// device, so the bridge's debounce and the CMMS's dedup both get tested.
type alarmStorm struct{}

func (alarmStorm) Name() string  { return "alarm_storm" }
func (alarmStorm) Layer() string { return "device" }

func (alarmStorm) Apply(ctx context.Context, c *Controller, t Target, raw json.RawMessage) (func(context.Context) error, error) {
	p := struct {
		Period string `json:"period"`
		Replay *int   `json:"replay"`
	}{Period: "0.5s"}
	if err := decodeParams(raw, &p); err != nil {
		return nil, err
	}
	replay := 5
	if p.Replay != nil {
		replay = *p.Replay
	}
	if replay < 0 || replay > 100 {
		return nil, bad("alarm_storm: replay %d: want 0..100", replay)
	}
	per, err := time.ParseDuration(p.Period)
	if err != nil || per < 50*time.Millisecond {
		return nil, bad("alarm_storm: period %q: want a duration >= 50ms", p.Period)
	}
	if t.Point == "" {
		return nil, bad("alarm_storm: target.point is required (the contact that chatters)")
	}
	d, err := c.Lab.Device(ctx, t.Site, t.Device)
	if err != nil {
		return nil, err
	}
	pt := d.Map.PointByID(t.Point)
	if pt == nil || !pt.IsBool() {
		return nil, bad("alarm_storm: %s has no bool point %q", t.Device, t.Point)
	}
	id := instanceID(ctx)
	if replay > 0 {
		if err := c.claim(id, "tap replay "+devKey(d)); err != nil {
			return nil, err
		}
	}
	undoSim, err := simPart(ctx, c, d, "chatter", sim.Faults{Chatter: &sim.Chatter{Point: t.Point, Period: per.String()}})
	if err != nil {
		return nil, err
	}
	if replay > 0 {
		rule := tap.Rule{
			ID: "storm-" + id, Action: "replay", Path: "/api/v1/alarm-events", Count: replay,
			Match: map[string]string{"site": t.Site, "device": t.Device},
		}
		if err := c.setTapPart(ctx, id, []tap.Rule{rule}); err != nil {
			_ = undoSim(context.Background())
			return nil, err
		}
	}
	return func(ctx context.Context) error {
		var errs []string
		if replay > 0 {
			if err := c.setTapPart(ctx, id, nil); err != nil {
				errs = append(errs, err.Error())
			}
		}
		if err := undoSim(ctx); err != nil {
			errs = append(errs, err.Error())
		}
		if len(errs) > 0 {
			return fmt.Errorf("%s", strings.Join(errs, "; "))
		}
		return nil
	}, nil
}

// simPart claims one sim knob on d for this instance and sets it; the undo
// removes only this instance's part.
func simPart(ctx context.Context, c *Controller, d *Device, knob string, part sim.Faults) (func(context.Context) error, error) {
	id := instanceID(ctx)
	if err := c.claim(id, knob+" of "+devKey(d)); err != nil {
		return nil, err
	}
	if err := c.setSimPart(ctx, d, id, &part); err != nil {
		_ = c.setSimPart(context.Background(), d, id, nil)
		return nil, err
	}
	return func(ctx context.Context) error { return c.setSimPart(ctx, d, id, nil) }, nil
}
