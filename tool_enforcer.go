package agentruntime

import (
	"errors"
	"fmt"
)

// ErrToolBlocked is returned when an agent attempts to use a blocked tool.
var ErrToolBlocked = errors.New("tool blocked for agent type")

// ToolPolicy is the disposition applied to a (agentType, toolName) pair.
type ToolPolicy string

const (
	PolicyAllow ToolPolicy = "allow"
	PolicyDeny  ToolPolicy = "deny"
)

// ToolRule associates a tool name with a policy for an agent type.
// Rules are evaluated in order; the FIRST matching rule wins.
// An unmatched (agentType, toolName) pair defaults to ALLOW.
type ToolRule struct {
	AgentType string
	ToolName  string
	Policy    ToolPolicy
	// Reason is included in the ErrToolBlocked error message.
	Reason string
}

// DefaultRules encodes a sensible baseline policy for common agent types.
// Override or extend this slice in your own ToolEnforcer.
//
// Agent types used here:
//   - "qa"     — read-only quality assurance agent
//   - "infra"  — infrastructure/deployment agent
//   - "docs"   — documentation agent
var DefaultRules = []ToolRule{
	// ── QA: read-only observer ────────────────────────────────────────────
	{AgentType: "qa", ToolName: "DeployApplication", Policy: PolicyDeny,
		Reason: "QA agents are read-only and cannot deploy applications"},
	{AgentType: "qa", ToolName: "DeployPreview", Policy: PolicyDeny,
		Reason: "QA agents cannot trigger preview deployments"},
	{AgentType: "qa", ToolName: "ExposePort", Policy: PolicyDeny,
		Reason: "QA agents cannot expose ports"},
	{AgentType: "qa", ToolName: "ModifyInfrastructure", Policy: PolicyDeny,
		Reason: "QA agents cannot modify infrastructure"},
	{AgentType: "qa", ToolName: "DeleteResource", Policy: PolicyDeny,
		Reason: "QA agents cannot delete resources"},
	{AgentType: "qa", ToolName: "WriteFile", Policy: PolicyDeny,
		Reason: "QA agents cannot write files — use read tools only"},
	{AgentType: "qa", ToolName: "RunMigration", Policy: PolicyDeny,
		Reason: "QA agents cannot run database migrations"},

	// ── Infra: no code authoring ──────────────────────────────────────────
	{AgentType: "infra", ToolName: "WriteFile", Policy: PolicyDeny,
		Reason: "Infra agents should not author application code"},
	{AgentType: "infra", ToolName: "EditFile", Policy: PolicyDeny,
		Reason: "Infra agents should not edit application code"},
	{AgentType: "infra", ToolName: "RunTests", Policy: PolicyDeny,
		Reason: "Infra agents should not run test suites directly"},

	// ── Docs: no execution ────────────────────────────────────────────────
	{AgentType: "docs", ToolName: "DeployApplication", Policy: PolicyDeny,
		Reason: "Docs agents cannot deploy applications"},
	{AgentType: "docs", ToolName: "RunShellCommand", Policy: PolicyDeny,
		Reason: "Docs agents cannot run shell commands"},
	{AgentType: "docs", ToolName: "DeleteResource", Policy: PolicyDeny,
		Reason: "Docs agents cannot delete resources"},
}

// ToolEnforcer checks whether an agent type is allowed to call a given tool.
//
// Rules are evaluated in order; first match wins; default is ALLOW.
//
// Usage:
//
//	enforcer := agentruntime.NewToolEnforcer(agentruntime.DefaultRules)
//
//	if err := enforcer.Check("qa", "DeployApplication"); err != nil {
//	    return err   // returns ErrToolBlocked with reason
//	}
//
// Adding custom rules:
//
//	rules := append(agentruntime.DefaultRules, agentruntime.ToolRule{
//	    AgentType: "billing",
//	    ToolName:  "DeleteUser",
//	    Policy:    agentruntime.PolicyDeny,
//	    Reason:    "Billing agents must not delete users",
//	})
//	enforcer := agentruntime.NewToolEnforcer(rules)
type ToolEnforcer struct {
	rules []ToolRule
}

// NewToolEnforcer creates a ToolEnforcer with the given rules.
// Pass DefaultRules as a starting point and extend as needed.
func NewToolEnforcer(rules []ToolRule) *ToolEnforcer {
	return &ToolEnforcer{rules: rules}
}

// Check returns nil if the agent is allowed to call the tool,
// or a wrapped ErrToolBlocked error if it is denied.
func (e *ToolEnforcer) Check(agentType, toolName string) error {
	for _, rule := range e.rules {
		if rule.AgentType == agentType && rule.ToolName == toolName {
			if rule.Policy == PolicyDeny {
				return fmt.Errorf("%w: agent=%q tool=%q — %s",
					ErrToolBlocked, agentType, toolName, rule.Reason)
			}
			return nil // explicit allow
		}
	}
	return nil // default: allow
}

// IsAllowed is a convenience wrapper around Check that returns a bool.
func (e *ToolEnforcer) IsAllowed(agentType, toolName string) bool {
	return e.Check(agentType, toolName) == nil
}

// AllowedTools returns the list of tools NOT blocked for the given agent type.
// Pass the full list of available tools in your system.
func (e *ToolEnforcer) AllowedTools(agentType string, allTools []string) []string {
	allowed := make([]string, 0, len(allTools))
	for _, tool := range allTools {
		if e.IsAllowed(agentType, tool) {
			allowed = append(allowed, tool)
		}
	}
	return allowed
}

// DeniedTools returns the list of tools blocked for the given agent type.
func (e *ToolEnforcer) DeniedTools(agentType string, allTools []string) []string {
	denied := make([]string, 0)
	for _, tool := range allTools {
		if !e.IsAllowed(agentType, tool) {
			denied = append(denied, tool)
		}
	}
	return denied
}
