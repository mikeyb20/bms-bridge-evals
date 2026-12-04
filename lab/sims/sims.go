// Package sims holds the built-in device sets the sim components serve.
package sims

// Device is one built-in device: its register map and default timeline.
type Device struct {
	Map      []byte
	Timeline []byte
}
