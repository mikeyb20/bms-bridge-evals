package tap

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func TestForwardsUnchangedAndRecords(t *testing.T) {
	var gotBody atomic.Value
	var gotKey atomic.Value
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody.Store(string(b))
		gotKey.Store(r.Header.Get("Idempotency-Key"))
		if r.URL.Path == "/api/v1/alarm-events" {
			w.WriteHeader(201)
			return
		}
		w.WriteHeader(200)
	}))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	tp := New(u, 100)
	front := httptest.NewServer(tp)
	defer front.Close()

	body := `{"schema_version":2,"site":"site-001","state":"active"}`
	req, _ := http.NewRequest("POST", front.URL+"/api/v1/alarm-events", strings.NewReader(body))
	req.Header.Set("Idempotency-Key", strings.Repeat("ab", 32))
	req.Header.Set("X-Timestamp", "2026-12-03T00:00:00Z")
	req.Header.Set("X-Signature", "deadbeef")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 201 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	if gotBody.Load() != body || gotKey.Load() != strings.Repeat("ab", 32) {
		t.Fatalf("upstream got %v / %v", gotBody.Load(), gotKey.Load())
	}
	http.Post(front.URL+"/api/v1/heartbeats", "application/json", bytes.NewReader([]byte("not json")))

	ds := tp.Deliveries(0, "/api/v1/alarm-events")
	if len(ds) != 1 {
		t.Fatalf("want 1 alarm delivery, got %d", len(ds))
	}
	d := ds[0]
	if d.UpstreamStatus != 201 || !d.HasSignature || d.XTimestamp == "" || string(d.Body) != body || d.N != 1 {
		t.Errorf("delivery: %+v", d)
	}
	all := tp.Deliveries(0, "")
	if len(all) != 2 || all[1].BodyRaw != "not json" || all[1].Body != nil {
		t.Errorf("all: %+v", all)
	}
	if len(tp.Deliveries(1, "")) != 1 {
		t.Error("after=1 should return only the second delivery")
	}
	st := tp.Stats()
	if st.Total != 2 || st.ByPath["POST /api/v1/alarm-events"] != 1 || st.ByStatus["201"] != 1 {
		t.Errorf("stats: %+v", st)
	}
}

func TestUpstreamDownIsRecordedAs502(t *testing.T) {
	up := httptest.NewServer(http.NotFoundHandler())
	u, _ := url.Parse(up.URL)
	up.Close()
	tp := New(u, 10)
	front := httptest.NewServer(tp)
	defer front.Close()
	resp, err := http.Post(front.URL+"/api/v1/alarm-events", "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	d := tp.Deliveries(0, "")
	if resp.StatusCode != 502 || len(d) != 1 || d[0].UpstreamStatus != 502 || d[0].Error == "" {
		t.Errorf("status %d, deliveries %+v", resp.StatusCode, d)
	}
}

func TestLogCapCountsDrops(t *testing.T) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer up.Close()
	u, _ := url.Parse(up.URL)
	tp := New(u, 3)
	front := httptest.NewServer(tp)
	defer front.Close()
	for i := 0; i < 5; i++ {
		r, _ := http.Post(front.URL+"/x", "application/json", strings.NewReader("{}"))
		r.Body.Close()
	}
	st := tp.Stats()
	if st.Total != 5 || st.Dropped != 2 || len(tp.Deliveries(0, "")) != 3 {
		t.Errorf("stats %+v", st)
	}
	var adm []Delivery
	rec := httptest.NewRecorder()
	tp.AdminHandler("t").ServeHTTP(rec, httptest.NewRequest("GET", "/deliveries?after=4", nil))
	json.Unmarshal(rec.Body.Bytes(), &adm)
	if len(adm) != 1 || adm[0].N != 5 {
		t.Errorf("admin deliveries: %+v", adm)
	}
}
