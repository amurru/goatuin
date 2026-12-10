package instance

// Per-request recorder factory tests (the store persistence leg's wiring):
// Recorder() is called once per request, so a factory must hand out a fresh
// instance every time and take precedence over a static recorder.

import (
	"testing"

	"github.com/amurru/goatuin/internal/domain/models"
)

func TestWithRecorderFactoryBuildsPerRequestRecorders(t *testing.T) {
	built := 0
	inst := New(models.Catalog{}, nil, WithRecorderFactory(func() TurnRecorder {
		built++
		return NullRecorder{}
	}))

	first := inst.Recorder()
	second := inst.Recorder()
	if built != 2 {
		t.Fatalf("factory calls = %d, want 2 (one per Recorder call)", built)
	}
	if first == nil || second == nil {
		t.Fatalf("Recorder() = %v/%v, want non-nil", first, second)
	}
}

func TestWithRecorderFactoryTakesPrecedenceOverRecorder(t *testing.T) {
	inst := New(models.Catalog{}, nil,
		WithRecorder(&stubRecorder{}),
		WithRecorderFactory(func() TurnRecorder { return NullRecorder{} }),
	)
	if _, ok := inst.Recorder().(NullRecorder); !ok {
		t.Fatalf("Recorder() = %T, want the factory's NullRecorder", inst.Recorder())
	}
}

// stubRecorder is a distinct static recorder for the precedence test.
type stubRecorder struct{ NullRecorder }
