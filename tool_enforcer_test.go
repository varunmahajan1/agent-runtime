package agentruntime

import (
	"errors"
	"testing"
)

func TestToolEnforcer_DefaultRules_QABlocked(t *testing.T) {
	e := NewToolEnforcer(DefaultRules)

	blockedTools := []string{
		"DeployApplication", "DeployPreview", "WriteFile",
		"DeleteResource", "RunMigration",
	}
	for _, tool := range blockedTools {
		if err := e.Check("qa", tool); err == nil {
			t.Errorf("expected qa/%s to be blocked", tool)
		} else if !errors.Is(err, ErrToolBlocked) {
			t.Errorf("expected ErrToolBlocked, got %v", err)
		}
	}
}

func TestToolEnforcer_DefaultRules_QAAllowed(t *testing.T) {
	e := NewToolEnforcer(DefaultRules)

	allowedTools := []string{"ReadFile", "RunTests", "ListFiles", "SearchCode"}
	for _, tool := range allowedTools {
		if err := e.Check("qa", tool); err != nil {
			t.Errorf("expected qa/%s to be allowed, got %v", tool, err)
		}
	}
}

func TestToolEnforcer_UnknownAgentDefaults_Allow(t *testing.T) {
	e := NewToolEnforcer(DefaultRules)

	if err := e.Check("unknown-agent", "AnyTool"); err != nil {
		t.Errorf("unknown agent should default to allow, got %v", err)
	}
}

func TestToolEnforcer_AllowedTools(t *testing.T) {
	e := NewToolEnforcer(DefaultRules)

	all := []string{"ReadFile", "WriteFile", "DeployApplication", "RunTests"}
	allowed := e.AllowedTools("qa", all)

	for _, tool := range allowed {
		if tool == "WriteFile" || tool == "DeployApplication" {
			t.Errorf("tool %s should not appear in allowed list for qa", tool)
		}
	}

	if len(allowed) == 0 {
		t.Error("expected at least some tools to be allowed for qa")
	}
}

func TestToolEnforcer_CustomRule(t *testing.T) {
	rules := append(DefaultRules, ToolRule{
		AgentType: "billing",
		ToolName:  "DeleteUser",
		Policy:    PolicyDeny,
		Reason:    "Billing agents must not delete users",
	})
	e := NewToolEnforcer(rules)

	if err := e.Check("billing", "DeleteUser"); err == nil {
		t.Error("expected billing/DeleteUser to be blocked")
	}

	// Other agents not affected
	if err := e.Check("dev", "DeleteUser"); err != nil {
		t.Errorf("dev/DeleteUser should not be blocked by billing rule: %v", err)
	}
}

func TestToolEnforcer_IsAllowed(t *testing.T) {
	e := NewToolEnforcer(DefaultRules)

	if e.IsAllowed("qa", "DeployApplication") {
		t.Error("qa/DeployApplication should not be allowed")
	}
	if !e.IsAllowed("qa", "ReadFile") {
		t.Error("qa/ReadFile should be allowed")
	}
}
