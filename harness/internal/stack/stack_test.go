package stack

import (
	"strings"
	"testing"
)

func cfg() Config {
	return Config{
		Scenario: "Link Drop", Seed: 42,
		LabImage: "ghcr.io/mikeyb20/bms-bridge-evals:v0.0.2", BridgeImage: "ghcr.io/mikeyb20/bms-bridge/bridge:sha-abc", CMMSImage: "ghcr.io/mikeyb20/bms-bridge/cmms-mock:sha-abc",
		SitesDir: "/r/sites", SettingsFile: "/r/bridge.yaml", ScenarioDir: "/r/scn", PreflightDir: "/r/pre", AHUTimeline: "ahu.yaml",
		Secret: "s3cret", APIToken: "tok",
	}
}

func TestRender(t *testing.T) {
	y, err := Render(cfg())
	if err != nil {
		t.Fatal(err)
	}
	s := string(y)
	for _, want := range []string{
		"name: eval-link-drop-42",
		`"-timeline", "/scenario/ahu.yaml"`,
		`command: ["run", "--config", "/etc/bms-bridge/sites"]`,
		"BRIDGE_WEBHOOK_URL: http://webhook-tap:8090",
		"/r/bridge.yaml:/etc/bms-bridge/bridge.yaml:ro",
		`":1502=ahu-sim:502"`,
		"CMMS_HEARTBEAT_TIMEOUT: 30s",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("compose missing %q", want)
		}
	}
	// the elevator uses its built-in timeline when none is given
	if strings.Contains(s, `"elevator-sim", "-advertise", "faultbox:1503", "-timeline"`) {
		t.Error("elevator timeline should be omitted")
	}
	// the bridge gets no eval or fault knobs in its environment
	bridge := s[strings.Index(s, "  bridge:"):]
	env := bridge[strings.Index(bridge, "environment:"):strings.Index(bridge, "volumes:")]
	for _, bad := range []string{"EVAL", "FAULT", "SCENARIO", "SEED"} {
		if strings.Contains(strings.ToUpper(env), bad) {
			t.Errorf("bridge service leaks %q into the system under test", bad)
		}
	}
}

func TestRenderRejects(t *testing.T) {
	c := cfg()
	c.SitesDir = "relative/sites"
	if _, err := Render(c); err == nil {
		t.Error("relative path: want error")
	}
	c = cfg()
	c.BridgeImage = ""
	if _, err := Render(c); err == nil {
		t.Error("missing image: want error")
	}
}
