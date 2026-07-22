package agentruntime

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// recordingNotifier captures the prompts it is asked to send.
type recordingNotifier struct {
	mu      sync.Mutex
	prompts []struct{ userID, id, summary string }
	err     error
}

func (n *recordingNotifier) SendApprovalPrompt(ctx context.Context, userID, approvalID, summary string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.err != nil {
		return n.err
	}
	n.prompts = append(n.prompts, struct{ userID, id, summary string }{userID, approvalID, summary})
	return nil
}

func (n *recordingNotifier) count() int {
	n.mu.Lock()
	defer n.mu.Unlock()
	return len(n.prompts)
}

func newTestRegistry() *RiskRegistry {
	return NewRiskRegistry().
		Register("ReadFile", RiskReadOnly).
		Register("WriteFile", RiskModify).
		Register("DeleteResource", RiskDestructive).
		Register("SendMoney", RiskIrreversible)
}

func TestInMemoryStore_Decide_Idempotent(t *testing.T) {
	ctx := context.Background()
	store := NewInMemoryApprovalStore()

	req := ApprovalRequest{
		ID:        "a1",
		UserID:    "user-1",
		Tool:      "DeleteResource",
		CreatedAt: time.Now(),
		ExpiresAt: time.Now().Add(time.Hour),
	}
	if err := store.Create(ctx, req); err != nil {
		t.Fatalf("create: %v", err)
	}

	first, err := store.Decide(ctx, "a1", "user-1", true, "alice")
	if err != nil {
		t.Fatalf("first decide: %v", err)
	}
	if first.Status != StatusApproved || first.DecidedBy != "alice" {
		t.Fatalf("unexpected first decision: %+v", first)
	}

	// Second decide — even with opposite verdict and a different actor —
	// must return the FIRST decision unchanged, with no error.
	second, err := store.Decide(ctx, "a1", "user-1", false, "mallory")
	if err != nil {
		t.Fatalf("second decide returned error: %v", err)
	}
	if second.Status != StatusApproved || second.DecidedBy != "alice" {
		t.Errorf("double-decide changed the outcome: %+v", second)
	}
	if !second.DecidedAt.Equal(first.DecidedAt) {
		t.Errorf("double-decide changed DecidedAt: %v -> %v", first.DecidedAt, second.DecidedAt)
	}
}

func TestInMemoryStore_Decide_WrongUser(t *testing.T) {
	ctx := context.Background()
	store := NewInMemoryApprovalStore()
	_ = store.Create(ctx, ApprovalRequest{
		ID: "a1", UserID: "user-1", Tool: "DeleteResource",
		ExpiresAt: time.Now().Add(time.Hour),
	})

	// Authorization is user-scoped: a stranger's decide looks like not-found.
	if _, err := store.Decide(ctx, "a1", "user-2", true, "eve"); !errors.Is(err, ErrApprovalNotFound) {
		t.Errorf("expected ErrApprovalNotFound for wrong user, got %v", err)
	}
	// The real owner can still decide.
	if _, err := store.Decide(ctx, "a1", "user-1", true, "owner"); err != nil {
		t.Errorf("owner decide failed: %v", err)
	}
}

func TestInMemoryStore_Expiry(t *testing.T) {
	ctx := context.Background()
	store := NewInMemoryApprovalStore()

	now := time.Now()
	clock := now
	store.now = func() time.Time { return clock }

	_ = store.Create(ctx, ApprovalRequest{
		ID: "a1", UserID: "user-1", Tool: "DeleteResource",
		CreatedAt: now, ExpiresAt: now.Add(time.Minute),
	})

	// Advance past expiry.
	clock = now.Add(2 * time.Minute)

	_, dec, err := store.Get(ctx, "a1")
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	if dec.Status != StatusExpired {
		t.Errorf("expected expired, got %v", dec.Status)
	}

	// Deciding an expired request returns the expired decision, not an error.
	got, err := store.Decide(ctx, "a1", "user-1", true, "late")
	if err != nil {
		t.Fatalf("decide after expiry errored: %v", err)
	}
	if got.Status != StatusExpired {
		t.Errorf("expected expired decision, got %v", got.Status)
	}
}

func TestInMemoryStore_Get_NotFound(t *testing.T) {
	_, _, err := NewInMemoryApprovalStore().Get(context.Background(), "nope")
	if !errors.Is(err, ErrApprovalNotFound) {
		t.Errorf("expected ErrApprovalNotFound, got %v", err)
	}
}

func TestApprovalGate_BelowThreshold_Allows(t *testing.T) {
	ctx := context.Background()
	notifier := &recordingNotifier{}
	gate := NewApprovalGate(newTestRegistry(), RiskDestructive,
		NewInMemoryApprovalStore(), notifier)

	// ReadFile (read-only) and WriteFile (modify) are below the destructive
	// threshold — Check returns nil and does NOT notify.
	for _, tool := range []string{"ReadFile", "WriteFile"} {
		if err := gate.Check(ctx, "user-1", "agent-1", tool, "summary"); err != nil {
			t.Errorf("expected %s to pass, got %v", tool, err)
		}
	}
	if notifier.count() != 0 {
		t.Errorf("expected no notifications for below-threshold tools, got %d", notifier.count())
	}
}

func TestApprovalGate_AtOrAboveThreshold_Pending(t *testing.T) {
	ctx := context.Background()
	notifier := &recordingNotifier{}
	store := NewInMemoryApprovalStore()
	gate := NewApprovalGate(newTestRegistry(), RiskDestructive, store, notifier,
		WithIDFunc(func() string { return "fixed-id" }))

	err := gate.Check(ctx, "user-1", "agent-1", "DeleteResource", "delete the bucket")
	var pending ErrApprovalPending
	if !errors.As(err, &pending) {
		t.Fatalf("expected ErrApprovalPending, got %v", err)
	}
	if pending.ID != "fixed-id" || pending.Tool != "DeleteResource" {
		t.Errorf("unexpected pending payload: %+v", pending)
	}
	if notifier.count() != 1 {
		t.Errorf("expected exactly one notification, got %d", notifier.count())
	}

	// The request is persisted as pending.
	dec, err := gate.Status(ctx, "fixed-id")
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if dec.Status != StatusPending {
		t.Errorf("expected pending, got %v", dec.Status)
	}

	// Resolve approves it; a repeat resolve is idempotent.
	first, err := gate.Resolve(ctx, "fixed-id", "user-1", true, "alice")
	if err != nil || first.Status != StatusApproved {
		t.Fatalf("resolve: dec=%+v err=%v", first, err)
	}
	again, _ := gate.Resolve(ctx, "fixed-id", "user-1", false, "bob")
	if again.Status != StatusApproved || again.DecidedBy != "alice" {
		t.Errorf("resolve not idempotent: %+v", again)
	}
}

func TestApprovalGate_UnknownTool_Gated(t *testing.T) {
	ctx := context.Background()
	notifier := &recordingNotifier{}
	// Threshold at modify: an unknown tool (default RiskModify) must be gated.
	gate := NewApprovalGate(newTestRegistry(), RiskModify,
		NewInMemoryApprovalStore(), notifier)

	err := gate.Check(ctx, "user-1", "agent-1", "MysteryTool", "do something")
	var pending ErrApprovalPending
	if !errors.As(err, &pending) {
		t.Fatalf("expected unknown tool to be gated, got %v", err)
	}
}

func TestApprovalGate_GeneratedIDsUnique(t *testing.T) {
	ctx := context.Background()
	store := NewInMemoryApprovalStore()
	gate := NewApprovalGate(newTestRegistry(), RiskDestructive, store, &recordingNotifier{})

	seen := make(map[string]bool)
	for i := 0; i < 1000; i++ {
		err := gate.Check(ctx, "user-1", "agent-1", "DeleteResource", "s")
		var pending ErrApprovalPending
		if !errors.As(err, &pending) {
			t.Fatalf("expected pending, got %v", err)
		}
		if seen[pending.ID] {
			t.Fatalf("duplicate id generated: %s", pending.ID)
		}
		seen[pending.ID] = true
	}
}

// TestInMemoryStore_ConcurrentDecide is the race-detector centerpiece: many
// goroutines decide the same request at once. Exactly one verdict must win and
// every caller must observe that same verdict with no error.
func TestInMemoryStore_ConcurrentDecide(t *testing.T) {
	ctx := context.Background()
	store := NewInMemoryApprovalStore()
	_ = store.Create(ctx, ApprovalRequest{
		ID: "race", UserID: "user-1", Tool: "DeleteResource",
		ExpiresAt: time.Now().Add(time.Hour),
	})

	const goroutines = 64
	var wg sync.WaitGroup
	var approvedWins, rejectedWins int64
	results := make([]Decision, goroutines)

	start := make(chan struct{})
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			approve := i%2 == 0
			dec, err := store.Decide(ctx, "race", "user-1", approve, "actor")
			if err != nil {
				t.Errorf("concurrent decide errored: %v", err)
				return
			}
			results[i] = dec
		}(i)
	}
	close(start)
	wg.Wait()

	// Every observed decision must be identical (same status + timestamp).
	final, _ := store.Decide(ctx, "race", "user-1", true, "actor")
	for _, dec := range results {
		if dec.Status != final.Status || !dec.DecidedAt.Equal(final.DecidedAt) {
			t.Fatalf("callers observed divergent decisions: %+v vs winner %+v", dec, final)
		}
	}
	switch final.Status {
	case StatusApproved:
		atomic.AddInt64(&approvedWins, 1)
	case StatusRejected:
		atomic.AddInt64(&rejectedWins, 1)
	default:
		t.Fatalf("unexpected final status: %v", final.Status)
	}
	if approvedWins+rejectedWins != 1 {
		t.Fatalf("expected exactly one winning verdict")
	}
}
