// Package api holds thin HTTP clients for the public interfaces the harness
// may use (design/13): the bridge's status API, the CMMS API, faultbox,
// webhook-tap and the sims. Types carry only the fields evals assert on,
// named exactly as in contracts/.
package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// Client is a JSON-over-HTTP client for one service.
type Client struct {
	Base  string
	Token string // bearer token, if the service needs one
	HTTP  *http.Client
}

// New returns a client with a short timeout: a hung service fails the
// assertion that is waiting on it instead of hanging the run.
func New(base, token string) *Client {
	return &Client{Base: base, Token: token, HTTP: &http.Client{Timeout: 5 * time.Second}}
}

// GetJSON fetches path into v.
func (c *Client) GetJSON(ctx context.Context, path string, v any) error {
	return c.do(ctx, http.MethodGet, path, nil, v)
}

// PostJSON posts body to path, decoding the reply into v (if non-nil).
func (c *Client) PostJSON(ctx context.Context, path string, body, v any) error {
	return c.do(ctx, http.MethodPost, path, body, v)
}

func (c *Client) do(ctx context.Context, method, path string, body, v any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.Base+path, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if resp.StatusCode/100 != 2 {
		return &StatusError{Method: method, URL: c.Base + path, Code: resp.StatusCode, Body: string(b[:min(len(b), 300)])}
	}
	if v == nil {
		return nil
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s %s: decode: %w", method, path, err)
	}
	return nil
}

// StatusError is a non-2xx answer.
type StatusError struct {
	Method, URL, Body string
	Code              int
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("%s %s: %d %s", e.Method, e.URL, e.Code, e.Body)
}

// ---- bridge (contracts/bridge-status.openapi.yaml) ----

type Health struct {
	Status  string   `json:"status"`
	Reasons []string `json:"reasons"`
}

type DeviceSummary struct {
	ID               string `json:"id"` // site/device
	Link             string `json:"link"`
	Quality          string `json:"quality"`
	ActiveAlarms     int    `json:"active_alarms"`
	SuppressedAlarms int    `json:"suppressed_alarms"`
	EndpointID       string `json:"endpoint_id"`
}

type Status struct {
	BridgeID string `json:"bridge_id"`
	BootID   string `json:"boot_id"`
	Sites    []struct {
		Site    string          `json:"site"`
		Devices []DeviceSummary `json:"devices"`
	} `json:"sites"`
	Notify struct {
		QueueDepth  int `json:"queue_depth"`
		DeadLetters int `json:"dead_letters"`
	} `json:"notify"`
}

// Device finds a device summary by "site/device".
func (s *Status) Device(id string) (DeviceSummary, bool) {
	for _, site := range s.Sites {
		for _, d := range site.Devices {
			if d.ID == id {
				return d, true
			}
		}
	}
	return DeviceSummary{}, false
}

// ---- cmms-mock (contracts/cmms-api.openapi.yaml) ----

type WorkOrder struct {
	ID         int    `json:"id"`
	Site       string `json:"site"`
	Point      string `json:"point"` // device/point
	AlarmType  string `json:"alarm_type"`
	Priority   string `json:"priority"`
	Status     string `json:"status"`
	IsActive   bool   `json:"is_active"`
	EventCount int    `json:"event_count"`
	LastSeq    int    `json:"last_seq"`
}

type Event struct {
	ID         int             `json:"id"`
	Site       string          `json:"site"`
	Device     string          `json:"device"`
	Point      string          `json:"point"`
	EventType  string          `json:"event_type"`
	State      *string         `json:"state"`
	Detail     json.RawMessage `json:"detail"`
	OccurredAt string          `json:"occurred_at"`
}

// OpenWorkOrders lists active work orders for a site.
func OpenWorkOrders(ctx context.Context, c *Client, site string) ([]WorkOrder, error) {
	var wos []WorkOrder
	err := c.GetJSON(ctx, "/api/v1/work-orders?active=true&site="+url.QueryEscape(site), &wos)
	return wos, err
}

// AllWorkOrders lists every work order for a site, any status.
func AllWorkOrders(ctx context.Context, c *Client, site string) ([]WorkOrder, error) {
	var wos []WorkOrder
	err := c.GetJSON(ctx, "/api/v1/work-orders?site="+url.QueryEscape(site), &wos)
	return wos, err
}

// Events lists event-only records for a site.
func Events(ctx context.Context, c *Client, site string) ([]Event, error) {
	var evs []Event
	err := c.GetJSON(ctx, "/api/v1/events?site="+url.QueryEscape(site), &evs)
	return evs, err
}

// ---- faultbox / webhook-tap / sims (this repo) ----

type RouteStats struct {
	Listen       string           `json:"listen"`
	Upstream     string           `json:"upstream"`
	ConnsActive  int64            `json:"conns_active"`
	ConnsMax     int64            `json:"conns_max"`
	ConnsTotal   int64            `json:"conns_total"`
	FramesByFC   map[string]int64 `json:"frames_by_fc"`
	WriteFrames  int64            `json:"write_frames"`
	Mode         string           `json:"mode"`
	ResetConns   int64            `json:"reset_conns"`
	BlackholedCn int64            `json:"blackholed_conns"`
}

// FaultboxStats returns every route's counters.
func FaultboxStats(ctx context.Context, c *Client) ([]RouteStats, error) {
	var r struct {
		Routes []RouteStats `json:"routes"`
	}
	err := c.GetJSON(ctx, "/stats", &r)
	return r.Routes, err
}

// SetLink sets a faultbox route's mode (pass, reset, blackhole). Used
// directly until faultctl exists (M-19), then only through faultctl.
func SetLink(ctx context.Context, c *Client, route, mode string) error {
	return c.PostJSON(ctx, "/control/link", map[string]string{"route": route, "mode": mode}, nil)
}

type Delivery struct {
	N              int64           `json:"n"`
	Method         string          `json:"method"`
	Path           string          `json:"path"`
	IdempotencyKey string          `json:"idempotency_key"`
	Body           json.RawMessage `json:"body"`
	UpstreamStatus int             `json:"upstream_status"`
}

// Deliveries lists webhook-tap deliveries for a path prefix.
func Deliveries(ctx context.Context, c *Client, path string) ([]Delivery, error) {
	var ds []Delivery
	err := c.GetJSON(ctx, "/deliveries?path="+url.QueryEscape(path), &ds)
	return ds, err
}
