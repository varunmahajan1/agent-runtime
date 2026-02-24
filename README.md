# agent-runtime

**Production safety primitives for multi-agent systems in Go.**

Two self-contained components that every production multi-agent system needs:

1. **Watchdog** — detects stalled agents and escalates through a 4-tier response chain
2. **Tool Enforcer** — per-agent-type RBAC that blocks dangerous tool calls at the platform level (not the prompt level)

```bash
go get github.com/varunmahajan1/agent-runtime
```

---

## Why

### The stalled agent problem

Agents get stuck. A tool call hangs. A model returns a loop. The agent stops sending heartbeats. Without a watchdog, your users stare at a spinner forever.

### The over-privileged agent problem

You tell your QA agent "don't deploy anything" in the system prompt. But what if it hallucinates a `DeployApplication` call anyway? A rule in a prompt is not a security boundary. Tool Enforcer enforces access at the call site — if QA tries to deploy, the call fails hard before it reaches your infrastructure.

---

## Watchdog

### Escalation tiers

```
Idle > WarnAfter (2m)     → Log warning
Idle > NudgeAfter (5m)    → Call NudgeFunc (send reminder to agent)
Idle > EscalateAfter (10m) → Call EscalateFunc (notify human/supervisor)
Idle > TerminateAfter (15m) → Call TerminateFunc (kill the agent)
```

All thresholds are configurable. Each tier fires at most once (except nudge, which respects `MinNudgeInterval` to prevent spam). A heartbeat resets the agent back to `EscalationNone`.

### Quickstart

```go
package main

import (
    "context"
    "log"
    "time"

    runtime "github.com/varunmahajan1/agent-runtime"
)

func main() {
    w := runtime.NewWatchdog(
        runtime.DefaultWatchdogConfig(),
        runtime.WithNudge(func(id, typ string) {
            log.Printf("Nudging stalled agent: %s (%s)", id, typ)
            // e.g. send a message to the agent: "Are you still working?"
        }),
        runtime.WithEscalate(func(id, typ string, stalledFor time.Duration) {
            log.Printf("Agent %s stalled for %s — notifying on-call", id, stalledFor)
            // e.g. send Slack/PagerDuty alert
        }),
        runtime.WithTerminate(func(id, typ string) {
            log.Printf("Terminating agent %s", id)
            // e.g. cancel the agent's context, remove from registry
        }),
    )

    // Register agents when they start
    w.Register("agent-abc", "dev", "orchestrator")

    // Start the watchdog loop
    ctx, cancel := context.WithCancel(context.Background())
    defer cancel()
    go w.Run(ctx)

    // In your agent loop, call Heartbeat after each meaningful step
    for {
        result := doWork()
        w.Heartbeat("agent-abc")
        if result.Done {
            w.Deregister("agent-abc")
            break
        }
    }
}
```

### Custom thresholds

```go
cfg := runtime.WatchdogConfig{
    WarnAfter:        1 * time.Minute,
    NudgeAfter:       3 * time.Minute,
    EscalateAfter:    7 * time.Minute,
    TerminateAfter:   10 * time.Minute,
    TickInterval:     15 * time.Second,
    MinNudgeInterval: 2 * time.Minute,
}
w := runtime.NewWatchdog(cfg, ...)
```

### Inspect state

```go
states := w.StateSnapshot()
for _, s := range states {
    fmt.Printf("Agent %s: level=%s idle=%s\n",
        s.AgentID, s.Level, time.Since(s.LastActivity))
}
```

---

## Tool Enforcer

### Quickstart

```go
enforcer := runtime.NewToolEnforcer(runtime.DefaultRules)

// In your tool dispatch layer:
func callTool(agentType, toolName string, args map[string]any) (string, error) {
    if err := enforcer.Check(agentType, toolName); err != nil {
        return "", err  // returns ErrToolBlocked with reason
    }
    return executeToolImpl(toolName, args)
}
```

### Default rules

| Agent type | Blocked tools |
|---|---|
| `qa` | DeployApplication, DeployPreview, WriteFile, EditFile, DeleteResource, RunMigration, ExposePort, ModifyInfrastructure |
| `infra` | WriteFile, EditFile, RunTests |
| `docs` | DeployApplication, RunShellCommand, DeleteResource |

All other (agentType, toolName) pairs default to **allow**.

### Custom rules

```go
rules := append(runtime.DefaultRules,
    runtime.ToolRule{
        AgentType: "billing",
        ToolName:  "DeleteUser",
        Policy:    runtime.PolicyDeny,
        Reason:    "Billing agents must not delete users",
    },
    runtime.ToolRule{
        AgentType: "billing",
        ToolName:  "RefundPayment",
        Policy:    runtime.PolicyAllow, // explicit allow (first-match wins)
    },
)
enforcer := runtime.NewToolEnforcer(rules)
```

### Utility methods

```go
// Check returns nil or ErrToolBlocked
err := enforcer.Check("qa", "DeployApplication")

// IsAllowed returns bool
ok := enforcer.IsAllowed("qa", "ReadFile")

// Filter your tool list
allTools := []string{"ReadFile", "WriteFile", "DeployApplication", "RunTests"}
allowed := enforcer.AllowedTools("qa", allTools)
denied  := enforcer.DeniedTools("qa", allTools)
```

### Check ErrToolBlocked

```go
if errors.Is(err, runtime.ErrToolBlocked) {
    // Return a helpful message to the agent
}
```

---

## Using both together

```go
w := runtime.NewWatchdog(runtime.DefaultWatchdogConfig(),
    runtime.WithTerminate(func(id, _ string) { cancelAgent(id) }),
)
enforcer := runtime.NewToolEnforcer(runtime.DefaultRules)

// Agent dispatch
func dispatchAgent(agentID, agentType, toolName string, args map[string]any) (string, error) {
    // 1. Check tool access
    if err := enforcer.Check(agentType, toolName); err != nil {
        return "", err
    }
    // 2. Execute
    result, err := executeTool(toolName, args)
    // 3. Report activity
    w.Heartbeat(agentID)
    return result, err
}
```

---

## Requirements

- Go 1.22+
- Zero external dependencies

---

## License

MIT
