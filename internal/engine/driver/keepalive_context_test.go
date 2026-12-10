package driver

import (
	"testing"
	"time"
)

// TestContextKeepaliveCadenceOverridesDriver proves the per-turn cadence from
// the captured config (D22) wins over the Driver-level default, so a reload
// changes the keepalive interval on the next turn without a restart.
func TestContextKeepaliveCadenceOverridesDriver(t *testing.T) {
	d := New(nil, WithKeepaliveSeconds(15))

	if got := d.keepaliveCadence(Context{KeepaliveSeconds: 2}); got != 2*time.Second {
		t.Fatalf("cadence = %v, want the per-turn 2s", got)
	}
	if got := d.keepaliveCadence(Context{}); got != 15*time.Second {
		t.Fatalf("cadence = %v, want the driver default 15s", got)
	}
	if got := New(nil).keepaliveCadence(Context{}); got != 0 {
		t.Fatalf("cadence = %v, want 0 (policy disabled) when nothing is configured", got)
	}
}
