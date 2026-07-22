# agent-runtime

**Production safety primitives for multi-agent systems in Go.**

Four self-contained, composable components that every production multi-agent system needs:

1. **Watchdog** — detects stalled agents and escalates through a 4-tier response chain
2. **Tool Enforcer** — per-agent-type RBAC that blocks dangerous tool calls at the platform level (not the prompt level)
3. **Risk classes** — an ordered tool taxonomy (read-only → modify → destructive → irreversible) with a safe-by-default fallback
4. **Approval gate** — async human-in-the-loop approval for high-risk calls, delivered over any channel, with idempotent decisions

```bash
go get github.com/varunmahajan1/agent-runtime
```

---

## Why

### The stalled agent problem

Agents get stuck. A tool call hangs. A model returns a loop. The agent stops sending heartbeats. Without a watchdog, your users stare at a spinner forever.

### The over-privileged agent problem

You tell your QA agent "don't deploy anything" in the system prompt. But what if it hallucinates a `DeployApplication` call anyway? A rule in a prompt is not a security boundary. Tool Enforcer enforces access at the call site — if QA tries to deploy, the call fails hard before it reaches your infrastructure.

### The "should a human see this first?" problem

Some calls a role IS allowed to make still shouldn't fire unattended: sending money, emailing a customer, deleting a production resource, deploying. Risk classes let you rank tools by blast radius; the Approval gate pauses any call at or above a threshold and routes it to a human — over Slack, a web inbox, chat, whatever — then resumes from the callback. The two are layered: the enforcer is the hard boundary (may this role EVER), the gate is the soft checkpoint (does THIS call need a human).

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

## Risk classes

Not all tools are equally dangerous. `ReadFile` observes; `SendMoney` cannot be undone. Rank them:

```
RiskReadOnly  <  RiskModify  <  RiskDestructive  <  RiskIrreversible
```

The classes are **ordered integers**, so a threshold comparison is all you need to decide whether a call deserves human review.

```go
reg := runtime.NewRiskRegistry().
    Register("ReadFile", runtime.RiskReadOnly).
    Register("WriteFile", runtime.RiskModify).
    Register("DeleteResource", runtime.RiskDestructive).
    Register("SendMoney", runtime.RiskIrreversible)

reg.ClassOf("SendMoney")                              // RiskIrreversible
reg.RequiresApproval("WriteFile", runtime.RiskDestructive) // false
reg.RequiresApproval("SendMoney", runtime.RiskDestructive) // true
```

### Safe by default

An **unregistered** tool does NOT fall back to `RiskReadOnly`. It falls back to `RiskModify` — the default is deliberately cautious, because assuming an unfamiliar tool is harmless is exactly the mistake this taxonomy exists to prevent. Under a typical `RiskModify` threshold, an unknown tool requires approval until you classify it.

```go
reg.ClassOf("SomeToolYouForgotToRegister") // RiskModify, not RiskReadOnly

// Override only if you have a reason to:
reg.SetDefault(runtime.RiskIrreversible)
```

`ParseRiskClass` round-trips the `String()` form and returns an error (never a silent read-only) for unrecognized input.

---

## Approval gate

`ApprovalGate` composes a `RiskRegistry` + a threshold + an `ApprovalStore` + a `Notifier`. On a below-threshold call it returns `nil` immediately; on an at-or-above-threshold call it creates a pending request, notifies a human, and returns a typed `ErrApprovalPending{ID}`. The callback side calls `Resolve`.

```go
gate := runtime.NewApprovalGate(
    reg,                       // the RiskRegistry above
    runtime.RiskDestructive,   // threshold: gate destructive & irreversible
    runtime.NewInMemoryApprovalStore(),
    slackNotifier{},           // your Notifier implementation
)

// Request side — in your tool dispatch layer:
err := gate.Check(ctx, userID, agentID, "DeleteResource", "delete prod bucket assets-2024")
var pending runtime.ErrApprovalPending
switch {
case err == nil:
    result, err := executeTool(...)      // below threshold — proceed
case errors.As(err, &pending):
    suspendToolCall(pending.ID)          // a human was asked; resume later
default:
    return err                           // real error
}

// Callback side — when the human clicks Approve in Slack/web:
decision, err := gate.Resolve(ctx, approvalID, userID, true, "alice")
if decision.Status == runtime.StatusApproved {
    resumeToolCall(approvalID)
}
```

### The Notifier

Any channel that can deliver a prompt implements one method:

```go
type Notifier interface {
    SendApprovalPrompt(ctx context.Context, userID, approvalID, summary string) error
}
```

Slack bot, web inbox, SMS, in-app chat — the gate doesn't care.

### Idempotency lives in the WHERE clause

`Decide` is idempotent: the **first** decision on a pending, unexpired request wins, and any repeat — a double-click, a retried webhook, a decision on an already-expired row — returns that same decision with **no error**. In a SQL-backed store you don't need a dedup cache; you need one guarded `UPDATE`:

```sql
UPDATE approvals
   SET status = $1, decided_at = NOW(), decided_by = $4
 WHERE id = $2 AND user_id = $3
   AND status = 'pending' AND expires_at > NOW();
-- 0 rows affected  →  already decided or expired: SELECT and return the existing row.
```

The bundled `InMemoryApprovalStore` mirrors these exact semantics (its critical section IS the WHERE clause), so tests and single-process deployments behave identically to production.

### Security: the callback payload carries ONLY the ID

When the human acts, your callback must send back **only the approval ID** (plus the user identity from your authenticated session). Authorization is re-derived from the user-scoped store row — never trusted from the payload. A payload that also asserted "approved by userX" would be forgeable; an opaque ID plus a server-side, user-scoped lookup is not. A decide by anyone other than the owning user returns `ErrApprovalNotFound` — the store never even confirms that another user's request exists.

### Composing with the Tool Enforcer

The two answer different questions, so run both, in order:

```go
func dispatch(ctx context.Context, agentID, agentType, userID, tool, summary string) (string, error) {
    // 1. ToolEnforcer — may this ROLE ever use this tool? (hard boundary)
    if err := enforcer.Check(agentType, tool); err != nil {
        return "", err // ErrToolBlocked — never reaches infrastructure
    }
    // 2. ApprovalGate — does THIS specific call need a human? (soft checkpoint)
    if err := gate.Check(ctx, userID, agentID, tool, summary); err != nil {
        return "", err // ErrApprovalPending — suspend and await Resolve
    }
    // 3. Execute
    return executeTool(tool)
}
```

The enforcer stops a call the role should never make; the gate pauses a call the role may make but a human should see first.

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

---

## Related projects

Sibling building blocks for production LLM and agent systems, under [github.com/varunmahajan1](https://github.com/varunmahajan1):

- [llm-meter](https://github.com/varunmahajan1/llm-meter) — token accounting and cost metering for LLM calls
- [agent-stream](https://github.com/varunmahajan1/agent-stream) — streaming primitives for multi-agent output
- [promptshield](https://github.com/varunmahajan1/promptshield) — prompt-injection and jailbreak defenses
- [llm-failover](https://github.com/varunmahajan1/llm-failover) — provider failover and retry for LLM APIs
- [ssrfguard](https://github.com/varunmahajan1/ssrfguard) — SSRF-safe outbound HTTP for agent tools
- [timeanchor](https://github.com/varunmahajan1/timeanchor) — deterministic time grounding for LLM prompts
- [channelfmt](https://github.com/varunmahajan1/channelfmt) — per-channel message formatting (Slack, WhatsApp, web)
