package tap

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

// upstreamLog is a fake CMMS that records what reached it, checks
// signatures with secret, and answers with server_time.
type upstreamLog struct {
	mu     sync.Mutex
	got    []http.Header
	bodies []string
	now    time.Time
	secret []byte
}

func (u *upstreamLog) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	u.mu.Lock()
	u.got = append(u.got, r.Header.Clone())
	u.bodies = append(u.bodies, string(b))
	u.mu.Unlock()
	if u.secret != nil && r.Header.Get("X-Signature") != Sign(u.secret, r.Header.Get("X-Timestamp"), b) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(401)
		json.NewEncoder(w).Encode(map[string]string{"reason": "bad_signature"})
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(201)
	json.NewEncoder(w).Encode(map[string]any{"server_time": u.now.Format(time.RFC3339), "id": 7})
}

func (u *upstreamLog) count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.got)
}

func rig(t *testing.T, up *upstreamLog) (*Tap, string) {
	t.Helper()
	s := httptest.NewServer(up)
	t.Cleanup(s.Close)
	u, _ := url.Parse(s.URL)
	tp := New(u, 1000)
	front := httptest.NewServer(tp)
	t.Cleanup(front.Close)
	return tp, front.URL
}

func post(t *testing.T, base, path, body string, h map[string]string) *http.Response {
	t.Helper()
	req, _ := http.NewRequest("POST", base+path, strings.NewReader(body))
	for k, v := range h {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestReplaySendsCopiesAndMarksThemInjected(t *testing.T) {
	up := &upstreamLog{now: time.Now()}
	tp, base := rig(t, up)
	if err := tp.SetRules([]Rule{{ID: "storm", Action: "replay", Path: "/api/v1/alarm-events", Count: 5}}); err != nil {
		t.Fatal(err)
	}
	resp := post(t, base, "/api/v1/alarm-events", `{"state":"active"}`, map[string]string{"Idempotency-Key": "k1", "X-Signature": "s", "X-Timestamp": "2026-12-04T00:00:00Z"})
	resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Fatalf("bridge got %d", resp.StatusCode)
	}
	post(t, base, "/api/v1/heartbeats", `{}`, nil).Body.Close() // other path: not replayed
	if up.count() != 7 {
		t.Fatalf("upstream got %d requests, want 1 + 5 copies + 1 heartbeat", up.count())
	}
	for i := 1; i <= 5; i++ {
		if up.got[i].Get("Idempotency-Key") != "k1" || up.got[i].Get("X-Signature") != "s" || up.bodies[i] != `{"state":"active"}` {
			t.Errorf("copy %d differs from the original: %v %q", i, up.got[i], up.bodies[i])
		}
	}
	st := tp.Stats()
	if st.FromBridge != 2 || st.Injected != 5 || st.Rules[0].Hits != 1 {
		t.Errorf("stats: %+v", st)
	}
	for _, d := range tp.Deliveries(0, "/api/v1/alarm-events") {
		if d.Injected && d.ReplayOf != 1 {
			t.Errorf("copy %d: replay_of %d, want 1", d.N, d.ReplayOf)
		}
	}
}

func TestDropAnswersTheBridgeAndForwardsNothingForTimesUses(t *testing.T) {
	up := &upstreamLog{now: time.Now()}
	tp, base := rig(t, up)
	if err := tp.SetRules([]Rule{{ID: "outage", Action: "drop", Times: 2}}); err != nil {
		t.Fatal(err)
	}
	var codes []int
	for i := 0; i < 3; i++ {
		resp := post(t, base, "/api/v1/alarm-events", `{}`, nil)
		resp.Body.Close()
		codes = append(codes, resp.StatusCode)
	}
	if codes[0] != 503 || codes[1] != 503 || codes[2] != 201 {
		t.Errorf("codes %v, want [503 503 201]", codes)
	}
	if up.count() != 1 {
		t.Errorf("upstream saw %d, want 1 (dropped ones never forwarded)", up.count())
	}
	ds := tp.Deliveries(0, "")
	if ds[0].UpstreamStatus != 0 || ds[0].Fault != "drop:outage" || ds[2].Fault != "" {
		t.Errorf("deliveries: %+v", ds)
	}
}

func TestDelayOnlyMatchingBodiesAndForwardAfterTheBridgeGivesUp(t *testing.T) {
	up := &upstreamLog{now: time.Now()}
	tp, base := rig(t, up)
	held := make(chan struct{})
	release := make(chan struct{})
	tp.sleep = func(time.Duration) { close(held); <-release }
	if err := tp.SetRules([]Rule{{ID: "late-active", Action: "delay", Delay: "20s", Match: map[string]string{"state": "active"}}}); err != nil {
		t.Fatal(err)
	}
	// the bridge sends "active", then gives up waiting
	ctx, giveUp := context.WithCancel(context.Background())
	gaveUp := make(chan struct{})
	go func() {
		defer close(gaveUp)
		req, _ := http.NewRequestWithContext(ctx, "POST", base+"/api/v1/alarm-events", strings.NewReader(`{"state":"active","seq":1}`))
		if resp, err := http.DefaultClient.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	<-held
	// "cleared" doesn't match and passes straight through
	post(t, base, "/api/v1/alarm-events", `{"state":"cleared","seq":2}`, nil).Body.Close()
	giveUp()
	<-gaveUp
	close(release)
	deadline := time.Now().Add(5 * time.Second)
	for up.count() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if up.count() != 2 {
		t.Fatalf("upstream got %d", up.count())
	}
	if !strings.Contains(up.bodies[0], "cleared") || !strings.Contains(up.bodies[1], "active") {
		t.Errorf("arrival order %v, want cleared then the late active", up.bodies)
	}
}

func TestClockLensResignsShiftedTimestampAndShiftsServerTime(t *testing.T) {
	secret := []byte("eval-secret-1")
	cmmsNow := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	up := &upstreamLog{now: cmmsNow, secret: secret}
	tp, base := rig(t, up)
	if err := tp.SetClock(Clock{Offset: "10m"}); err == nil {
		t.Fatal("lens without a secret: want error")
	}
	tp.SetSecret(secret)
	if err := tp.SetClock(Clock{Offset: "10m"}); err != nil {
		t.Fatal(err)
	}
	body := `{"bridge_id":"bridge-01"}`
	ts := "2026-12-04T12:00:00Z"
	resp := post(t, base, "/api/v1/heartbeats", body, map[string]string{"X-Timestamp": ts, "X-Signature": Sign(secret, ts, []byte(body))})
	var got struct {
		ServerTime string `json:"server_time"`
	}
	json.NewDecoder(resp.Body).Decode(&got)
	resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Fatalf("status %d: the re-signed request must still verify", resp.StatusCode)
	}
	if sent := up.got[0].Get("X-Timestamp"); sent != "2026-12-04T11:50:00Z" {
		t.Errorf("CMMS saw X-Timestamp %s, want 10 min earlier", sent)
	}
	if got.ServerTime != "2026-12-04T12:10:00Z" {
		t.Errorf("bridge saw server_time %s, want 10 min later", got.ServerTime)
	}
	d := tp.Deliveries(0, "")[0]
	if d.XTimestamp != ts || d.XTimestampSent != "2026-12-04T11:50:00Z" {
		t.Errorf("delivery: %+v", d)
	}
	// off again: untouched
	tp.SetClock(Clock{Offset: "0s"})
	post(t, base, "/api/v1/heartbeats", body, map[string]string{"X-Timestamp": ts, "X-Signature": Sign(secret, ts, []byte(body))}).Body.Close()
	if sent := up.got[1].Get("X-Timestamp"); sent != ts {
		t.Errorf("lens off: X-Timestamp %s", sent)
	}
}

func TestBadRulesRejectedAndNothingChanges(t *testing.T) {
	tp, _ := rig(t, &upstreamLog{})
	tp.SetRules([]Rule{{ID: "keep", Action: "drop"}})
	for _, r := range []Rule{
		{ID: "", Action: "drop"},
		{ID: "x", Action: "teleport"},
		{ID: "x", Action: "replay", Count: 0},
		{ID: "x", Action: "delay", Delay: "forever"},
		{ID: "x", Action: "drop", Status: 200},
	} {
		if err := tp.SetRules([]Rule{r}); err == nil {
			t.Errorf("%+v: want error", r)
		}
	}
	if st := tp.Stats(); len(st.Rules) != 1 || st.Rules[0].ID != "keep" {
		t.Errorf("rules changed by a rejected set: %+v", st.Rules)
	}
}
