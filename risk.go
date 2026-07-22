package agentruntime

import (
	"fmt"
	"sync"
)

// RiskClass classifies a tool by the severity of what it can do.
//
// The classes are ORDERED — a higher value means a more dangerous action:
//
//	RiskReadOnly < RiskModify < RiskDestructive < RiskIrreversible
//
// This ordering is what makes approval thresholds work: a gate configured at
// RiskDestructive waves through read-only and modifying calls but stops
// destructive and irreversible ones. Compare classes with the usual operators.
type RiskClass int

const (
	// RiskReadOnly is a call that only observes state (list, read, search).
	RiskReadOnly RiskClass = 0
	// RiskModify is a reversible change (write a file, update a row, send a draft).
	RiskModify RiskClass = 1
	// RiskDestructive is a hard-to-undo change (delete a resource, drop a table).
	RiskDestructive RiskClass = 2
	// RiskIrreversible is a change that cannot be undone (send money, publish,
	// email a customer, deploy to production).
	RiskIrreversible RiskClass = 3
)

func (r RiskClass) String() string {
	switch r {
	case RiskReadOnly:
		return "read_only"
	case RiskModify:
		return "modify"
	case RiskDestructive:
		return "destructive"
	case RiskIrreversible:
		return "irreversible"
	default:
		return "unknown"
	}
}

// ParseRiskClass converts a string (as produced by String) back into a
// RiskClass. It returns an error for unrecognized input rather than guessing —
// a misparsed risk class must never silently downgrade to read-only.
func ParseRiskClass(s string) (RiskClass, error) {
	switch s {
	case "read_only":
		return RiskReadOnly, nil
	case "modify":
		return RiskModify, nil
	case "destructive":
		return RiskDestructive, nil
	case "irreversible":
		return RiskIrreversible, nil
	default:
		return RiskModify, fmt.Errorf("unknown risk class %q", s)
	}
}

// RiskRegistry maps tool names to their RiskClass.
//
// The registry is safe for concurrent use. Register your tools once at startup
// and read from many goroutines thereafter.
//
// Safe-by-default: a tool that has NOT been registered falls back to the
// registry's default class, which is RiskModify — NOT RiskReadOnly. An unknown
// tool is assumed to change state and, under a typical approval threshold, to
// require human review. Assuming an unfamiliar tool is harmless is exactly the
// mistake this taxonomy exists to prevent, so the default deliberately errs
// toward caution. Override with SetDefault if you have a reason to.
type RiskRegistry struct {
	mu           sync.RWMutex
	classes      map[string]RiskClass
	defaultClass RiskClass
}

// NewRiskRegistry creates an empty registry whose default (fallback) class for
// unknown tools is RiskModify.
func NewRiskRegistry() *RiskRegistry {
	return &RiskRegistry{
		classes:      make(map[string]RiskClass),
		defaultClass: RiskModify,
	}
}

// SetDefault changes the class returned for tools that were never registered.
// The out-of-the-box default is RiskModify; lowering it to RiskReadOnly opts
// out of safe-by-default and is rarely what you want.
func (r *RiskRegistry) SetDefault(class RiskClass) *RiskRegistry {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.defaultClass = class
	return r
}

// Register associates a tool name with a RiskClass. A later Register for the
// same tool overwrites the earlier one. Returns the registry for chaining.
func (r *RiskRegistry) Register(tool string, class RiskClass) *RiskRegistry {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.classes[tool] = class
	return r
}

// RegisterAll registers every entry in the map. Convenience for bulk setup.
func (r *RiskRegistry) RegisterAll(classes map[string]RiskClass) *RiskRegistry {
	r.mu.Lock()
	defer r.mu.Unlock()
	for tool, class := range classes {
		r.classes[tool] = class
	}
	return r
}

// ClassOf returns the RiskClass registered for the tool, or the registry's
// default class if the tool is unknown.
func (r *RiskRegistry) ClassOf(tool string) RiskClass {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if class, ok := r.classes[tool]; ok {
		return class
	}
	return r.defaultClass
}

// Known reports whether the tool was explicitly registered (as opposed to
// falling back to the default class).
func (r *RiskRegistry) Known(tool string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.classes[tool]
	return ok
}

// RequiresApproval reports whether a call to tool should require human approval
// given the threshold: it does when the tool's class is AT OR ABOVE the
// threshold. A threshold of RiskDestructive, for example, requires approval for
// destructive and irreversible tools but not for read-only or modifying ones.
func (r *RiskRegistry) RequiresApproval(tool string, threshold RiskClass) bool {
	return r.ClassOf(tool) >= threshold
}
