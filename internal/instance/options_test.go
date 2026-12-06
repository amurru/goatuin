package instance

import (
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/amurru/goatuin/internal/config"
	"github.com/amurru/goatuin/internal/domain/models"
	"github.com/amurru/goatuin/internal/domain/usage"
	"github.com/amurru/goatuin/internal/provider"
)

// syncBuffer is a goroutine-safe strings.Builder for capturing slog output in
// tests.
type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestOptionsAndGetters pins the composition options and accessor surface:
// every With* option takes effect, nil recorder/observer decay to the null
// ports, and the getters expose what was configured.
func TestOptionsAndGetters(t *testing.T) {
	catalog := models.Catalog{
		Models:       []models.ModelAlias{{Alias: "c", ModelID: "m"}},
		DefaultAlias: "c",
	}
	backend := func(modelID, sessionID string) (provider.Provider, bool) {
		return nil, false
	}
	recorder := NullRecorder{}
	observer := NullObserver{}
	limiter := Limiter{
		Check: func(userID string) (ChargeTarget, error) {
			return ChargeTarget{Kind: ChargeTargetOrg, ID: userID}, nil
		},
		Credits: func(ChargeTarget) *CreditsSnapshot {
			return &CreditsSnapshot{Period: "p"}
		},
	}
	store := InlineToolResults()
	settings := PromptSettings{DevMode: true, SafetyPrompt: "s"}

	inst := New(catalog, backend,
		WithPrompt(settings),
		WithLimiter(limiter),
		WithRecorder(recorder),
		WithObserver(observer),
		WithToolResultStore(store),
	).WithCapabilities([]CapabilityBinding{{Capability: "custom"}})

	if got := inst.Catalog(); len(got.Models) != 1 || got.DefaultAlias != "c" {
		t.Fatalf("Catalog() = %+v, want the configured catalog", got)
	}
	if got := inst.Prompt(); got != settings {
		t.Fatalf("Prompt() = %+v, want %+v", got, settings)
	}
	if len(inst.capabilities) != 1 || inst.capabilities[0].Capability != "custom" {
		t.Fatalf("capabilities = %+v, want the custom binding", inst.capabilities)
	}
	if _, err := inst.CheckLimit("u"); err != nil {
		t.Fatalf("CheckLimit err = %v", err)
	}
	if snap := inst.Credits(ChargeTarget{}); snap == nil || snap.Period != "p" {
		t.Fatalf("Credits() = %+v, want the custom snapshot", snap)
	}

	// Nil recorder/observer decay to the null ports, never nil interfaces.
	niled := New(catalog, backend, WithRecorder(nil), WithObserver(nil))
	if niled.Recorder() == nil || niled.Observer() == nil {
		t.Fatal("nil recorder/observer must decay to null ports")
	}

	// Backend delegates to the closure, including the unknown-model path.
	if _, ok := inst.Backend("m", "s"); ok {
		t.Fatal("Backend() = ok, want false from the test closure")
	}
	var nilBackend *Instance = New(catalog, nil)
	if _, ok := nilBackend.Backend("m", "s"); ok {
		t.Fatal("nil backend must report false")
	}

	// ObserverFromLogger: nil logger yields the null observer.
	if ObserverFromLogger(nil) == nil {
		t.Fatal("ObserverFromLogger(nil) must not be nil")
	}

	// Null ports accept every event without panicking.
	var nullRecorder TurnRecorder = NullRecorder{}
	now := time.Now()
	nullRecorder.RequestReceived(RequestEvent{StartedAt: now})
	nullRecorder.Frame(FrameEvent{At: now})
	nullRecorder.LlmCall(LlmCallEvent{})
	nullRecorder.ServerTool(ServerToolEvent{})
	nullRecorder.Outcome(OutcomeEvent{Usage: usage.Usage{}})
	var nullObserver Observer = NullObserver{}
	nullObserver.LlmCallStarted(0, "m")
	nullObserver.LlmFirstToken(0, time.Millisecond)
	nullObserver.LlmCallCompleted(0, time.Millisecond, nil, 0)
	nullObserver.LlmCallFailed(0, "t", "d", time.Millisecond)
	nullObserver.ServerToolCompleted("n", time.Millisecond, false)
	nullObserver.TurnCompleted("success", 1, time.Millisecond, usage.Usage{})
	nullObserver.NoUsageData()

	if err := (LimitCheckError{Detail: "x"}).Error(); err != "x" {
		t.Fatalf("LimitCheckError.Error() = %q, want the detail", err)
	}
}

// TestFromConfigRoutesProviderLoggerToResponsesBackend proves the operator
// logger injected via WithProviderLogger reaches the Responses decoder: an
// incomplete event's warning is recorded by the configured logger instead of
// the decoder default (review L1 follow-up).
func TestFromConfigRoutesProviderLoggerToResponsesBackend(t *testing.T) {
	cfg, err := config.LoadBytes([]byte(`endpoint = "http://127.0.0.1:11434/v1"

[[models]]
alias = "remote"
model = "responses-model"
protocol = "responses"
`))
	if err != nil {
		t.Fatalf("config.LoadBytes() error = %v", err)
	}

	var logs syncBuffer
	handler := slog.NewTextHandler(&logs, nil)
	inst := FromConfig(cfg, WithProviderLogger(slog.New(handler)))

	selected, ok := inst.Backend("responses-model", "session-1")
	if !ok {
		t.Fatal("Backend(responses-model) = false, want true")
	}
	decoder := selected.NewStreamDecoder()
	decoder.Push([]byte("data: {\"type\":\"response.incomplete\",\"response\":{\"incomplete_details\":{\"reason\":\"max_output_tokens\"}}}\n\n"))

	if !strings.Contains(logs.String(), "max_output_tokens") {
		t.Fatalf("operator log missing the incomplete warning; log = %q", logs.String())
	}
}
