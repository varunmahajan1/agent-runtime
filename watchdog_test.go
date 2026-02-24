package agentruntime

import (
	"context"
	"testing"
	"time"
)

func TestWatchdog_Heartbeat_ResetsEscalation(t *testing.T) {
	cfg := WatchdogConfig{
		WarnAfter:        50 * time.Millisecond,
		NudgeAfter:       100 * time.Millisecond,
		EscalateAfter:    200 * time.Millisecond,
		TerminateAfter:   300 * time.Millisecond,
		TickInterval:     20 * time.Millisecond,
		MinNudgeInterval: 10 * time.Millisecond,
	}

	w := NewWatchdog(cfg)
	w.Register("agent-1", "dev", "")

	ctx, cancel := context.WithCancel(context.Background())
	go w.Run(ctx)
	defer cancel()

	// Let it reach warn level
	time.Sleep(80 * time.Millisecond)

	states := w.StateSnapshot()
	if len(states) == 0 {
		t.Fatal("expected at least one agent state")
	}
	if states[0].Level < EscalationWarn {
		t.Errorf("expected warn level, got %v", states[0].Level)
	}

	// Heartbeat should reset
	w.Heartbeat("agent-1")
	states = w.StateSnapshot()
	if states[0].Level != EscalationNone {
		t.Errorf("expected escalation reset to none, got %v", states[0].Level)
	}
}

func TestWatchdog_Terminate_CallsCallback(t *testing.T) {
	terminated := make(chan string, 1)

	cfg := WatchdogConfig{
		WarnAfter:        10 * time.Millisecond,
		NudgeAfter:       20 * time.Millisecond,
		EscalateAfter:    30 * time.Millisecond,
		TerminateAfter:   40 * time.Millisecond,
		TickInterval:     5 * time.Millisecond,
		MinNudgeInterval: 5 * time.Millisecond,
	}

	w := NewWatchdog(cfg,
		WithTerminate(func(id, typ string) { terminated <- id }),
	)
	w.Register("agent-2", "dev", "")

	ctx, cancel := context.WithCancel(context.Background())
	go w.Run(ctx)
	defer cancel()

	select {
	case id := <-terminated:
		if id != "agent-2" {
			t.Errorf("expected agent-2, got %s", id)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("timeout waiting for termination callback")
	}
}

func TestWatchdog_Deregister(t *testing.T) {
	w := NewWatchdog(DefaultWatchdogConfig())
	w.Register("agent-3", "qa", "")
	w.Deregister("agent-3")

	states := w.StateSnapshot()
	for _, s := range states {
		if s.AgentID == "agent-3" {
			t.Error("agent-3 should have been deregistered")
		}
	}
}
