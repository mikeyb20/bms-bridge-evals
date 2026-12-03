package scenario

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/mikeyb20/bms-bridge-evals/harness/internal/mapdiff"
)

func readSite(dir, device string) (*mapdiff.Map, error) {
	p := filepath.Join(dir, device+".yaml")
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("site file for %s: %w", device, err)
	}
	return mapdiff.ParseYAML(b)
}
