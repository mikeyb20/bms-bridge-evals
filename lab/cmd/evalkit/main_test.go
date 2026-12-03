package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHealthzPlaceholders(t *testing.T) {
	for c := range placeholders {
		srv := httptest.NewServer(placeholderMux(c))
		resp, err := http.Get(srv.URL + "/healthz")
		if err != nil {
			t.Fatalf("%s: %v", c, err)
		}
		var body map[string]string
		if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
			t.Fatalf("%s: decode: %v", c, err)
		}
		resp.Body.Close()
		srv.Close()
		if resp.StatusCode != 200 || body["component"] != c || body["status"] != "ok" {
			t.Errorf("%s: got %d %v", c, resp.StatusCode, body)
		}
	}
}

func TestHealthzRejectsWrites(t *testing.T) {
	srv := httptest.NewServer(placeholderMux("faultctl"))
	defer srv.Close()
	resp, err := http.Post(srv.URL+"/healthz", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST /healthz: got %d, want 405", resp.StatusCode)
	}
}

func TestUnknownComponent(t *testing.T) {
	if err := run([]string{"bridge"}); err == nil {
		t.Error("run(bridge): want usage error")
	}
	if err := run(nil); err == nil {
		t.Error("run(): want usage error")
	}
}

func TestHealthcheckSubcommand(t *testing.T) {
	ok := httptest.NewServer(placeholderMux("webhook-tap"))
	defer ok.Close()
	if err := run([]string{"healthcheck", "-url", ok.URL + "/healthz"}); err != nil {
		t.Errorf("healthy target: %v", err)
	}
	if err := run([]string{"healthcheck", "-url", ok.URL + "/nope"}); err == nil {
		t.Error("404 target: want error")
	}
}
