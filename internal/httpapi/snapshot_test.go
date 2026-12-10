package httpapi

// Tests for the reloadable snapshot generation (P3-08/3.10).

import (
	"net/http"
	"sync"
	"testing"

	"github.com/amurru/goatuin/internal/config"
)

func TestAtomicSourceSwapAndCurrent(t *testing.T) {
	first := mustSnapshot(t, serverTestConfig)
	source := NewAtomicSource(first)

	if got := source.Current(); got.Config != first.Config {
		t.Fatal("Current() did not return the initial generation")
	}

	second := mustSnapshot(t, serverTestConfigWith(`prompt_fn = "concise"`))
	previous := source.Swap(second)
	if previous.Config != first.Config {
		t.Fatal("Swap() did not return the replaced generation")
	}
	if got := source.Current(); got.Config != second.Config {
		t.Fatal("Current() did not return the swapped generation")
	}
	if got := source.Current().Config.PromptFn; got != config.PromptFnConcise {
		t.Fatalf("PromptFn = %q, want concise", got)
	}
}

// TestAtomicSourceConcurrentReaders exercises the swap under -race: readers
// always see a complete generation, never a torn one.
func TestAtomicSourceConcurrentReaders(t *testing.T) {
	first := mustSnapshot(t, serverTestConfig)
	second := mustSnapshot(t, serverTestConfigWith(`prompt_fn = "concise"`))
	source := NewAtomicSource(first)

	var waitGroup sync.WaitGroup
	for index := 0; index < 8; index++ {
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			for iteration := 0; iteration < 200; iteration++ {
				snapshot := source.Current()
				if snapshot.Config == nil || snapshot.Instance == nil {
					t.Error("Current() returned an incomplete generation")
					return
				}
			}
		}()
	}
	for iteration := 0; iteration < 200; iteration++ {
		source.Swap(second)
		source.Swap(first)
	}
	waitGroup.Wait()
}

// TestServerApplySwapsGeneration proves the server-level Apply path: the next
// request is admitted against the new generation.
func TestServerApplySwapsGeneration(t *testing.T) {
	source := NewAtomicSource(mustSnapshot(t, serverTestConfig))
	seen := make(chan *config.Config, 2)
	server := newTestServer(t, source, nil, func(options *Options) {
		options.Chat = chatHandlerFunc(func(writer http.ResponseWriter, _ *http.Request, scope *Scope) {
			seen <- scope.Config
			writer.WriteHeader(http.StatusOK)
		})
	})

	perform(server, http.MethodPost, RouteChat, `{}`, nil)
	next := mustSnapshot(t, serverTestConfigWith(`prompt_fn = "concise"`))
	if err := server.Apply(next); err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	perform(server, http.MethodPost, RouteChat, `{}`, nil)

	first, second := <-seen, <-seen
	if first.PromptFn != config.PromptFnDefault {
		t.Fatalf("first request PromptFn = %q, want default", first.PromptFn)
	}
	if second.PromptFn != config.PromptFnConcise {
		t.Fatalf("second request PromptFn = %q, want the applied concise", second.PromptFn)
	}
	if server.Current().Config != next.Config {
		t.Fatal("Current() does not reflect the applied generation")
	}
}

// TestServerApplyRejectsStaticSource pins the honest-failure rule: a source
// that cannot be swapped is an error, never a silent no-op.
func TestServerApplyRejectsStaticSource(t *testing.T) {
	server := newTestServer(t, NewStaticSource(mustSnapshot(t, serverTestConfig)), nil, nil)
	if err := server.Apply(mustSnapshot(t, serverTestConfig)); err == nil {
		t.Fatal("Apply(static source) error = nil, want error")
	}
}

// TestAppliedSwapDoesNotAffectInFlightRequest is the 3.10 guarantee at the
// shell level: a request captures one Snapshot at admission and keeps it for
// its whole lifetime, even when a reload lands mid-request.
func TestAppliedSwapDoesNotAffectInFlightRequest(t *testing.T) {
	source := NewAtomicSource(mustSnapshot(t, serverTestConfig))
	started := make(chan struct{})
	release := make(chan struct{})
	done := make(chan *config.Config, 1)

	server := newTestServer(t, source, nil, func(options *Options) {
		options.Chat = chatHandlerFunc(func(writer http.ResponseWriter, _ *http.Request, scope *Scope) {
			close(started)
			<-release
			done <- scope.Config
			writer.WriteHeader(http.StatusOK)
		})
	})

	requestDone := make(chan struct{})
	go func() {
		defer close(requestDone)
		perform(server, http.MethodPost, RouteChat, `{}`, nil)
	}()

	<-started
	if err := server.Apply(mustSnapshot(t, serverTestConfigWith(`prompt_fn = "concise"`))); err != nil {
		t.Fatalf("Apply() error = %v", err)
	}
	close(release)
	<-requestDone

	if captured := <-done; captured.PromptFn != config.PromptFnDefault {
		t.Fatalf("in-flight request saw PromptFn = %q, want its captured default", captured.PromptFn)
	}
	if got := server.Current().Config.PromptFn; got != config.PromptFnConcise {
		t.Fatalf("next request would see PromptFn = %q, want concise", got)
	}
}
