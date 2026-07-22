package agentruntime

import "testing"

func TestRiskClass_Ordering(t *testing.T) {
	if !(RiskReadOnly < RiskModify &&
		RiskModify < RiskDestructive &&
		RiskDestructive < RiskIrreversible) {
		t.Fatalf("risk classes are not strictly ordered: %d %d %d %d",
			RiskReadOnly, RiskModify, RiskDestructive, RiskIrreversible)
	}
}

func TestRiskClass_String(t *testing.T) {
	cases := map[RiskClass]string{
		RiskReadOnly:     "read_only",
		RiskModify:       "modify",
		RiskDestructive:  "destructive",
		RiskIrreversible: "irreversible",
		RiskClass(99):    "unknown",
	}
	for class, want := range cases {
		if got := class.String(); got != want {
			t.Errorf("RiskClass(%d).String() = %q, want %q", class, got, want)
		}
	}
}

func TestParseRiskClass_RoundTrip(t *testing.T) {
	for _, class := range []RiskClass{RiskReadOnly, RiskModify, RiskDestructive, RiskIrreversible} {
		got, err := ParseRiskClass(class.String())
		if err != nil {
			t.Errorf("ParseRiskClass(%q) errored: %v", class.String(), err)
		}
		if got != class {
			t.Errorf("round trip mismatch: %q -> %v, want %v", class.String(), got, class)
		}
	}
}

func TestParseRiskClass_Unknown(t *testing.T) {
	got, err := ParseRiskClass("nonsense")
	if err == nil {
		t.Fatal("expected error for unknown risk class")
	}
	// Safe-by-default: an unparseable class must not decode to read-only.
	if got == RiskReadOnly {
		t.Errorf("unknown class fell back to read_only, want a non-read-only default")
	}
}

func TestRiskRegistry_DefaultIsModify_NotReadOnly(t *testing.T) {
	r := NewRiskRegistry()
	// Unknown tools must be assumed to change state, never read-only.
	if got := r.ClassOf("SomeToolNobodyRegistered"); got != RiskModify {
		t.Errorf("unknown tool class = %v, want %v (safe-by-default)", got, RiskModify)
	}
	if r.Known("SomeToolNobodyRegistered") {
		t.Error("unregistered tool reported as known")
	}
}

func TestRiskRegistry_ClassOf_Registered(t *testing.T) {
	r := NewRiskRegistry().
		Register("ReadFile", RiskReadOnly).
		Register("WriteFile", RiskModify).
		Register("DeleteResource", RiskDestructive).
		Register("SendMoney", RiskIrreversible)

	cases := map[string]RiskClass{
		"ReadFile":       RiskReadOnly,
		"WriteFile":      RiskModify,
		"DeleteResource": RiskDestructive,
		"SendMoney":      RiskIrreversible,
	}
	for tool, want := range cases {
		if got := r.ClassOf(tool); got != want {
			t.Errorf("ClassOf(%q) = %v, want %v", tool, got, want)
		}
		if !r.Known(tool) {
			t.Errorf("registered tool %q reported as unknown", tool)
		}
	}
}

func TestRiskRegistry_SetDefault(t *testing.T) {
	r := NewRiskRegistry().SetDefault(RiskIrreversible)
	if got := r.ClassOf("unknown"); got != RiskIrreversible {
		t.Errorf("ClassOf(unknown) = %v, want %v after SetDefault", got, RiskIrreversible)
	}
}

func TestRiskRegistry_RegisterAll(t *testing.T) {
	r := NewRiskRegistry().RegisterAll(map[string]RiskClass{
		"a": RiskReadOnly,
		"b": RiskDestructive,
	})
	if r.ClassOf("a") != RiskReadOnly || r.ClassOf("b") != RiskDestructive {
		t.Error("RegisterAll did not register all entries")
	}
}

func TestRiskRegistry_RequiresApproval(t *testing.T) {
	r := NewRiskRegistry().
		Register("ReadFile", RiskReadOnly).
		Register("WriteFile", RiskModify).
		Register("DeleteResource", RiskDestructive).
		Register("Deploy", RiskIrreversible)

	// Threshold at destructive: read/modify pass, destructive/irreversible gate.
	threshold := RiskDestructive
	cases := map[string]bool{
		"ReadFile":       false,
		"WriteFile":      false,
		"DeleteResource": true,
		"Deploy":         true,
	}
	for tool, want := range cases {
		if got := r.RequiresApproval(tool, threshold); got != want {
			t.Errorf("RequiresApproval(%q, %v) = %v, want %v", tool, threshold, got, want)
		}
	}

	// Unknown tool at the same threshold: default RiskModify is below it.
	if r.RequiresApproval("unknown", RiskDestructive) {
		t.Error("unknown tool (modify) should not gate at destructive threshold")
	}
	// But at a modify threshold, the unknown tool DOES require approval.
	if !r.RequiresApproval("unknown", RiskModify) {
		t.Error("unknown tool (modify) should gate at modify threshold — safe-by-default")
	}
}
