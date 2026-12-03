// Package tap is webhook-tap: an HTTP reverse proxy between the bridge and
// the CMMS that records every delivery it forwards.
//
// Why a separate witness: the CMMS reports how many work orders it opened
// and how many duplicate webhooks it absorbed, but the CMMS is builder code.
// webhook-tap counts what actually crossed the wire, so an eval can say
// "the bridge sent 3 deliveries for this alarm key and the CMMS opened 1 WO"
// without trusting either side's own numbers (design/13).
//
// M-09 is pass-through only. M-19 adds faults here: delay, drop and replay.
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
	UpstreamStatus int             `json:"upstream_status"`
	DurationMS     int64           `json:"duration_ms"`
	Error          string          `json:"error,omitempty"`
}

// Tap is a recording reverse proxy.
type Tap struct {
	proxy *httputil.ReverseProxy
	now   func() time.Time

	mu   sync.Mutex
	n    int64
	log  []Delivery
	keep int
	drop int64
}

// New proxies to upstream (e.g. http://cmms-mock:8080), keeping at most
// keep deliveries in memory (oldest dropped and counted).
func New(upstream *url.URL, keep int) *Tap {
	t := &Tap{now: time.Now, keep: keep}
	rp := httputil.NewSingleHostReverseProxy(upstream)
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
		r.Body = io.NopCloser(bytes.NewReader(body))
		r.ContentLength = int64(len(body))
		rec := &statusRecorder{ResponseWriter: w}
		t.proxy.ServeHTTP(rec, r.WithContext(contextWith(r, d)))
		d.UpstreamStatus = rec.status
	}
	d.DurationMS = t.now().Sub(start).Milliseconds()
	t.record(d)
}

func (t *Tap) record(d *Delivery) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.n++
	d.N = t.n
	t.log = append(t.log, *d)
	if t.keep > 0 && len(t.log) > t.keep {
		t.drop += int64(len(t.log) - t.keep)
		t.log = append([]Delivery(nil), t.log[len(t.log)-t.keep:]...)
	}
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
	Total    int64            `json:"total"`
	Dropped  int64            `json:"dropped_from_log"`
	ByPath   map[string]int64 `json:"by_path"`
	ByStatus map[string]int64 `json:"by_status"`
}

func (t *Tap) Stats() Stats {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := Stats{Total: t.n, Dropped: t.drop, ByPath: map[string]int64{}, ByStatus: map[string]int64{}}
	for _, d := range t.log {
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
