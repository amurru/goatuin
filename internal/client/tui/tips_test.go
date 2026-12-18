package tui

import "testing"

func TestTipsHaveUniqueIDs(t *testing.T) {
	seen := map[string]bool{}
	for _, tip := range Tips {
		if seen[tip.ID] {
			t.Fatalf("duplicate tip id %q", tip.ID)
		}
		seen[tip.ID] = true
	}
}

func TestRotationWalksInOrderAndWraps(t *testing.T) {
	context := &TipContext{CommandExecution: true}
	var relevant []string
	for _, tip := range Tips {
		if tip.Relevant == nil || tip.Relevant(context) {
			relevant = append(relevant, tip.ID)
		}
	}
	if len(relevant) < 2 {
		t.Fatal("need at least two relevant tips")
	}

	rotation := NewTipRotationAt(0)
	for _, expected := range append(relevant, relevant...) {
		tip := rotation.Next(context)
		if tip == nil || tip.ID != expected {
			t.Fatalf("got %v, want %s", tip, expected)
		}
	}
}

func TestIrrelevantTipsAreSkipped(t *testing.T) {
	modelIndex := indexOfTip(t, "model")
	rotation := NewTipRotationAt(modelIndex)
	tip := rotation.Next(&TipContext{ModelSet: true, CommandExecution: true})
	if tip != nil && tip.ID == "model" {
		t.Fatal("model tip shown when a model is set")
	}
}

func TestSendCwdTipRespectsBothSpellings(t *testing.T) {
	sendCwdIndex := indexOfTip(t, "send-cwd")
	rotation := NewTipRotationAt(sendCwdIndex)
	if tip := rotation.Next(&TipContext{SendCwd: true, CommandExecution: true}); tip != nil && tip.ID == "send-cwd" {
		t.Fatal("send-cwd tip shown when send_cwd is on")
	}
}

func indexOfTip(t *testing.T, id string) int {
	t.Helper()
	for i, tip := range Tips {
		if tip.ID == id {
			return i
		}
	}
	t.Fatalf("no tip %q", id)
	return 0
}
