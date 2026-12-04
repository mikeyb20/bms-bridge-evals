// Package ahu holds the AHU sim's register map and default timeline.
package ahu

import _ "embed"

// Map is the AHU register map (device-map YAML).
//
//go:embed map.yaml
var Map []byte

// Timeline is the default (normal operation) timeline.
//
//go:embed timeline.yaml
var Timeline []byte
