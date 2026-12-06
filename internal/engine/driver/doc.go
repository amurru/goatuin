// Package driver owns per-turn I/O for the engine: upstream reader goroutines,
// deadlines, serialized event emission, and the narrow interfaces through
// which the pure loop reaches the host.
package driver
