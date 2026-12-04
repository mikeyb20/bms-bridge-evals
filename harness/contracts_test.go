package harness

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestContractsPresent pins the contract set the harness is written against.
// A contract file going missing or turning into invalid JSON fails here,
// before any scenario depends on it. (YAML and schema validity are checked
// by scripts/check_contracts.py in CI.)
func TestContractsPresent(t *testing.T) {
	want := []string{
		"bridge-status.openapi.yaml",
		"cmms-api.openapi.yaml",
		"condition-vectors.json",
		"device-map.schema.json",
		"faultctl.openapi.yaml",
		"webhook-event.schema.json",
		"bridge-config.schema.json",
	}
	for _, name := range want {
		p := filepath.Join("..", "contracts", name)
		b, err := os.ReadFile(p)
		if err != nil {
			t.Errorf("contract %s: %v", name, err)
			continue
		}
		if filepath.Ext(name) == ".json" && !json.Valid(b) {
			t.Errorf("contract %s: invalid JSON", name)
		}
	}
}
