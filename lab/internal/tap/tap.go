// Package tap is webhook-tap: an HTTP reverse proxy between the bridge and
// the CMMS that records every delivery it forwards.
//
// Why a separate witness: the CMMS reports how many work orders it opened
// and how many duplicate webhooks it absorbed, but the CMMS is builder code.
// webhook-tap counts what actually crossed the wire, so an eval can say
// "the bridge sent 3 deliveries for this alarm key and the CMMS opened 1 WO"
// without trusting either side's own numbers (design/13).
//
// M-19 adds transport faults (replay, delay, drop) and the clock lens; see
// faults.go.
package tap

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// MaxBody is the largest request body the tap records and forwards. A
// webhook event is well under 4 KiB; anything larger is refused with 413
// and recorded, so a runaway sender is visible rather than silently cut.
const MaxBody = 1 << 20

// Delivery is one request the tap saw.
type Delivery struct {
	N              int64           `json:"n"`
	ReceivedAt     time.Time       `json:"received_at"`
	Method         string          `json:"method"`
	Path           string          `json:"path"`
	IdempotencyKey string          `json:"idempotency_key,omitempty"`
	XTimestamp     string          `json:"x_timestamp,omitempty"`
	HasSignature   bool            `json:"has_signature"`
	BodySHA256     string          `json:"body_sha256"`
	Body           json.RawMessage `json:"body,omitempty"`
	BodyRaw        string          `json:"body_raw,omitempty"` // set when the body isn't valid JSON
	UpstreamStatus int             `json:"upstream_status"`    // 0 = not forwarded
	DurationMS     int64           `json:"duration_ms"`
	Error          string          `json:"error,omitempty"`
	// Fault is "<action>:<rule id>" when a rule acted on this request.
	Fault string `json:"fault,omitempty"`
	// Injected marks a copy the tap made itself (replay); it was never sent
	// by the bridge. ReplayOf is the N of the original.
	Injected bool  `json:"injected,omitempty"`
	ReplayOf int64 `json:"replay_of,omitempty"`
	// XTimestampSent is the timestamp forwarded after the clock lens moved
	// it (XTimestamp is what the bridge sent).
	XTimestampSent string `json:"x_timestamp_sent,omitempty"`
}

// Tap is a recording reverse proxy.
type Tap struct {
	proxy    *httputil.ReverseProxy
	upstream *url.URL
	client   *http.Client
	now      func() time.Time
	sleep    func(time.Duration)
	secret   []byte

	mu    sync.Mutex
	n     int64
	log   []Delivery
	keep  int
	drop  int64
	rules []Rule
	clock Clock
}

// SetSecret gives the tap the shared webhook secret, needed only by the
// clock lens to re-sign requests.
func (t *Tap) SetSecret(b []byte) { t.secret = append([]byte(nil), b...) }

// New proxies to upstream (e.g. http://cmms-mock:8080), keeping at most
// keep deliveries in memory (oldest dropped and counted).
func New(upstream *url.URL, keep int) *Tap {
	t := &Tap{now: time.Now, sleep: time.Sleep, keep: keep, upstream: upstream, client: &http.Client{Timeout: 30 * time.Second}}
	rp := httputil.NewSingleHostReverseProxy(upstream)
	rp.ModifyResponse = func(resp *http.Response) error {
		off := t.clockOffset()
		if off == 0 || !strings.Contains(resp.Header.Get("Content-Type"), "json") {
			return nil
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, MaxBody))
		resp.Body.Close()
		if err != nil {
			return err
		}
		b, _ = shiftServerTime(b, off)
		resp.Body = io.NopCloser(bytes.NewReader(b))
		resp.ContentLength = int64(len(b))
		resp.Header.Set("Content-Length", strconv.Itoa(len(b)))
		return nil
	}
	rp.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		if d, ok := r.Context().Value(ctxKey{}).(*Delivery); ok {
			d.Error = err.Error()
		}
		w.WriteHeader(http.StatusBadGateway)
	}
	t.proxy = rp
	return t
}

type ctxKey struct{}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (s *statusRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *statusRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	return s.ResponseWriter.Write(b)
}

// ServeHTTP records and forwards one request.
func (t *Tap) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := t.now()
	d := &Delivery{
		ReceivedAt:     start.UTC(),
		Method:         r.Method,
		Path:           r.URL.RequestURI(),
		IdempotencyKey: r.Header.Get("Idempotency-Key"),
		XTimestamp:     r.Header.Get("X-Timestamp"),
		HasSignature:   r.Header.Get("X-Signature") != "",
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxBody+1))
	r.Body.Close()
	sum := sha256.Sum256(body)
	d.BodySHA256 = hex.EncodeToString(sum[:])
	if json.Valid(body) {
		d.Body = append(json.RawMessage(nil), body...)
	} else if len(body) > 0 {
		d.BodyRaw = string(body[:min(len(body), 4096)])
	}
	switch {
	case err != nil:
		d.Error = "read body: " + err.Error()
		d.UpstreamStatus = http.StatusBadRequest
		w.WriteHeader(http.StatusBadRequest)
	case len(body) > MaxBody:
		d.Error = "body over " + strconv.Itoa(MaxBody) + " bytes, not forwarded"
		d.UpstreamStatus = http.StatusRequestEntityTooLarge
		w.WriteHeader(http.StatusRequestEntityTooLarge)
	default:
		t.forward(w, r, body, d, start)
		return
	}
	d.DurationMS = t.now().Sub(start).Milliseconds()
	t.record(d)
}

// forward applies any matching rule and the clock lens, then proxies.
func (t *Tap) forward(w http.ResponseWriter, r *http.Request, body []byte, d *Delivery, start time.Time) {
	rule := t.pick(r.URL.Path, body)
	if rule != nil {
		d.Fault = rule.Action + ":" + rule.ID
	}
	if _, err := t.shiftRequest(r.Header, body, t.clockOffset()); err != nil {
		d.Error = err.Error()
	}
	if ts := r.Header.Get("X-Timestamp"); ts != d.XTimestamp {
		d.XTimestampSent = ts
	}
	if rule != nil && rule.Action == "drop" {
		w.WriteHeader(rule.Status)
		d.DurationMS = t.now().Sub(start).Milliseconds()
		t.record(d)
		return
	}
	ctx := contextWith(r, d)
	if rule != nil && rule.Action == "delay" {
		t.sleep(rule.delay)
		// Forward even if the bridge stopped waiting: the late arrival is
		// the fault.
		ctx = context.WithoutCancel(ctx)
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	r.ContentLength = int64(len(body))
	rec := &statusRecorder{ResponseWriter: w}
	t.proxy.ServeHTTP(rec, r.WithContext(ctx))
	d.UpstreamStatus = rec.status
	d.DurationMS = t.now().Sub(start).Milliseconds()
	orig := t.record(d)
	if rule != nil && rule.Action == "replay" {
		// Copies go out before the handler returns, so by the time the
		// bridge has its answer every copy has reached the CMMS. That keeps
		// the order of events fixed run to run (no flakes from a race
		// between copies and the bridge's next request).
		for i := 0; i < rule.Count; i++ {
			t.replay(r, body, orig, d.Fault)
		}
	}
}

// replay sends one copy of r (as forwarded, signature included) upstream.
func (t *Tap) replay(r *http.Request, body []byte, of int64, fault string) {
	start := t.now()
	u := *t.upstream
	u.Path = singleJoin(t.upstream.Path, r.URL.Path)
	u.RawQuery = r.URL.RawQuery
	req, _ := http.NewRequest(r.Method, u.String(), bytes.NewReader(body))
	req.Header = r.Header.Clone()
	d := &Delivery{
		ReceivedAt: start.UTC(), Method: r.Method, Path: r.URL.RequestURI(),
		IdempotencyKey: r.Header.Get("Idempotency-Key"), XTimestamp: r.Header.Get("X-Timestamp"),
		HasSignature: r.Header.Get("X-Signature") != "", Injected: true, ReplayOf: of, Fault: fault,
	}
	sum := sha256.Sum256(body)
	d.BodySHA256 = hex.EncodeToString(sum[:])
	if json.Valid(body) {
		d.Body = append(json.RawMessage(nil), body...)
	}
	resp, err := t.client.Do(req)
	if err != nil {
		d.Error = err.Error()
	} else {
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		d.UpstreamStatus = resp.StatusCode
	}
	d.DurationMS = t.now().Sub(start).Milliseconds()
	t.record(d)
}

func singleJoin(a, b string) string {
	switch {
	case a == "" || a == "/":
		return b
	case strings.HasSuffix(a, "/") && strings.HasPrefix(b, "/"):
		return a + b[1:]
	case !strings.HasSuffix(a, "/") && !strings.HasPrefix(b, "/"):
		return a + "/" + b
	}
	return a + b
}

func (t *Tap) record(d *Delivery) int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.n++
	d.N = t.n
	t.log = append(t.log, *d)
	if t.keep > 0 && len(t.log) > t.keep {
		t.drop += int64(len(t.log) - t.keep)
		t.log = append([]Delivery(nil), t.log[len(t.log)-t.keep:]...)
	}
	return d.N
}

// Deliveries returns recorded deliveries with N > after, optionally only
// for one path prefix.
func (t *Tap) Deliveries(after int64, path string) []Delivery {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := []Delivery{}
	for _, d := range t.log {
		if d.N <= after {
			continue
		}
		if path != "" && !hasPrefix(d.Path, path) {
			continue
		}
		out = append(out, d)
	}
	return out
}

// Stats summarizes the log.
type Stats struct {
	Total      int64            `json:"total"`
	FromBridge int64            `json:"from_bridge"` // in the kept log, not injected
	Injected   int64            `json:"injected"`    // replay copies in the kept log
	Dropped    int64            `json:"dropped_from_log"`
	ByPath     map[string]int64 `json:"by_path"`
	ByStatus   map[string]int64 `json:"by_status"`
	Rules      []RuleStats      `json:"rules"`
	ClockShift string           `json:"clock_offset"`
}

func (t *Tap) Stats() Stats {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := Stats{Total: t.n, Dropped: t.drop, ByPath: map[string]int64{}, ByStatus: map[string]int64{}, Rules: []RuleStats{}, ClockShift: t.clock.offset.String()}
	for _, r := range t.rules {
		s.Rules = append(s.Rules, RuleStats{ID: r.ID, Action: r.Action, Hits: r.hits})
	}
	for _, d := range t.log {
		if d.Injected {
			s.Injected++
		} else {
			s.FromBridge++
		}
		p := d.Path
		if u, err := url.Parse(p); err == nil {
			p = u.Path
		}
		s.ByPath[d.Method+" "+p]++
		s.ByStatus[strconv.Itoa(d.UpstreamStatus)]++
	}
	return s
}

// AdminHandler serves GET /healthz, /deliveries?after=N&path=/api/v1/alarm-events, /stats.
func (t *Tap) AdminHandler(version string) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, map[string]string{"component": "webhook-tap", "status": "ok", "version": version})
	})
	mux.HandleFunc("GET /deliveries", func(w http.ResponseWriter, r *http.Request) {
		after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		writeJSON(w, t.Deliveries(after, r.URL.Query().Get("path")))
	})
	mux.HandleFunc("GET /stats", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, t.Stats())
	})
	// Fault control, driven by faultctl. The bridge never calls these.
	mux.HandleFunc("PUT /control/rules", func(w http.ResponseWriter, r *http.Request) {
		var rules []Rule
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&rules); err != nil {
			http.Error(w, "rules: "+err.Error(), http.StatusBadRequest)
			return
		}
		if err := t.SetRules(rules); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, t.Stats())
	})
	mux.HandleFunc("DELETE /control/rules", func(w http.ResponseWriter, _ *http.Request) {
		_ = t.SetRules(nil)
		writeJSON(w, t.Stats())
	})
	mux.HandleFunc("PUT /control/clock", func(w http.ResponseWriter, r *http.Request) {
		var c Clock
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&c); err != nil {
			http.Error(w, "clock: "+err.Error(), http.StatusBadRequest)
			return
		}
		if err := t.SetClock(c); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, t.Stats())
	})
	mux.HandleFunc("DELETE /control/clock", func(w http.ResponseWriter, _ *http.Request) {
		_ = t.SetClock(Clock{Offset: "0s"})
		writeJSON(w, t.Stats())
	})
	return mux
}

func hasPrefix(s, p string) bool { return len(s) >= len(p) && s[:len(p)] == p }

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func contextWith(r *http.Request, d *Delivery) context.Context {
	return context.WithValue(r.Context(), ctxKey{}, d)
}
