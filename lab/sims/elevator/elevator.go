// Package elevator holds the elevator sim's register map and default timeline.
package elevator

import _ "embed"

// Map is the elevator register map (device-map YAML, gateway tier).
//
//go:embed map.yaml
var Map []byte

// Timeline is the default (parked, normal service) timeline.
//
//go:embed timeline.yaml
var Timeline []byte
