// Package elevator holds the elevator sim's register maps and default
// timelines: two cars behind one group gateway (endpoint elevator-gw).
package elevator

import (
	_ "embed"

	"github.com/mikeyb20/bms-bridge-evals/lab/sims"
)

//go:embed map.yaml
var car1Map []byte

//go:embed timeline.yaml
var car1Timeline []byte

//go:embed map-2.yaml
var car2Map []byte

//go:embed timeline-2.yaml
var car2Timeline []byte

// Devices are car 1 (unit 1, link_health bit) and car 2 (unit 2,
// link_health heartbeat counter), parked in normal service.
var Devices = []sims.Device{
	{Map: car1Map, Timeline: car1Timeline},
	{Map: car2Map, Timeline: car2Timeline},
}
