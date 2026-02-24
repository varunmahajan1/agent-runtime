// Package agentruntime provides production safety primitives for multi-agent systems.
//
// The Watchdog detects stalled agents and escalates through a configurable
// 4-tier response chain before terminating the offending agent.
//
// The ToolEnforcer implements per-agent-type RBAC for tool calls, ensuring
// (for example) that QA agents can never trigger deployments.
package agentruntime

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// EscalationLevel tracks how far the watchdog has progressed for a stalled agent.
type EscalationLevel int

const (
	EscalationNone      EscalationLevel = 0 // Agent is healthy
	EscalationWarn      EscalationLevel = 1 // Warning logged
	EscalationNudge     EscalationLevel = 2 // Agent nudged via callback
	EscalationEscalate  EscalationLevel = 3 // Human/supervisor notified
	EscalationTerminate EscalationLevel = 4 // Agent terminated
)

func (e EscalationLevel) String() string {
	switch e {
	case EscalationNone:
		return "none"
	case EscalationWarn:
		return "warn"
	case EscalationNudge:
		return "nudge"
	case EscalationEscalate:
		return "escalate"
	case EscalationTerminate:
		return "terminate"
	default:
		return "unknown"
	}
}

// AgentState holds runtime tracking information for a registered agent.
type AgentState struct {
	AgentID      string
	AgentType    string
	ParentAgent  string          // Agent that spawned this one
	LastActivity time.Time
	Level        EscalationLevel
	LastNudge    time.Time
	IsTerminated bool
}

// WatchdogConfig holds timing thresholds for the watchdog daemon.
type WatchdogConfig struct {
	// WarnAfter is how long without activity before logging a warning.
	WarnAfter time.Duration
	// NudgeAfter is how long before sending a nudge callback.
	NudgeAfter time.Duration
	// EscalateAfter is how long before notifying the escalation callback.
	EscalateAfter time.Duration
	// TerminateAfter is how long before marking the agent for termination.
	TerminateAfter time.Duration
	// TickInterval controls how often the watchdog loop runs.
	TickInterval time.Duration
	// MinNudgeInterval prevents nudge spam.
	MinNudgeInterval time.Duration
}

// DefaultWatchdogConfig returns conservative production defaults.
func DefaultWatchdogConfig() WatchdogConfig {
	return WatchdogConfig{
		WarnAfter:        2 * time.Minute,
		NudgeAfter:       5 * time.Minute,
		EscalateAfter:    10 * time.Minute,
		TerminateAfter:   15 * time.Minute,
		TickInterval:     30 * time.Second,
		MinNudgeInterval: 3 * time.Minute,
	}
}

// NudgeFunc is called when an agent is nudged.
// Implementations might send the agent a reminder message or restart it.
type NudgeFunc func(agentID, agentType string)

// EscalateFunc is called when an escalation is triggered.
// Implementations might notify a human operator or a supervisor agent.
type EscalateFunc func(agentID, agentType string, stalledFor time.Duration)

// TerminateFunc is called when an agent is terminated.
// Implementations should stop the agent process / goroutine.
type TerminateFunc func(agentID, agentType string)

// Watchdog monitors agent activity and escalates when agents stall.
//
// Usage:
//
//	w := agentruntime.NewWatchdog(agentruntime.DefaultWatchdogConfig(),
//	    agentruntime.WithNudge(func(id, typ string) { sendReminder(id) }),
//	    agentruntime.WithEscalate(func(id, typ string, d time.Duration) { notifyHuman(id) }),
//	    agentruntime.WithTerminate(func(id, typ string) { killAgent(id) }),
//	)
//
//	w.Register("agent-42", "dev", "orchestrator")
//	defer w.Deregister("agent-42")
//
//	// Call from inside the agent loop:
//	w.Heartbeat("agent-42")
//
//	ctx, cancel := context.WithCancel(context.Background())
//	go w.Run(ctx)
type Watchdog struct {
	cfg       WatchdogConfig
	agents    map[string]*AgentState
	mu        sync.Mutex
	onNudge    NudgeFunc
	onEscalate EscalateFunc
	onTerminate TerminateFunc
}

// WatchdogOption is a functional option for NewWatchdog.
type WatchdogOption func(*Watchdog)

// WithNudge sets the callback invoked when an agent is nudged.
func WithNudge(fn NudgeFunc) WatchdogOption {
	return func(w *Watchdog) { w.onNudge = fn }
}

// WithEscalate sets the callback invoked when escalation is triggered.
func WithEscalate(fn EscalateFunc) WatchdogOption {
	return func(w *Watchdog) { w.onEscalate = fn }
}

// WithTerminate sets the callback invoked when an agent is terminated.
func WithTerminate(fn TerminateFunc) WatchdogOption {
	return func(w *Watchdog) { w.onTerminate = fn }
}

// NewWatchdog creates a Watchdog with the given config and options.
func NewWatchdog(cfg WatchdogConfig, opts ...WatchdogOption) *Watchdog {
	w := &Watchdog{
		cfg:    cfg,
		agents: make(map[string]*AgentState),
	}
	for _, opt := range opts {
		opt(w)
	}
	return w
}

// Register adds an agent to watchdog monitoring.
func (w *Watchdog) Register(agentID, agentType, parentAgent string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.agents[agentID] = &AgentState{
		AgentID:      agentID,
		AgentType:    agentType,
		ParentAgent:  parentAgent,
		LastActivity: time.Now(),
	}
	slog.Info("watchdog: registered agent", "id", agentID, "type", agentType)
}

// Deregister removes an agent from watchdog monitoring.
func (w *Watchdog) Deregister(agentID string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.agents, agentID)
	slog.Info("watchdog: deregistered agent", "id", agentID)
}

// Heartbeat updates the last-activity timestamp for an agent.
// Call this from inside the agent loop after each meaningful step.
func (w *Watchdog) Heartbeat(agentID string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if state, ok := w.agents[agentID]; ok {
		state.LastActivity = time.Now()
		if state.Level > EscalationNone {
			slog.Info("watchdog: agent recovered", "id", agentID)
			state.Level = EscalationNone
		}
	}
}

// Run starts the watchdog loop. Call in a goroutine; stops when ctx is cancelled.
func (w *Watchdog) Run(ctx context.Context) {
	ticker := time.NewTicker(w.cfg.TickInterval)
	defer ticker.Stop()
	slog.Info("watchdog: started", "tick", w.cfg.TickInterval)
	for {
		select {
		case <-ctx.Done():
			slog.Info("watchdog: stopped")
			return
		case <-ticker.C:
			w.tick()
		}
	}
}

// StateSnapshot returns a copy of all agent states (safe for inspection).
func (w *Watchdog) StateSnapshot() []AgentState {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]AgentState, 0, len(w.agents))
	for _, s := range w.agents {
		out = append(out, *s)
	}
	return out
}

// tick evaluates each agent and escalates as needed.
func (w *Watchdog) tick() {
	w.mu.Lock()
	defer w.mu.Unlock()

	now := time.Now()
	for _, state := range w.agents {
		if state.IsTerminated {
			continue
		}
		idle := now.Sub(state.LastActivity)
		w.maybeEscalate(state, idle, now)
	}
}

func (w *Watchdog) maybeEscalate(state *AgentState, idle time.Duration, now time.Time) {
	switch {
	case idle >= w.cfg.TerminateAfter && state.Level < EscalationTerminate:
		state.Level = EscalationTerminate
		state.IsTerminated = true
		slog.Warn("watchdog: terminating agent",
			"id", state.AgentID, "type", state.AgentType, "idle", idle)
		if w.onTerminate != nil {
			w.onTerminate(state.AgentID, state.AgentType)
		}

	case idle >= w.cfg.EscalateAfter && state.Level < EscalationEscalate:
		state.Level = EscalationEscalate
		slog.Warn("watchdog: escalating agent",
			"id", state.AgentID, "type", state.AgentType, "idle", idle)
		if w.onEscalate != nil {
			w.onEscalate(state.AgentID, state.AgentType, idle)
		}

	case idle >= w.cfg.NudgeAfter && state.Level < EscalationNudge:
		if now.Sub(state.LastNudge) >= w.cfg.MinNudgeInterval {
			state.Level = EscalationNudge
			state.LastNudge = now
			slog.Info("watchdog: nudging agent",
				"id", state.AgentID, "type", state.AgentType, "idle", idle)
			if w.onNudge != nil {
				w.onNudge(state.AgentID, state.AgentType)
			}
		}

	case idle >= w.cfg.WarnAfter && state.Level < EscalationWarn:
		state.Level = EscalationWarn
		slog.Warn("watchdog: agent stalled",
			"id", state.AgentID, "type", state.AgentType, "idle", fmt.Sprintf("%.0fs", idle.Seconds()))
	}
}
