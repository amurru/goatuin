package store

// Retention loop tests (P3-02): the sweep runs at boot, repeats on the
// interval, logs its counts, and survives a failing sweep.

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// retainerFunc adapts a function to Retainer.
type retainerFunc func(context.Context, RetentionPolicy) (RetentionResult, error)

func (f retainerFunc) Prune(ctx context.Context, policy RetentionPolicy) (RetentionResult, error) {
	return f(ctx, policy)
}

func TestRunRetentionPrunesAtBootAndDailyAndLogsCounts(t *testing.T) {
	var logOutput bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logOutput, nil))

	calls := make(chan RetentionPolicy, 8)
	retainer := retainerFunc(func(_ context.Context, policy RetentionPolicy) (RetentionResult, error) {
		calls <- policy
		return RetentionResult{RequestLogDeleted: 3, UsageEventsRolledUp: 5, UsageEventsDeleted: 5}, nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		RunRetention(ctx, retainer, DefaultRetentionPolicy(), logger, time.Millisecond)
		close(done)
	}()

	first := <-calls // boot sweep
	if first != DefaultRetentionPolicy() {
		t.Fatalf("boot sweep policy = %+v, want the default", first)
	}
	<-calls // one interval tick
	cancel()
	<-done

	logged := logOutput.String()
	for _, field := range []string{
		"store retention pruned",
		"request_log_deleted=3",
		"usage_events_rolled_up=5",
		"usage_events_deleted=5",
	} {
		if !strings.Contains(logged, field) {
			t.Errorf("retention log missing %q:\n%s", field, logged)
		}
	}
}

func TestRunRetentionContinuesAfterFailure(t *testing.T) {
	var logOutput bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logOutput, nil))

	calls := make(chan struct{}, 8)
	retainer := retainerFunc(func(context.Context, RetentionPolicy) (RetentionResult, error) {
		calls <- struct{}{}
		return RetentionResult{}, errors.New("disk on fire")
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		RunRetention(ctx, retainer, DefaultRetentionPolicy(), logger, time.Millisecond)
		close(done)
	}()

	<-calls
	<-calls // a failed sweep does not stop the loop
	cancel()
	<-done

	if !strings.Contains(logOutput.String(), "store retention failed") {
		t.Errorf("failed sweep was not logged:\n%s", logOutput.String())
	}
}

func TestRunRetentionStopsOnContextCancel(t *testing.T) {
	calls := make(chan struct{}, 1)
	retainer := retainerFunc(func(context.Context, RetentionPolicy) (RetentionResult, error) {
		calls <- struct{}{}
		return RetentionResult{}, nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		RunRetention(ctx, retainer, DefaultRetentionPolicy(), nil, time.Hour)
		close(done)
	}()
	<-calls
	cancel()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RunRetention did not return after cancellation")
	}
}
