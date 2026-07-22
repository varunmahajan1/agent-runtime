package agentruntime

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// ApprovalStatus is the lifecycle state of an approval request.
type ApprovalStatus string

const (
	StatusPending  ApprovalStatus = "pending"
	StatusApproved ApprovalStatus = "approved"
	StatusRejected ApprovalStatus = "rejected"
	StatusExpired  ApprovalStatus = "expired"
)

// ApprovalRequest is a pending ask for a human to approve a single tool call.
//
// UserID scopes the request: only that user may decide it. This is the field
// the callback path authorizes against — a callback carries only the approval
// ID, and the store re-derives the owning user from the stored row (see the
// package documentation on ApprovalGate).
type ApprovalRequest struct {
	ID        string
	AgentID   string
	UserID    string
	Tool      string
	Summary   string
	CreatedAt time.Time
	ExpiresAt time.Time
}

// Decision is the resolution of an ApprovalRequest.
type Decision struct {
	Status    ApprovalStatus
	DecidedAt time.Time
	DecidedBy string // who acted; empty for auto-expiry
}

// Errors returned by the approval subsystem.
var (
	// ErrApprovalNotFound is returned when no request matches the given ID
	// (or the ID is not owned by the requesting user — the lookup is
	// user-scoped, so a mismatch is indistinguishable from "not found", by
	// design: it never leaks the existence of another user's request).
	ErrApprovalNotFound = errors.New("approval request not found")
)

// ErrApprovalPending is returned by ApprovalGate.Check when a tool call cannot
// proceed until a human approves it. Callers should surface the ID to the user
// (via the Notifier) and suspend the tool call; it is NOT a failure.
type ErrApprovalPending struct {
	ID   string
	Tool string
}

func (e ErrApprovalPending) Error() string {
	return fmt.Sprintf("tool %q requires human approval (request id=%s)", e.Tool, e.ID)
}

// ApprovalStore persists approval requests and their decisions.
//
// The contract that matters is Decide's IDEMPOTENCY. In a production SQL store,
// idempotency lives in the WHERE clause, not in a dedup cache:
//
//	UPDATE approvals
//	   SET status = $1, decided_at = NOW(), decided_by = $4
//	 WHERE id = $2 AND user_id = $3
//	   AND status = 'pending' AND expires_at > NOW();
//
// Zero rows matched means "already decided or expired" — the caller then SELECTs
// and returns the existing row instead of erroring. A repeat click, a retried
// webhook, or a double-submit therefore all converge on the SAME decision. The
// in-memory reference implementation below mirrors these exact semantics.
type ApprovalStore interface {
	// Create persists a new pending request.
	Create(ctx context.Context, req ApprovalRequest) error
	// Get returns the request and its current decision. The returned Decision
	// reflects expiry: a pending request past ExpiresAt reads as StatusExpired.
	Get(ctx context.Context, id string) (ApprovalRequest, Decision, error)
	// Decide transitions a pending request to approved/rejected. It is
	// idempotent: the FIRST decision on a pending, unexpired request wins, and
	// any later call (repeat, or a decision on an already-decided/expired row)
	// returns the existing decision with no error. userID scopes the lookup —
	// a decision by anyone other than the owning user is ErrApprovalNotFound.
	Decide(ctx context.Context, id, userID string, approved bool, decidedBy string) (Decision, error)
}

// memRecord is the internal, mutable row held by the in-memory store.
type memRecord struct {
	req      ApprovalRequest
	decision Decision
}

// InMemoryApprovalStore is a mutex-guarded, map-backed ApprovalStore suitable
// for tests, single-process deployments, and as a reference for the semantics a
// SQL-backed store must reproduce. It is safe for concurrent use.
type InMemoryApprovalStore struct {
	mu      sync.Mutex
	records map[string]*memRecord
	now     func() time.Time // injectable clock for tests
}

// NewInMemoryApprovalStore creates an empty in-memory store.
func NewInMemoryApprovalStore() *InMemoryApprovalStore {
	return &InMemoryApprovalStore{
		records: make(map[string]*memRecord),
		now:     time.Now,
	}
}

// Create persists a new pending request. It errors if the ID already exists.
func (s *InMemoryApprovalStore) Create(ctx context.Context, req ApprovalRequest) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, exists := s.records[req.ID]; exists {
		return fmt.Errorf("approval request %q already exists", req.ID)
	}
	s.records[req.ID] = &memRecord{
		req:      req,
		decision: Decision{Status: StatusPending},
	}
	return nil
}

// Get returns the request and its current decision, applying lazy expiry so a
// pending request past its deadline reads as expired.
func (s *InMemoryApprovalStore) Get(ctx context.Context, id string) (ApprovalRequest, Decision, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	rec, ok := s.records[id]
	if !ok {
		return ApprovalRequest{}, Decision{}, ErrApprovalNotFound
	}
	return rec.req, s.effectiveDecision(rec), nil
}

// Decide idempotently transitions a pending request. See ApprovalStore.Decide.
//
// The single critical section below is the in-memory analogue of the SQL WHERE
// clause: the state guard (pending AND not expired AND owned by userID) and the
// write are one atomic step, so concurrent callers cannot both win.
func (s *InMemoryApprovalStore) Decide(ctx context.Context, id, userID string, approved bool, decidedBy string) (Decision, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	rec, ok := s.records[id]
	if !ok {
		return Decision{}, ErrApprovalNotFound
	}
	// Authorization comes from the user-scoped lookup, never from a payload.
	// A mismatched user is treated as not-found so we never confirm that some
	// OTHER user's request exists.
	if rec.req.UserID != userID {
		return Decision{}, ErrApprovalNotFound
	}

	// Idempotency guard: only a still-pending, unexpired row may transition.
	// Anything else returns the decision that already stands — no error, so a
	// retried webhook or double-click is a no-op that reports the first result.
	if effective := s.effectiveDecision(rec); effective.Status != StatusPending {
		// Persist a lazily-computed expiry so subsequent reads are stable.
		if rec.decision.Status == StatusPending {
			rec.decision = effective
		}
		return effective, nil
	}

	status := StatusRejected
	if approved {
		status = StatusApproved
	}
	rec.decision = Decision{
		Status:    status,
		DecidedAt: s.now(),
		DecidedBy: decidedBy,
	}
	return rec.decision, nil
}

// effectiveDecision returns the decision as it should be observed right now,
// promoting a pending-but-expired request to StatusExpired without mutating it.
func (s *InMemoryApprovalStore) effectiveDecision(rec *memRecord) Decision {
	if rec.decision.Status == StatusPending &&
		!rec.req.ExpiresAt.IsZero() && !s.now().Before(rec.req.ExpiresAt) {
		return Decision{Status: StatusExpired, DecidedAt: rec.req.ExpiresAt}
	}
	return rec.decision
}

// Notifier delivers an approval prompt to a human over some channel. Any
// transport — a Slack bot, a web inbox, an SMS, a chat message — implements it.
//
// The prompt carries only the approvalID (plus the human-readable summary). The
// callback that later resolves the request must send back ONLY that ID:
// authorization is re-derived from the user-scoped store row, never trusted from
// the callback payload. A payload that also carried "approved by userX" would be
// forgeable; the ID plus a server-side lookup is not.
type Notifier interface {
	SendApprovalPrompt(ctx context.Context, userID, approvalID, summary string) error
}

// IDFunc generates unique approval IDs. Override for deterministic tests.
type IDFunc func() string

// ApprovalGate decides whether a given tool CALL needs a human, and if so
// creates a pending request, notifies the user, and returns ErrApprovalPending.
//
// It composes three collaborators:
//   - a RiskRegistry + threshold — what counts as "needs approval"
//   - an ApprovalStore — where pending requests and decisions live
//   - a Notifier — how the human is asked
//
// ApprovalGate answers a different question than ToolEnforcer. The enforcer
// answers "may this ROLE ever use this tool"; the gate answers "does THIS call,
// which the role is allowed to make, need a human right now". Run the enforcer
// first (a hard boundary), then the gate (a soft, per-call checkpoint).
type ApprovalGate struct {
	registry  *RiskRegistry
	threshold RiskClass
	store     ApprovalStore
	notifier  Notifier
	ttl       time.Duration
	newID     IDFunc
	now       func() time.Time
}

// ApprovalGateOption is a functional option for NewApprovalGate.
type ApprovalGateOption func(*ApprovalGate)

// WithApprovalTTL sets how long a pending request stays valid. Default 15m.
func WithApprovalTTL(d time.Duration) ApprovalGateOption {
	return func(g *ApprovalGate) { g.ttl = d }
}

// WithIDFunc overrides approval-ID generation (useful for deterministic tests).
func WithIDFunc(fn IDFunc) ApprovalGateOption {
	return func(g *ApprovalGate) { g.newID = fn }
}

// NewApprovalGate builds a gate. registry, store, and notifier are required;
// pass options to tune the TTL or ID generation.
func NewApprovalGate(registry *RiskRegistry, threshold RiskClass, store ApprovalStore, notifier Notifier, opts ...ApprovalGateOption) *ApprovalGate {
	g := &ApprovalGate{
		registry:  registry,
		threshold: threshold,
		store:     store,
		notifier:  notifier,
		ttl:       15 * time.Minute,
		now:       time.Now,
	}
	g.newID = g.defaultNewID
	for _, opt := range opts {
		opt(g)
	}
	return g
}

// Check is the request-side entry point, called from your tool dispatch layer.
//
// If the tool's risk class is BELOW the gate threshold it returns nil
// immediately — proceed with the call. Otherwise it creates a pending request,
// fires the Notifier, and returns an ErrApprovalPending carrying the request ID.
// Suspend the tool call; resume it from the callback side via Resolve.
func (g *ApprovalGate) Check(ctx context.Context, userID, agentID, tool, summary string) error {
	if !g.registry.RequiresApproval(tool, g.threshold) {
		return nil
	}

	now := g.now()
	req := ApprovalRequest{
		ID:        g.newID(),
		AgentID:   agentID,
		UserID:    userID,
		Tool:      tool,
		Summary:   summary,
		CreatedAt: now,
		ExpiresAt: now.Add(g.ttl),
	}
	if err := g.store.Create(ctx, req); err != nil {
		return fmt.Errorf("create approval request: %w", err)
	}
	if g.notifier != nil {
		if err := g.notifier.SendApprovalPrompt(ctx, userID, req.ID, summary); err != nil {
			return fmt.Errorf("notify approver: %w", err)
		}
	}
	return ErrApprovalPending{ID: req.ID, Tool: tool}
}

// Resolve is the callback-side entry point, called when a human acts on the
// prompt. The callback must supply ONLY the approval ID and the acting userID
// (re-derived from your authenticated session — never from the prompt payload).
//
// It is idempotent by virtue of the store: a retried or double callback returns
// the decision that already stands.
func (g *ApprovalGate) Resolve(ctx context.Context, id, userID string, approved bool, decidedBy string) (Decision, error) {
	return g.store.Decide(ctx, id, userID, approved, decidedBy)
}

// Status returns the current decision for a request without changing it.
func (g *ApprovalGate) Status(ctx context.Context, id string) (Decision, error) {
	_, decision, err := g.store.Get(ctx, id)
	return decision, err
}

// defaultNewID generates a time-ordered, collision-resistant ID without pulling
// in any external dependency.
func (g *ApprovalGate) defaultNewID() string {
	return fmt.Sprintf("apr_%d_%d", g.now().UnixNano(), atomicCounter.next())
}

// atomicCounter disambiguates IDs minted within the same nanosecond.
var atomicCounter = &counter{}

type counter struct {
	mu sync.Mutex
	n  uint64
}

func (c *counter) next() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
	return c.n
}
