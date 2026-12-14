package alerts

import (
	"fmt"
	"sync"
	"testing"
	"time"
)

// TestEngineActiveAlertsCopyIsDetached proves that a change of the value that
// ActiveAlerts returns never changes the state of the engine (GH-7036).
func TestEngineActiveAlertsCopyIsDetached(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(s *ActiveAlertSnapshot)
	}{
		{"title", func(s *ActiveAlertSnapshot) { s.Alert.Title = "changed" }},
		{"message", func(s *ActiveAlertSnapshot) { s.Alert.Message = "changed" }},
		{"metadata value", func(s *ActiveAlertSnapshot) { s.Alert.Metadata["k"] = "changed" }},
		{"metadata new key", func(s *ActiveAlertSnapshot) { s.Alert.Metadata["new"] = "x" }},
		{"channel name", func(s *ActiveAlertSnapshot) { s.Channels[0] = "changed" }},
		{"rule name", func(s *ActiveAlertSnapshot) { s.RuleName = "changed" }},
		{"acked at", func(s *ActiveAlertSnapshot) { *s.Alert.AckedAt = time.Unix(1, 0) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			engine, _ := newResolutionTestEngine(t, nil, 0)
			fireConfigError(engine, "adapter:github")

			// Give the stored alert metadata and an acked time, so the copy of
			// both is under test.
			acked := time.Unix(1000, 0)
			engine.mu.Lock()
			for _, a := range engine.activeAlerts {
				a.alert.Metadata = map[string]string{"k": "v"}
				a.alert.AckedAt = &acked
			}
			engine.mu.Unlock()

			before := engine.ActiveAlerts()
			if len(before) != 1 {
				t.Fatalf("ActiveAlerts() = %d entries, want 1", len(before))
			}
			if before[0].RuleName != "config-error" || before[0].Alert.Source != "adapter:github" {
				t.Fatalf("entry = %+v, want rule config-error, source adapter:github", before[0])
			}
			if len(before[0].Channels) != 1 || before[0].Channels[0] != "test-channel" {
				t.Fatalf("channels = %v, want [test-channel]", before[0].Channels)
			}

			tt.mutate(&before[0])

			after := engine.ActiveAlerts()
			if len(after) != 1 {
				t.Fatalf("ActiveAlerts() after the change = %d entries, want 1", len(after))
			}
			got := after[0]
			if got.RuleName != "config-error" {
				t.Errorf("rule name = %q, want config-error", got.RuleName)
			}
			if got.Alert.Title == "changed" || got.Alert.Message == "changed" {
				t.Errorf("alert text changed in the engine: %+v", got.Alert)
			}
			if len(got.Alert.Metadata) != 1 || got.Alert.Metadata["k"] != "v" {
				t.Errorf("metadata = %v, want map[k:v]", got.Alert.Metadata)
			}
			if len(got.Channels) != 1 || got.Channels[0] != "test-channel" {
				t.Errorf("channels = %v, want [test-channel]", got.Channels)
			}
			if got.Alert.AckedAt == nil || !got.Alert.AckedAt.Equal(acked) {
				t.Errorf("acked at = %v, want %v", got.Alert.AckedAt, acked)
			}
		})
	}
}

// TestEngineActiveAlertsNoRaceWithFire reads the active alerts while alerts
// fire and resolve; run with -race (GH-7036).
func TestEngineActiveAlertsNoRaceWithFire(t *testing.T) {
	engine, _ := newResolutionTestEngine(t, nil, 0)

	const n = 50
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < n; i++ {
			source := fmt.Sprintf("adapter:a%d", i%5)
			fireConfigError(engine, source)
			if i%3 == 0 {
				fireConfigHealthy(engine, source)
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < n; i++ {
			for _, s := range engine.ActiveAlerts() {
				_ = s.Alert.Message
				_ = len(s.Alert.Metadata)
			}
			_ = engine.GetAlertHistory(10)
		}
	}()
	wg.Wait()

	if got := engine.ActiveAlerts(); len(got) > 5 {
		t.Errorf("ActiveAlerts() = %d entries, want at most 5 (one for each source)", len(got))
	}
}
