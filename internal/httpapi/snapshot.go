package httpapi

// Reloadable snapshot generation (blueprint 3.10/P3-08). One immutable
// Snapshot per config generation lives behind an atomic pointer; each request
// captures exactly one Snapshot at admission (middleware.newScope), so a
// SIGHUP swap never changes what an in-flight turn sees.

import (
	"fmt"
	"sync/atomic"
)

// SnapshotApplier is a SnapshotSource that can install a new generation at
// runtime. AtomicSource implements it; StaticSource deliberately does not.
type SnapshotApplier interface {
	SnapshotSource
	// Swap installs next atomically and returns the previous generation.
	Swap(next Snapshot) Snapshot
}

// AtomicSource is the production SnapshotSource: an atomic.Pointer[Snapshot]
// that SIGHUP (and later the admin config editor) swaps after a validated
// reload. It is safe for concurrent use; the zero value is ready and reports
// the zero Snapshot.
type AtomicSource struct {
	current atomic.Pointer[Snapshot]
}

var _ SnapshotApplier = (*AtomicSource)(nil)

// NewAtomicSource returns a reloadable source seeded with initial.
func NewAtomicSource(initial Snapshot) *AtomicSource {
	source := &AtomicSource{}
	source.current.Store(&initial)
	return source
}

// Current returns the active generation. A request calling this once at
// admission holds that generation for its whole lifetime.
func (source *AtomicSource) Current() Snapshot {
	snapshot := source.current.Load()
	if snapshot == nil {
		return Snapshot{}
	}
	return *snapshot
}

// Swap installs next atomically and returns the generation it replaced.
func (source *AtomicSource) Swap(next Snapshot) Snapshot {
	previous := source.current.Swap(&next)
	if previous == nil {
		return Snapshot{}
	}
	return *previous
}

// Current returns the generation the server is currently serving. It is the
// same value a request admitted right now would capture.
func (server *Server) Current() Snapshot {
	if server == nil || server.source == nil {
		return Snapshot{}
	}
	return server.source.Current()
}

// Apply installs a validated generation atomically (P3-08). It is the server
// level entry point shared by SIGHUP and the P3-07 config editor, so neither
// has to know which SnapshotSource is mounted. A source that cannot be swapped
// (StaticSource, used by boot-time tests) is an error, not a silent no-op: a
// reload that reported success without applying would be a lie.
func (server *Server) Apply(next Snapshot) error {
	if server == nil || server.source == nil {
		return fmt.Errorf("httpapi: server has no snapshot source")
	}
	applier, ok := server.source.(SnapshotApplier)
	if !ok {
		return fmt.Errorf("httpapi: snapshot source %T does not support reload", server.source)
	}
	applier.Swap(next)
	return nil
}
