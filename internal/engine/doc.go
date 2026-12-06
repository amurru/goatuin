// Package engine implements the protocol-independent stream and tool-loop
// finite state machines.
//
// The loop and stream FSMs are pure and testable without I/O; the driver
// subpackage owns goroutines, deadlines, and transport concerns.
package engine
