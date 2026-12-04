package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestUnknownComponent(t *testing.T) {
	if err := run([]string{"bridge"}); err == nil {
		t.Error("run(bridge): want usage error")
	}
	if err := run(nil); err == nil {
		t.Error("run(): want usage error")
	}
}

func TestHealthcheckSubcommand(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			http.NotFound(w, r)
		}
	}))
	defer ok.Close()
	if err := run([]string{"healthcheck", "-url", ok.URL + "/healthz"}); err != nil {
		t.Errorf("healthy target: %v", err)
	}
	if err := run([]string{"healthcheck", "-url", ok.URL + "/nope"}); err == nil {
		t.Error("404 target: want error")
	}
}

func TestFaultboxStartModeRejectsBadSpecs(t *testing.T) {
	for _, args := range [][]string{
		{"-listen", "127.0.0.1:0", "-route", "127.0.0.1:0=127.0.0.1:1", "-start-mode", "nope"},
		{"-listen", "127.0.0.1:0", "-route", "127.0.0.1:0=127.0.0.1:1", "-start-mode", ":9=blackhole"},
		{"-listen", "127.0.0.1:0", "-route", "127.0.0.1:0=127.0.0.1:1", "-start-mode", "127.0.0.1:1=sideways"},
	} {
		if err := runFaultbox(args); err == nil {
			t.Errorf("%v: want error", args)
		}
	}
}
