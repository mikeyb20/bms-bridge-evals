// Package ahu holds the AHU sim's register map and default timeline.
package ahu

import (
	_ "embed"

	"github.com/mikeyb20/bms-bridge-evals/lab/sims"
)

// Map is the AHU register map (device-map YAML).
//
//go:embed map.yaml
var Map []byte

// Timeline is the default (normal operation) timeline.
//
//go:embed timeline.yaml
var Timeline []byte

// Devices is the AHU sim's device set: one controller, no gateway.
var Devices = []sims.Device{{Map: Map, Timeline: Timeline}}
