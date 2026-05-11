package statemachine

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
)

// testMeta is the typed metadata used across all tests, replacing map[string]any.
type testMeta struct {
	OrderID string
	Batch   int
}

// --- In-memory Store for testing ---

type memoryStore[T any] struct {
	mu   sync.Mutex
	data map[string]Snapshot[T]
}

func newMemoryStore[T any]() *memoryStore[T] {
	return &memoryStore[T]{data: make(map[string]Snapshot[T])}
}

func (s *memoryStore[T]) Save(ctx context.Context, key string, snap Snapshot[T]) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data[key] = snap
	return nil
}

func (s *memoryStore[T]) Load(ctx context.Context, key string) (Snapshot[T], error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	snap, ok := s.data[key]
	if !ok {
		return Snapshot[T]{}, errors.New("not found")
	}
	return snap, nil
}

func (s *memoryStore[T]) Delete(ctx context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.data, key)
	return nil
}

func (s *memoryStore[T]) ListAll(ctx context.Context) (map[string]Snapshot[T], error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make(map[string]Snapshot[T], len(s.data))
	for k, v := range s.data {
		result[k] = v
	}
	return result, nil
}

type cloningMemoryStore[T any] struct {
	mu    sync.Mutex
	data  map[string]Snapshot[T]
	clone func(T) T
}

func newCloningMemoryStore[T any](clone func(T) T) *cloningMemoryStore[T] {
	return &cloningMemoryStore[T]{
		data:  make(map[string]Snapshot[T]),
		clone: clone,
	}
}

func (s *cloningMemoryStore[T]) cloneSnapshot(snap Snapshot[T]) Snapshot[T] {
	snap.Metadata = s.clone(snap.Metadata)
	return snap
}

func (s *cloningMemoryStore[T]) Save(ctx context.Context, key string, snap Snapshot[T]) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data[key] = s.cloneSnapshot(snap)
	return nil
}

func (s *cloningMemoryStore[T]) Load(ctx context.Context, key string) (Snapshot[T], error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	snap, ok := s.data[key]
	if !ok {
		return Snapshot[T]{}, errors.New("not found")
	}
	return s.cloneSnapshot(snap), nil
}

func (s *cloningMemoryStore[T]) Delete(ctx context.Context, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.data, key)
	return nil
}

func (s *cloningMemoryStore[T]) ListAll(ctx context.Context) (map[string]Snapshot[T], error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	result := make(map[string]Snapshot[T], len(s.data))
	for k, v := range s.data {
		result[k] = s.cloneSnapshot(v)
	}
	return result, nil
}

// --- Helper to build a simple order graph ---
// __start__ → pending → paid → shipped → __end__
//                     → cancelled → __end__

func buildOrderGraph(t *testing.T) *Graph[testMeta] {
	t.Helper()
	b := NewBuilder[testMeta]()

	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) {
		n.Transition("pending", ActionHandlerFunc[testMeta](func(ctx Context[testMeta]) error { return nil }))
	})

	b.Node("pending", func(n *NodeBuilder[testMeta]) {
		n.Transition("paid", ActionHandlerFunc[testMeta](func(ctx Context[testMeta]) error { return nil }))
		n.Transition("cancelled", ActionHandlerFunc[testMeta](func(ctx Context[testMeta]) error { return nil }))
	})

	b.Group("fulfillment", func(g *GroupBuilder[testMeta]) {
		g.Self("audit", ActionHandlerFunc[testMeta](func(ctx Context[testMeta]) error { return nil }))

		g.Node("paid", func(n *NodeBuilder[testMeta]) {
			n.Self("retry", ActionHandlerFunc[testMeta](func(ctx Context[testMeta]) error { return nil }))
			n.Transition("shipped", ActionHandlerFunc[testMeta](func(ctx Context[testMeta]) error { return nil }))
		})
		g.Node("shipped", func(n *NodeBuilder[testMeta]) {
			n.Transition(NodeEnd, ActionHandlerFunc[testMeta](func(ctx Context[testMeta]) error { return nil }))
		})
	})

	b.Node("cancelled", func(n *NodeBuilder[testMeta]) {
		n.Transition(NodeEnd, ActionHandlerFunc[testMeta](func(ctx Context[testMeta]) error { return nil }))
	})

	g, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// transit is a test helper that transits and fatals on error.
func transit(t *testing.T, m Machine[testMeta], ctx context.Context, targets ...NodeID) {
	t.Helper()
	for _, target := range targets {
		if err := m.TransitTo(ctx, target, nil); err != nil {
			t.Fatalf("transit to %s: %v", target, err)
		}
	}
}

// nop is a no-op handler for testMeta.
func nop() ActionHandlerFunc[testMeta] {
	return func(ctx Context[testMeta]) error { return nil }
}

// === Graph Builder Tests ===

func TestBuildBasicGraph(t *testing.T) {
	g := buildOrderGraph(t)
	if _, ok := g.Node(NodeStart); !ok {
		t.Fatal("expected NodeStart in graph")
	}
	if _, ok := g.Node(NodeEnd); !ok {
		t.Fatal("expected NodeEnd in graph")
	}
}

func TestBuildFailsOnMissingStartNode(t *testing.T) {
	b := NewBuilder[testMeta]()
	b.Node("a", func(n *NodeBuilder[testMeta]) { n.Transition(NodeEnd, nop()) })
	_, err := b.Build()
	if err == nil || !errors.Is(err, ErrGraphInvalid) {
		t.Fatalf("expected ErrGraphInvalid, got %v", err)
	}
}

func TestBuildFailsOnEndNodeWithTransition(t *testing.T) {
	b := NewBuilder[testMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) { n.Transition("a", nop()) })
	b.Node("a", func(n *NodeBuilder[testMeta]) { n.Transition(NodeEnd, nop()) })
	b.Node(NodeEnd, func(n *NodeBuilder[testMeta]) { n.Transition(NodeStart, nop()) })
	_, err := b.Build()
	if err == nil || !errors.Is(err, ErrGraphInvalid) {
		t.Fatalf("expected ErrGraphInvalid, got %v", err)
	}
}

func TestBuildFailsOnMissingTransitionTarget(t *testing.T) {
	b := NewBuilder[testMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) { n.Transition("nonexistent", nop()) })
	_, err := b.Build()
	if err == nil || !errors.Is(err, ErrGraphInvalid) {
		t.Fatalf("expected ErrGraphInvalid, got %v", err)
	}
}

func TestBuildFailsOnUnreachableNode(t *testing.T) {
	b := NewBuilder[testMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) { n.Transition("a", nop()) })
	b.Node("a", func(n *NodeBuilder[testMeta]) { n.Transition(NodeEnd, nop()) })
	b.Node("c", func(n *NodeBuilder[testMeta]) { n.Transition(NodeEnd, nop()) })
	_, err := b.Build()
	if err == nil || !errors.Is(err, ErrGraphInvalid) {
		t.Fatalf("expected ErrGraphInvalid, got %v", err)
	}
}

func TestBuildFailsOnDuplicateNode(t *testing.T) {
	b := NewBuilder[testMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) { n.Transition(NodeEnd, nop()) })
	b.Node(NodeStart, nil)
	_, err := b.Build()
	if err == nil || !errors.Is(err, ErrGraphInvalid) {
		t.Fatalf("expected ErrGraphInvalid, got %v", err)
	}
}

func TestBuildFailsOnNodeInMultipleGroups(t *testing.T) {
	b := NewBuilder[testMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) { n.Transition("shared", nop()) })
	b.Group("g1", func(g *GroupBuilder[testMeta]) {
		g.Node("shared", func(n *NodeBuilder[testMeta]) { n.Transition(NodeEnd, nop()) })
	})
	b.Group("g2", func(g *GroupBuilder[testMeta]) {
		g.Node("shared", func(n *NodeBuilder[testMeta]) { n.Transition(NodeEnd, nop()) })
	})
	_, err := b.Build()
	if err == nil {
		t.Fatal("expected error for node in multiple groups")
	}
}

func TestBuildAutoCreatesNodeEnd(t *testing.T) {
	b := NewBuilder[testMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) { n.Transition(NodeEnd, nop()) })
	g, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := g.Node(NodeEnd); !ok {
		t.Fatal("expected auto-created NodeEnd")
	}
}

// === Group Expansion Tests ===

func TestGroupExpansionActions(t *testing.T) {
	g := buildOrderGraph(t)
	paid, ok := g.Node("paid")
	if !ok {
		t.Fatal("expected paid node to exist")
	}
	if len(paid.Transitions) != 1 || paid.Transitions[0].Target != "shipped" {
		t.Fatalf("expected 1 transition to shipped, got %v", paid.Transitions)
	}
	if len(paid.SelfActions) != 2 {
		t.Fatalf("expected 2 self-actions on paid, got %d", len(paid.SelfActions))
	}
	if _, ok := paid.SelfActions["audit"]; !ok {
		t.Fatal("expected self-action \"audit\" (from group)")
	}
	if _, ok := paid.SelfActions["retry"]; !ok {
		t.Fatal("expected self-action \"retry\" (from node)")
	}
}

func TestGroupExpansionHooks(t *testing.T) {
	ctx := context.Background()
	enterOrder := []string{}
	exitOrder := []string{}

	b := NewBuilder[testMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) {
		n.Transition("a", nop())
	})
	b.Group("grp", func(g *GroupBuilder[testMeta]) {
		g.OnEnter(func(ctx Context[testMeta]) error { enterOrder = append(enterOrder, "group"); return nil })
		g.OnExit(func(ctx Context[testMeta]) error { exitOrder = append(exitOrder, "group"); return nil })
		g.Node("a", func(n *NodeBuilder[testMeta]) {
			n.OnEnter(func(ctx Context[testMeta]) error { enterOrder = append(enterOrder, "node"); return nil })
			n.OnExit(func(ctx Context[testMeta]) error { exitOrder = append(exitOrder, "node"); return nil })
			n.Transition(NodeEnd, nop())
		})
	})

	gr, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(gr)
	m, err := mgr.Create(ctx, "test")
	if err != nil {
		t.Fatal(err)
	}

	if err := m.TransitTo(ctx, "a", nil); err != nil {
		t.Fatal(err)
	}
	if len(enterOrder) != 2 || enterOrder[0] != "group" || enterOrder[1] != "node" {
		t.Fatalf("expected enter order [group node], got %v", enterOrder)
	}

	if err := m.TransitTo(ctx, NodeEnd, nil); err != nil {
		t.Fatal(err)
	}
	if len(exitOrder) != 2 || exitOrder[0] != "node" || exitOrder[1] != "group" {
		t.Fatalf("expected exit order [node group], got %v", exitOrder)
	}
}

// === Machine TransitTo Tests ===

func TestBasicTransit(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "order-1")

	transit(t, m, ctx, "pending", "paid")
	if m.CurrentNode() != "paid" {
		t.Fatalf("expected paid, got %s", m.CurrentNode())
	}
}

func TestTransitToCompletion(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "order-1")

	transit(t, m, ctx, "pending", "paid", "shipped", NodeEnd)

	if !m.IsCompleted() {
		t.Fatal("expected completed")
	}
	if m.State() != MachineCompleted {
		t.Fatalf("expected MachineCompleted, got %d", m.State())
	}
}

func TestTransitToInvalidTarget(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "order-1")
	transit(t, m, ctx, "pending")

	err := m.TransitTo(ctx, "shipped", nil)
	if !errors.Is(err, ErrNoTransition) {
		t.Fatalf("expected ErrNoTransition, got %v", err)
	}
	if m.CurrentNode() != "pending" {
		t.Fatal("state should not change on failed transit")
	}
}

func TestTransitToSameTargetFails(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "order-1")
	transit(t, m, ctx, "pending", "paid")

	err := m.TransitTo(ctx, "paid", nil)
	if !errors.Is(err, ErrNoTransition) {
		t.Fatalf("expected ErrNoTransition, got %v", err)
	}
}

func TestTransitToAfterCompletion(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "order-1")
	transit(t, m, ctx, "pending", "paid", "shipped", NodeEnd)

	err := m.TransitTo(ctx, "pending", nil)
	if !errors.Is(err, ErrMachineNotRunning) {
		t.Fatalf("expected ErrMachineNotRunning, got %v", err)
	}
}

func TestTransitToWithSelfActions(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "order-1")
	transit(t, m, ctx, "pending", "paid")

	if err := m.TransitTo(ctx, "shipped", nil, "audit", "retry"); err != nil {
		t.Fatal(err)
	}
	if m.CurrentNode() != "shipped" {
		t.Fatalf("expected shipped, got %s", m.CurrentNode())
	}
}

func TestTransitToWithInvalidSelfActionIndex(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "order-1")
	transit(t, m, ctx, "pending", "paid")

	err := m.TransitTo(ctx, "shipped", nil, "nonexistent")
	if !errors.Is(err, ErrSelfActionNotFound) {
		t.Fatalf("expected ErrSelfActionNotFound, got %v", err)
	}
	if m.CurrentNode() != "paid" {
		t.Fatal("state should not change on invalid self-action name")
	}
}

func TestTransitToWithTransitionIndexAsSelfAction(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "order-1")
	transit(t, m, ctx, "pending", "paid")

	// "shipped" is a transition target, not a self-action name — must return ErrSelfActionNotFound
	err := m.TransitTo(ctx, "shipped", nil, "shipped")
	if !errors.Is(err, ErrSelfActionNotFound) {
		t.Fatalf("expected ErrSelfActionNotFound, got %v", err)
	}
}

// === RunSelf Tests ===

func TestRunSelf(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "order-1")
	transit(t, m, ctx, "pending", "paid")

	if err := m.RunSelf(ctx, "audit", nil); err != nil {
		t.Fatal(err)
	}
	if m.CurrentNode() != "paid" {
		t.Fatal("RunSelf should not change state")
	}
}

func TestRunSelfOnTransitionIndex(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "order-1")
	transit(t, m, ctx, "pending", "paid")

	err := m.RunSelf(ctx, "nonexistent", nil)
	if !errors.Is(err, ErrSelfActionNotFound) {
		t.Fatalf("expected ErrSelfActionNotFound, got %v", err)
	}
}

func TestRunSelfInvalidIndex(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "order-1")

	err := m.RunSelf(ctx, "nonexistent", nil)
	if !errors.Is(err, ErrSelfActionNotFound) {
		t.Fatalf("expected ErrSelfActionNotFound, got %v", err)
	}
}

func TestRunSelfNotRunning(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "order-1")
	transit(t, m, ctx, "pending", "paid", "shipped", NodeEnd)

	err := m.RunSelf(ctx, "audit", nil)
	if !errors.Is(err, ErrMachineNotRunning) {
		t.Fatalf("expected ErrMachineNotRunning, got %v", err)
	}
}

// === Cancel Tests ===

func TestForceCancel(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "order-1")

	if err := m.Cancel(ctx, true); err != nil {
		t.Fatal(err)
	}
	if m.State() != MachineCancelled {
		t.Fatalf("expected MachineCancelled, got %d", m.State())
	}
}

func TestForceCancelTriggersOnMachineExit(t *testing.T) {
	ctx := context.Background()
	exitCalled := false
	b := NewBuilder[testMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) { n.Transition(NodeEnd, nop()) })
	b.OnMachineExit(func(ctx Context[testMeta]) error {
		exitCalled = true
		return nil
	})
	g, _ := b.Build()

	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "test")
	m.Cancel(ctx, true)

	if !exitCalled {
		t.Fatal("OnMachineExit should be called on force cancel")
	}
}

func TestNonForceCancel(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "order-1")

	if err := m.Cancel(ctx, false); err != nil {
		t.Fatal(err)
	}

	if m.State() != MachineRunning {
		t.Fatal("expected still running after non-force cancel")
	}

	err := m.TransitTo(ctx, "pending", nil)
	if !errors.Is(err, ErrCancelPending) {
		t.Fatalf("expected ErrCancelPending, got %v", err)
	}
	if m.State() != MachineCancelled {
		t.Fatalf("expected MachineCancelled, got %d", m.State())
	}
}

func TestCancelNotRunning(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "order-1")
	m.Cancel(ctx, true)

	err := m.Cancel(ctx, true)
	if !errors.Is(err, ErrMachineNotRunning) {
		t.Fatalf("expected ErrMachineNotRunning, got %v", err)
	}
}

// === ForceState Tests ===

func TestForceState(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "order-1")

	if err := m.ForceState(ctx, "shipped"); err != nil {
		t.Fatal(err)
	}
	if m.CurrentNode() != "shipped" {
		t.Fatalf("expected shipped, got %s", m.CurrentNode())
	}
}

func TestForceStateToEnd(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "order-1")

	if err := m.ForceState(ctx, NodeEnd); err != nil {
		t.Fatal(err)
	}
	if m.State() != MachineCompleted {
		t.Fatalf("expected MachineCompleted, got %d", m.State())
	}
}

func TestForceStateClearsCancelPending(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "order-1")
	transit(t, m, ctx, "pending")
	m.Cancel(ctx, false)

	m.ForceState(ctx, "paid")
	if err := m.TransitTo(ctx, "shipped", nil); err != nil {
		t.Fatalf("expected no error after ForceState cleared cancelPending, got %v", err)
	}
}

func TestForceStateInvalidNode(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "order-1")

	err := m.ForceState(ctx, "nonexistent")
	if !errors.Is(err, ErrNodeNotFound) {
		t.Fatalf("expected ErrNodeNotFound, got %v", err)
	}
}

// === Manager Tests ===

func TestManagerCreate(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	mgr := NewManager(g)

	m, err := mgr.Create(ctx, "order-1")
	if err != nil {
		t.Fatal(err)
	}
	if m.ID() != "order-1" {
		t.Fatalf("expected id order-1, got %s", m.ID())
	}
	if m.CurrentNode() != NodeStart {
		t.Fatalf("expected %s, got %s", NodeStart, m.CurrentNode())
	}
}

func TestManagerCreateDuplicate(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	mgr := NewManager(g)
	mgr.Create(ctx, "order-1")

	_, err := mgr.Create(ctx, "order-1")
	if !errors.Is(err, ErrMachineExists) {
		t.Fatalf("expected ErrMachineExists, got %v", err)
	}
}

func TestManagerGet(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	mgr := NewManager(g)
	mgr.Create(ctx, "order-1")

	m, ok := mgr.Get("order-1")
	if !ok || m == nil {
		t.Fatal("expected to find order-1")
	}

	_, ok = mgr.Get("nonexistent")
	if ok {
		t.Fatal("expected not found for nonexistent key")
	}
}

func TestManagerCancel(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	mgr := NewManager(g)
	mgr.Create(ctx, "order-1")

	if err := mgr.Cancel(ctx, "order-1", true); err != nil {
		t.Fatal(err)
	}

	_, ok := mgr.Get("order-1")
	if ok {
		t.Fatal("expected machine removed after cancel")
	}
}

func TestManagerCancelNotFound(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	mgr := NewManager(g)

	err := mgr.Cancel(ctx, "nonexistent", true)
	if !errors.Is(err, ErrMachineNotFound) {
		t.Fatalf("expected ErrMachineNotFound, got %v", err)
	}
}

func TestManagerForceState(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	mgr := NewManager(g)
	mgr.Create(ctx, "order-1")

	if err := mgr.ForceState(ctx, "order-1", "shipped"); err != nil {
		t.Fatal(err)
	}

	m, _ := mgr.Get("order-1")
	if m.CurrentNode() != "shipped" {
		t.Fatalf("expected shipped, got %s", m.CurrentNode())
	}
}

func TestManagerForceStateNotFound(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	mgr := NewManager(g)

	err := mgr.ForceState(ctx, "nonexistent", "paid")
	if !errors.Is(err, ErrMachineNotFound) {
		t.Fatalf("expected ErrMachineNotFound, got %v", err)
	}
}

// === Machine Hooks Tests ===

func TestOnMachineEnterAndExit(t *testing.T) {
	ctx := context.Background()
	enterCalled := false
	exitCalled := false
	var exitState MachineState

	b := NewBuilder[testMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) {
		n.Transition(NodeEnd, nop())
	})
	b.OnMachineEnter(func(ctx Context[testMeta]) error {
		enterCalled = true
		return nil
	})
	b.OnMachineExit(func(ctx Context[testMeta]) error {
		exitCalled = true
		exitState = ctx.State
		return nil
	})

	g, _ := b.Build()
	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "test")

	if !enterCalled {
		t.Fatal("OnMachineEnter should be called during Create")
	}

	m.TransitTo(ctx, NodeEnd, nil)

	if !exitCalled {
		t.Fatal("OnMachineExit should be called when reaching end")
	}
	if exitState != MachineCompleted {
		t.Fatalf("expected MachineCompleted in exit hook, got %d", exitState)
	}
}

func TestOnMachineEnterFailure(t *testing.T) {
	ctx := context.Background()
	b := NewBuilder[testMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) { n.Transition(NodeEnd, nop()) })
	b.OnMachineEnter(func(ctx Context[testMeta]) error {
		return errors.New("enter failed")
	})

	g, _ := b.Build()
	mgr := NewManager(g)
	_, err := mgr.Create(ctx, "test")
	if err == nil || err.Error() != "enter failed" {
		t.Fatalf("expected enter failed, got %v", err)
	}

	_, ok := mgr.Get("test")
	if ok {
		t.Fatal("machine should not be registered on OnMachineEnter failure")
	}
}

func TestNodeOnEnterFailure(t *testing.T) {
	ctx := context.Background()
	b := NewBuilder[testMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) {
		n.OnEnter(func(ctx Context[testMeta]) error { return errors.New("start enter fail") })
		n.Transition(NodeEnd, nop())
	})

	g, _ := b.Build()
	mgr := NewManager(g)
	_, err := mgr.Create(ctx, "test")
	if err == nil || err.Error() != "start enter fail" {
		t.Fatalf("expected start enter fail, got %v", err)
	}
}

// === Persistence Tests ===

func TestPersistenceBasic(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	store := newMemoryStore[testMeta]()
	mgr := NewManager(g, WithStore(store))

	m, _ := mgr.Create(ctx, "order-1")

	snap, err := store.Load(ctx, "order-1")
	if err != nil {
		t.Fatal(err)
	}
	if snap.CurrentNode != NodeStart {
		t.Fatalf("expected %s in store, got %s", NodeStart, snap.CurrentNode)
	}

	m.TransitTo(ctx, "pending", nil)
	snap, _ = store.Load(ctx, "order-1")
	if snap.CurrentNode != "pending" {
		t.Fatalf("expected pending in store, got %s", snap.CurrentNode)
	}
}

func TestPersistenceDeleteOnCompletion(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	store := newMemoryStore[testMeta]()
	mgr := NewManager(g, WithStore(store))

	m, _ := mgr.Create(ctx, "order-1")
	transit(t, m, ctx, "pending", "paid", "shipped", NodeEnd)

	_, err := store.Load(ctx, "order-1")
	if err == nil {
		t.Fatal("expected snapshot deleted after completion")
	}
}

func TestPersistenceDeleteOnCancel(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	store := newMemoryStore[testMeta]()
	mgr := NewManager(g, WithStore(store))

	mgr.Create(ctx, "order-1")
	mgr.Cancel(ctx, "order-1", true)

	_, err := store.Load(ctx, "order-1")
	if err == nil {
		t.Fatal("expected snapshot deleted after cancel")
	}
}

func TestPersistenceCancelPending(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	store := newMemoryStore[testMeta]()
	mgr := NewManager(g, WithStore(store))

	m, _ := mgr.Create(ctx, "order-1")
	m.Cancel(ctx, false)

	snap, _ := store.Load(ctx, "order-1")
	if !snap.CancelPending {
		t.Fatal("expected CancelPending=true in snapshot")
	}
}

// === Recover Tests ===

func TestRecover(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	store := newMemoryStore[testMeta]()

	store.Save(ctx, "order-1", Snapshot[testMeta]{
		MachineID:   "order-1",
		CurrentNode: "paid",
		State:       MachineRunning,
		Metadata:    testMeta{OrderID: "001"},
	})

	mgr := NewManager(g, WithStore(store))
	if err := mgr.Recover(ctx); err != nil {
		t.Fatal(err)
	}

	m, ok := mgr.Get("order-1")
	if !ok {
		t.Fatal("expected order-1 recovered")
	}
	if m.CurrentNode() != "paid" {
		t.Fatalf("expected paid, got %s", m.CurrentNode())
	}

	if err := m.TransitTo(ctx, "shipped", nil); err != nil {
		t.Fatal(err)
	}
}

func TestRecoverSeesRunSelfPersistedSnapshot(t *testing.T) {
	type ptrMeta struct {
		Count *int
	}

	cloneMeta := func(m ptrMeta) ptrMeta {
		count := *m.Count
		return ptrMeta{Count: &count}
	}

	ctx := context.Background()
	b := NewBuilder[ptrMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[ptrMeta]) {
		n.Self("inc", ActionHandlerFunc[ptrMeta](func(ctx Context[ptrMeta]) error {
			*ctx.Metadata.Count += 1
			return nil
		}))
		n.Transition("step1")
	})
	b.Node("step1", func(n *NodeBuilder[ptrMeta]) {
		n.Transition(NodeEnd)
	})
	g, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}

	store := newCloningMemoryStore(cloneMeta)
	count := 0
	mgr := NewManager(g, WithStore[ptrMeta](store))
	m, err := mgr.Create(ctx, "order-1", WithMetadata(ptrMeta{Count: &count}))
	if err != nil {
		t.Fatal(err)
	}

	if err := m.RunSelf(ctx, "inc", nil); err != nil {
		t.Fatal(err)
	}

	saved, err := store.Load(ctx, "order-1")
	if err != nil {
		t.Fatal(err)
	}
	if *saved.Metadata.Count != 1 {
		t.Fatalf("expected stored count 1 after RunSelf, got %d", *saved.Metadata.Count)
	}

	mgr2 := NewManager(g, WithStore[ptrMeta](store))
	if err := mgr2.Recover(ctx); err != nil {
		t.Fatal(err)
	}

	recovered, ok := mgr2.Get("order-1")
	if !ok {
		t.Fatal("expected recovered machine")
	}
	if *recovered.Snapshot().Metadata.Count != 1 {
		t.Fatalf("expected recovered count 1, got %d", *recovered.Snapshot().Metadata.Count)
	}
}

func TestRecoverSkipsInvalidNode(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	store := newMemoryStore[testMeta]()

	store.Save(ctx, "order-old", Snapshot[testMeta]{
		MachineID:   "order-old",
		CurrentNode: "nonexistent_node",
		State:       MachineRunning,
	})

	mgr := NewManager(g, WithStore(store))
	if err := mgr.Recover(ctx); err != nil {
		t.Fatal(err)
	}

	_, ok := mgr.Get("order-old")
	if ok {
		t.Fatal("should not recover snapshot with invalid node")
	}
}

func TestRecoverSkipsExisting(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	store := newMemoryStore[testMeta]()

	mgr := NewManager(g, WithStore(store))
	m, _ := mgr.Create(ctx, "order-1")
	m.TransitTo(ctx, "pending", nil)

	store.Save(ctx, "order-1", Snapshot[testMeta]{
		MachineID:   "order-1",
		CurrentNode: NodeStart,
		State:       MachineRunning,
	})

	mgr.Recover(ctx)
	existing, _ := mgr.Get("order-1")
	if existing.CurrentNode() != "pending" {
		t.Fatalf("expected existing machine at pending, got %s", existing.CurrentNode())
	}
}

func TestRecoverWithCancelPending(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	store := newMemoryStore[testMeta]()

	store.Save(ctx, "order-1", Snapshot[testMeta]{
		MachineID:     "order-1",
		CurrentNode:   "paid",
		State:         MachineRunning,
		CancelPending: true,
	})

	mgr := NewManager(g, WithStore(store))
	mgr.Recover(ctx)

	m, ok := mgr.Get("order-1")
	if !ok {
		t.Fatal("expected order-1 recovered")
	}

	err := m.TransitTo(ctx, "shipped", nil)
	if !errors.Is(err, ErrCancelPending) {
		t.Fatalf("expected ErrCancelPending, got %v", err)
	}
}

// === Metadata Tests ===

func TestMetadata(t *testing.T) {
	ctx := context.Background()
	called := false
	b := NewBuilder[testMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) {
		n.Transition(NodeEnd, ActionHandlerFunc[testMeta](func(ctx Context[testMeta]) error {
			if ctx.Metadata.OrderID != "123" {
				t.Fatalf("expected OrderID=123, got %v", ctx.Metadata.OrderID)
			}
			called = true
			return nil
		}))
	})
	g, _ := b.Build()

	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "test", WithMetadata(testMeta{OrderID: "123"}))
	m.TransitTo(ctx, NodeEnd, nil)

	if !called {
		t.Fatal("handler should have been called")
	}
}

// === Handler Error Tests ===

func TestTransitionHandlerError(t *testing.T) {
	ctx := context.Background()
	b := NewBuilder[testMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) {
		n.Transition(NodeEnd, ActionHandlerFunc[testMeta](func(ctx Context[testMeta]) error {
			return errors.New("handler error")
		}))
	})
	g, _ := b.Build()

	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "test")

	err := m.TransitTo(ctx, NodeEnd, nil)
	if err == nil || err.Error() != "handler error" {
		t.Fatalf("expected handler error, got %v", err)
	}
	if m.CurrentNode() != NodeStart {
		t.Fatal("state should not change on handler error")
	}
}

func TestOnExitHookError(t *testing.T) {
	ctx := context.Background()
	b := NewBuilder[testMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) {
		n.OnExit(func(ctx Context[testMeta]) error { return errors.New("exit error") })
		n.Transition(NodeEnd, nop())
	})
	g, _ := b.Build()

	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "test")

	err := m.TransitTo(ctx, NodeEnd, nil)
	if err == nil || err.Error() != "exit error" {
		t.Fatalf("expected exit error, got %v", err)
	}
	if m.CurrentNode() != NodeStart {
		t.Fatal("state should not change on OnExit error (pre-commit)")
	}
}

func TestOnEnterHookErrorPostCommit(t *testing.T) {
	ctx := context.Background()
	b := NewBuilder[testMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) {
		n.Transition("middle", nop())
	})
	b.Node("middle", func(n *NodeBuilder[testMeta]) {
		n.OnEnter(func(ctx Context[testMeta]) error { return errors.New("enter error") })
		n.Transition(NodeEnd, nop())
	})
	g, _ := b.Build()

	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "test")

	err := m.TransitTo(ctx, "middle", nil)
	if err == nil || !errors.Is(err, ErrOnEnterFailed) {
		t.Fatalf("expected ErrOnEnterFailed, got %v", err)
	}
	if m.CurrentNode() != "middle" {
		t.Fatalf("expected middle (committed), got %s", m.CurrentNode())
	}
}

// === Completed Machine Removal from Manager ===

func TestCompletedMachineRemovedFromManager(t *testing.T) {
	ctx := context.Background()
	g := buildOrderGraph(t)
	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "order-1")
	transit(t, m, ctx, "pending", "paid", "shipped", NodeEnd)

	_, ok := mgr.Get("order-1")
	if ok {
		t.Fatal("expected machine removed from manager after completion")
	}
}

// === Post-commit Sentinel Error Tests ===

func TestOnMachineExitFailureOnCompletion(t *testing.T) {
	ctx := context.Background()
	b := NewBuilder[testMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) {
		n.Transition(NodeEnd, nop())
	})
	b.OnMachineExit(func(ctx Context[testMeta]) error {
		return errors.New("exit hook error")
	})
	g, _ := b.Build()

	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "test")

	err := m.TransitTo(ctx, NodeEnd, nil)
	if !errors.Is(err, ErrOnMachineExitFailed) {
		t.Fatalf("expected ErrOnMachineExitFailed, got %v", err)
	}
	if m.State() != MachineCompleted {
		t.Fatal("state should be Completed despite OnMachineExit failure")
	}
}

func TestOnMachineExitFailureOnForceCancel(t *testing.T) {
	ctx := context.Background()
	b := NewBuilder[testMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) {
		n.Transition(NodeEnd, nop())
	})
	b.OnMachineExit(func(ctx Context[testMeta]) error {
		return errors.New("exit hook error")
	})
	g, _ := b.Build()

	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "test")

	err := m.Cancel(ctx, true)
	if !errors.Is(err, ErrOnMachineExitFailed) {
		t.Fatalf("expected ErrOnMachineExitFailed, got %v", err)
	}
	if m.State() != MachineCancelled {
		t.Fatal("state should be Cancelled despite OnMachineExit failure")
	}
}

func TestOnMachineExitFailureOnCancelPending(t *testing.T) {
	ctx := context.Background()
	b := NewBuilder[testMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) {
		n.Transition(NodeEnd, nop())
	})
	b.OnMachineExit(func(ctx Context[testMeta]) error {
		return errors.New("exit hook error")
	})
	g, _ := b.Build()

	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "test")
	m.Cancel(ctx, false)

	err := m.TransitTo(ctx, NodeEnd, nil)
	if !errors.Is(err, ErrOnMachineExitFailed) {
		t.Fatalf("expected ErrOnMachineExitFailed, got %v", err)
	}
	if m.State() != MachineCancelled {
		t.Fatal("state should be Cancelled")
	}
}

func TestStoreFailureWrapped(t *testing.T) {
	ctx := context.Background()
	b := NewBuilder[testMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) {
		n.Transition(NodeEnd, nop())
	})
	g, _ := b.Build()

	m := New("test", g, WithOnPersist[testMeta](func(ctx context.Context, s Snapshot[testMeta]) error {
		return errors.New("store down")
	}))

	err := m.TransitTo(ctx, NodeEnd, nil)
	if !errors.Is(err, ErrStoreFailure) {
		t.Fatalf("expected ErrStoreFailure, got %v", err)
	}
}

func TestRunSelfTriggersPersistCallback(t *testing.T) {
	ctx := context.Background()
	called := 0

	b := NewBuilder[testMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) {
		n.Self("audit", ActionHandlerFunc[testMeta](func(ctx Context[testMeta]) error {
			return nil
		}))
		n.Transition(NodeEnd, nop())
	})
	g, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}

	m := New("test", g, WithOnPersist[testMeta](func(ctx context.Context, s Snapshot[testMeta]) error {
		called++
		return nil
	}))

	if err := m.RunSelf(ctx, "audit", nil); err != nil {
		t.Fatal(err)
	}
	if called != 1 {
		t.Fatalf("expected RunSelf to trigger persist once, got %d", called)
	}
}

func TestSnapshotMetadataValueCopy(t *testing.T) {
	ctx := context.Background()
	b := NewBuilder[testMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) {
		n.Transition(NodeEnd, nop())
	})
	g, _ := b.Build()

	m := New("test", g, WithMetadata(testMeta{OrderID: "original"}))
	snap := m.Snapshot()

	snap.Metadata.OrderID = "mutated"
	smCtx := m.BuildContext(ctx, nil)
	if smCtx.Metadata.OrderID != "original" {
		t.Fatalf("expected original, got %v", smCtx.Metadata.OrderID)
	}
}

func TestFromSnapshotMetadataValueCopy(t *testing.T) {
	ctx := context.Background()
	b := NewBuilder[testMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) {
		n.Transition(NodeEnd, nop())
	})
	g, _ := b.Build()

	snap := Snapshot[testMeta]{
		MachineID:   "test",
		CurrentNode: NodeStart,
		State:       MachineRunning,
		Metadata:    testMeta{OrderID: "original"},
	}
	m := FromSnapshot(g, snap)

	snap.Metadata.OrderID = "mutated"
	smCtx := m.BuildContext(ctx, nil)
	if smCtx.Metadata.OrderID != "original" {
		t.Fatalf("expected original, got %v", smCtx.Metadata.OrderID)
	}
}

func TestGraphNodeImmutability(t *testing.T) {
	g := buildOrderGraph(t)
	node, ok := g.Node("paid")
	if !ok {
		t.Fatal("expected paid node")
	}

	node.ID = "hacked"
	original, _ := g.Node("paid")
	if original.ID != "paid" {
		t.Fatalf("expected paid, got %s — graph mutated through Node() return", original.ID)
	}
}

func TestGraphNodeSliceImmutability(t *testing.T) {
	g := buildOrderGraph(t)
	node, _ := g.Node("paid")

	if len(node.Transitions) == 0 {
		t.Fatal("expected transitions on paid")
	}
	node.Transitions[0] = TransitionDef[testMeta]{Target: "hacked"}

	original, _ := g.Node("paid")
	if original.Transitions[0].Target != "shipped" {
		t.Fatal("graph Transitions slice was mutated through Node() return")
	}
}

// === Context embeds context.Context ===

func TestContextEmbedsGoContext(t *testing.T) {
	ctx := context.Background()
	b := NewBuilder[testMeta]()
	var receivedCtx Context[testMeta]
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) {
		n.Transition(NodeEnd, ActionHandlerFunc[testMeta](func(ctx Context[testMeta]) error {
			receivedCtx = ctx
			return nil
		}))
	})
	g, _ := b.Build()

	type ctxKey string
	goCtx := context.WithValue(ctx, ctxKey("k"), "v")
	m := New("test", g)
	m.TransitTo(goCtx, NodeEnd, nil)

	if receivedCtx.Value(ctxKey("k")) != "v" {
		t.Fatal("expected Go context value to propagate through Context")
	}
}

// ============================================================
// === Chaos Tests
// ============================================================

// buildChaosGraph:
//   __start__ → init → reviewing → approved → processing → shipping → __end__
//                        ↓                        ↓
//                     rejected → __end__       failed → shipping
//               init → rejected (direct reject)

func buildChaosGraph(t *testing.T, hooks *chaosHooks[testMeta]) *Graph[testMeta] {
	t.Helper()
	b := NewBuilder[testMeta]()

	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) {
		n.Transition("init", ActionHandlerFunc[testMeta](hooks.handler("__start__>init")))
	})

	b.Node("init", func(n *NodeBuilder[testMeta]) {
		n.OnEnter(hooks.track("enter:init"))
		n.Transition("reviewing", ActionHandlerFunc[testMeta](hooks.handler("init>reviewing")))
		n.Transition("rejected", ActionHandlerFunc[testMeta](hooks.handler("init>rejected")))
	})

	b.Group("approval", func(g *GroupBuilder[testMeta]) {
		g.OnEnter(hooks.track("enter:approval-group"))
		g.OnExit(hooks.track("exit:approval-group"))
		g.Self("audit", ActionHandlerFunc[testMeta](hooks.handler("approval:audit")))

		g.Node("reviewing", func(n *NodeBuilder[testMeta]) {
			n.OnEnter(hooks.track("enter:reviewing"))
			n.OnExit(hooks.track("exit:reviewing"))
			n.Self("poll", ActionHandlerFunc[testMeta](hooks.handler("reviewing:poll")))
			n.Transition("approved", ActionHandlerFunc[testMeta](hooks.handler("reviewing>approved")))
			n.Transition("rejected", ActionHandlerFunc[testMeta](hooks.handler("reviewing>rejected")))
		})
		g.Node("approved", func(n *NodeBuilder[testMeta]) {
			n.OnEnter(hooks.track("enter:approved"))
			n.OnExit(hooks.track("exit:approved"))
			n.Transition("processing", ActionHandlerFunc[testMeta](hooks.handler("approved>processing")))
		})
	})

	b.Group("fulfillment", func(g *GroupBuilder[testMeta]) {
		g.OnEnter(hooks.track("enter:fulfillment-group"))
		g.OnExit(hooks.track("exit:fulfillment-group"))
		g.Self("log", ActionHandlerFunc[testMeta](hooks.handler("fulfillment:log")))

		g.Node("processing", func(n *NodeBuilder[testMeta]) {
			n.OnEnter(hooks.track("enter:processing"))
			n.OnExit(hooks.track("exit:processing"))
			n.Transition("shipping", ActionHandlerFunc[testMeta](hooks.handler("processing>shipping")))
			n.Transition("failed", ActionHandlerFunc[testMeta](hooks.handler("processing>failed")))
		})
		g.Node("shipping", func(n *NodeBuilder[testMeta]) {
			n.OnEnter(hooks.track("enter:shipping"))
			n.OnExit(hooks.track("exit:shipping"))
			n.Transition(NodeEnd, ActionHandlerFunc[testMeta](hooks.handler("shipping>end")))
		})
		g.Node("failed", func(n *NodeBuilder[testMeta]) {
			n.OnEnter(hooks.track("enter:failed"))
			n.OnExit(hooks.track("exit:failed"))
			n.Self("retry-prep", ActionHandlerFunc[testMeta](hooks.handler("failed:retry-prep")))
			n.Transition("shipping", ActionHandlerFunc[testMeta](hooks.handler("failed>shipping")))
		})
	})

	b.Node("rejected", func(n *NodeBuilder[testMeta]) {
		n.OnEnter(hooks.track("enter:rejected"))
		n.Transition(NodeEnd, ActionHandlerFunc[testMeta](hooks.handler("rejected>end")))
	})

	b.OnMachineEnter(hooks.track("machine:enter"))
	b.OnMachineExit(hooks.track("machine:exit"))

	g, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}
	return g
}

type chaosHooks[T any] struct {
	mu       sync.Mutex
	trace    []string
	failures map[string]error
}

func newChaosHooks[T any]() *chaosHooks[T] {
	return &chaosHooks[T]{failures: make(map[string]error)}
}

func (h *chaosHooks[T]) track(name string) Hook[T] {
	return func(ctx Context[T]) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.trace = append(h.trace, name)
		if err, ok := h.failures[name]; ok {
			return err
		}
		return nil
	}
}

func (h *chaosHooks[T]) handler(name string) func(Context[T]) error {
	return func(ctx Context[T]) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.trace = append(h.trace, name)
		if err, ok := h.failures[name]; ok {
			return err
		}
		return nil
	}
}

func (h *chaosHooks[T]) fail(name string, err error) {
	h.mu.Lock()
	h.failures[name] = err
	h.mu.Unlock()
}
func (h *chaosHooks[T]) unfail(name string) { h.mu.Lock(); delete(h.failures, name); h.mu.Unlock() }
func (h *chaosHooks[T]) reset()             { h.mu.Lock(); h.trace = nil; h.mu.Unlock() }

func (h *chaosHooks[T]) getTrace() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	cp := make([]string, len(h.trace))
	copy(cp, h.trace)
	return cp
}

func TestChaos_RapidFireInvalidCalls(t *testing.T) {
	ctx := context.Background()
	hooks := newChaosHooks[testMeta]()
	g := buildChaosGraph(t, hooks)
	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "chaos-1")
	transit(t, m, ctx, "init")

	unreachable := []NodeID{"shipped", NodeEnd, "processing", "failed", "approved", "nonexistent"}
	for _, target := range unreachable {
		err := m.TransitTo(ctx, target, nil)
		if !errors.Is(err, ErrNoTransition) {
			t.Fatalf("expected ErrNoTransition for %s, got %v", target, err)
		}
	}
	if m.CurrentNode() != "init" {
		t.Fatalf("state should still be init, got %s", m.CurrentNode())
	}

	m.TransitTo(ctx, "reviewing", nil)

	for i := 0; i < 5; i++ {
		err := m.TransitTo(ctx, "reviewing", nil)
		if !errors.Is(err, ErrNoTransition) {
			t.Fatalf("repeat transit attempt %d: expected ErrNoTransition, got %v", i, err)
		}
	}

	for _, name := range []string{"nonexistent", "invalid", "fake", "gone"} {
		err := m.RunSelf(ctx, name, nil)
		if !errors.Is(err, ErrSelfActionNotFound) {
			t.Fatalf("expected ErrSelfActionNotFound for name=%s, got %v", name, err)
		}
	}
}

func TestChaos_HandlerCrashAndRecovery(t *testing.T) {
	ctx := context.Background()
	hooks := newChaosHooks[testMeta]()
	g := buildChaosGraph(t, hooks)
	store := newMemoryStore[testMeta]()
	mgr := NewManager(g, WithStore(store))
	m, _ := mgr.Create(ctx, "chaos-2")
	transit(t, m, ctx, "init", "reviewing", "approved", "processing")

	hooks.fail("processing>shipping", errors.New("payment gateway timeout"))

	err := m.TransitTo(ctx, "shipping", nil)
	if err == nil || err.Error() != "payment gateway timeout" {
		t.Fatalf("expected gateway error, got %v", err)
	}
	if m.CurrentNode() != "processing" {
		t.Fatalf("expected processing, got %s", m.CurrentNode())
	}

	hooks.fail("processing>shipping", errors.New("connection reset"))
	err = m.TransitTo(ctx, "shipping", nil)
	if err == nil || err.Error() != "connection reset" {
		t.Fatalf("expected connection reset, got %v", err)
	}

	hooks.unfail("processing>shipping")
	if err := m.TransitTo(ctx, "shipping", nil); err != nil {
		t.Fatalf("expected success after fix, got %v", err)
	}
	if m.CurrentNode() != "shipping" {
		t.Fatalf("expected shipping, got %s", m.CurrentNode())
	}

	snap, _ := store.Load(ctx, "chaos-2")
	if snap.CurrentNode != "shipping" {
		t.Fatalf("store should have shipping, got %s", snap.CurrentNode)
	}
}

func TestChaos_HookCrashPreAndPostCommit(t *testing.T) {
	ctx := context.Background()
	hooks := newChaosHooks[testMeta]()
	g := buildChaosGraph(t, hooks)
	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "chaos-3")
	transit(t, m, ctx, "init", "reviewing")

	hooks.fail("exit:reviewing", errors.New("audit log unavailable"))

	err := m.TransitTo(ctx, "approved", nil)
	if err == nil || err.Error() != "audit log unavailable" {
		t.Fatalf("expected audit log error, got %v", err)
	}
	if m.CurrentNode() != "reviewing" {
		t.Fatal("pre-commit OnExit failure should not change state")
	}

	hooks.unfail("exit:reviewing")
	hooks.fail("enter:approved", errors.New("notification service down"))

	err = m.TransitTo(ctx, "approved", nil)
	if !errors.Is(err, ErrOnEnterFailed) {
		t.Fatalf("expected ErrOnEnterFailed, got %v", err)
	}
	if m.CurrentNode() != "approved" {
		t.Fatalf("expected approved (committed), got %s", m.CurrentNode())
	}

	hooks.unfail("enter:approved")
	if err := m.TransitTo(ctx, "processing", nil); err != nil {
		t.Fatalf("should continue after post-commit error, got %v", err)
	}
}

func TestChaos_MachineExitCrashOnCompletion(t *testing.T) {
	ctx := context.Background()
	hooks := newChaosHooks[testMeta]()
	g := buildChaosGraph(t, hooks)
	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "chaos-4")
	transit(t, m, ctx, "init", "reviewing", "approved", "processing", "shipping")

	hooks.fail("machine:exit", errors.New("cleanup service exploded"))

	err := m.TransitTo(ctx, NodeEnd, nil)
	if !errors.Is(err, ErrOnMachineExitFailed) {
		t.Fatalf("expected ErrOnMachineExitFailed, got %v", err)
	}
	if m.State() != MachineCompleted {
		t.Fatal("should be Completed despite OnMachineExit failure")
	}
	if err := m.TransitTo(ctx, "init", nil); !errors.Is(err, ErrMachineNotRunning) {
		t.Fatalf("expected ErrMachineNotRunning, got %v", err)
	}
	if err := m.RunSelf(ctx, "audit", nil); !errors.Is(err, ErrMachineNotRunning) {
		t.Fatalf("expected ErrMachineNotRunning on RunSelf, got %v", err)
	}
	if err := m.Cancel(ctx, true); !errors.Is(err, ErrMachineNotRunning) {
		t.Fatalf("expected ErrMachineNotRunning on Cancel, got %v", err)
	}
}

func TestChaos_StoreCrashMidTransit(t *testing.T) {
	ctx := context.Background()
	hooks := newChaosHooks[testMeta]()
	g := buildChaosGraph(t, hooks)

	store := &bombStore[testMeta]{inner: newMemoryStore[testMeta](), failAfter: 4}
	mgr := NewManager(g, WithStore[testMeta](store))
	m, _ := mgr.Create(ctx, "chaos-5") // save #1
	transit(t, m, ctx, "init")         // save #2
	m.TransitTo(ctx, "reviewing", nil) // save #3
	m.TransitTo(ctx, "approved", nil)  // save #4 — last successful

	err := m.TransitTo(ctx, "processing", nil)
	if !errors.Is(err, ErrStoreFailure) {
		t.Fatalf("expected ErrStoreFailure, got %v", err)
	}
	if m.CurrentNode() != "processing" {
		t.Fatalf("expected processing (committed), got %s", m.CurrentNode())
	}

	snap, err := store.inner.Load(ctx, "chaos-5")
	if err != nil {
		t.Fatal("expected old snapshot in store")
	}
	if snap.CurrentNode != "approved" {
		t.Fatalf("store should have approved, got %s", snap.CurrentNode)
	}
}

type bombStore[T any] struct {
	inner     *memoryStore[T]
	failAfter int
	count     int
	mu        sync.Mutex
}

func (s *bombStore[T]) Save(ctx context.Context, key string, snap Snapshot[T]) error {
	s.mu.Lock()
	s.count++
	n := s.count
	s.mu.Unlock()
	if n > s.failAfter {
		return errors.New("disk full")
	}
	return s.inner.Save(ctx, key, snap)
}
func (s *bombStore[T]) Load(ctx context.Context, key string) (Snapshot[T], error) {
	return s.inner.Load(ctx, key)
}
func (s *bombStore[T]) Delete(ctx context.Context, key string) error { return s.inner.Delete(ctx, key) }
func (s *bombStore[T]) ListAll(ctx context.Context) (map[string]Snapshot[T], error) {
	return s.inner.ListAll(ctx)
}

func TestChaos_ForceStateLeapfrogAndResume(t *testing.T) {
	ctx := context.Background()
	hooks := newChaosHooks[testMeta]()
	g := buildChaosGraph(t, hooks)
	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "chaos-6")

	if err := m.ForceState(ctx, "shipping"); err != nil {
		t.Fatal(err)
	}

	trace := hooks.getTrace()
	for _, step := range trace {
		if step == "enter:reviewing" || step == "enter:approved" || step == "enter:processing" {
			t.Fatalf("ForceState should not fire hooks, but got %s", step)
		}
	}

	hooks.reset()
	if err := m.TransitTo(ctx, NodeEnd, nil); err != nil {
		t.Fatal(err)
	}
	if m.State() != MachineCompleted {
		t.Fatal("expected completed")
	}

	trace = hooks.getTrace()
	found := map[string]bool{}
	for _, s := range trace {
		found[s] = true
	}
	if !found["exit:shipping"] {
		t.Fatal("expected exit:shipping hook")
	}
	if !found["machine:exit"] {
		t.Fatal("expected machine:exit hook")
	}
}

func TestChaos_ForceStateBackwardsAndRewalk(t *testing.T) {
	ctx := context.Background()
	hooks := newChaosHooks[testMeta]()
	g := buildChaosGraph(t, hooks)
	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "chaos-7")
	transit(t, m, ctx, "init", "reviewing", "approved", "processing", "shipping")

	if err := m.ForceState(ctx, "reviewing"); err != nil {
		t.Fatal(err)
	}
	if m.State() != MachineRunning {
		t.Fatal("expected still running")
	}

	hooks.reset()
	transit(t, m, ctx, "approved", "processing", "shipping", NodeEnd)
	if m.State() != MachineCompleted {
		t.Fatal("expected completed after re-walk")
	}
}

func TestChaos_ForceStateToEndThenRevive(t *testing.T) {
	ctx := context.Background()
	hooks := newChaosHooks[testMeta]()
	g := buildChaosGraph(t, hooks)
	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "chaos-8")

	m.ForceState(ctx, NodeEnd)
	if m.State() != MachineCompleted {
		t.Fatal("expected completed")
	}

	if err := m.ForceState(ctx, "init"); err != nil {
		t.Fatal(err)
	}
	if m.State() != MachineRunning {
		t.Fatal("expected running after revive")
	}

	transit(t, m, ctx, "rejected", NodeEnd)
	if m.State() != MachineCompleted {
		t.Fatal("expected completed")
	}
}

func TestChaos_CancelPendingInterruptedByForceState(t *testing.T) {
	ctx := context.Background()
	hooks := newChaosHooks[testMeta]()
	g := buildChaosGraph(t, hooks)
	store := newMemoryStore[testMeta]()
	mgr := NewManager(g, WithStore(store))
	m, _ := mgr.Create(ctx, "chaos-9")

	transit(t, m, ctx, "init", "reviewing")
	m.Cancel(ctx, false)

	m.ForceState(ctx, "processing")
	if err := m.TransitTo(ctx, "shipping", nil); err != nil {
		t.Fatalf("expected normal transit, got %v", err)
	}

	snap, _ := store.Load(ctx, "chaos-9")
	if snap.CancelPending {
		t.Fatal("cancelPending should be cleared after ForceState")
	}
}

func TestChaos_ConcurrentHammering(t *testing.T) {
	ctx := context.Background()
	hooks := newChaosHooks[testMeta]()
	g := buildChaosGraph(t, hooks)
	mgr := NewManager(g, WithActor[testMeta]())
	m, _ := mgr.Create(ctx, "chaos-10")
	transit(t, m, ctx, "init", "reviewing")

	var wg sync.WaitGroup
	errs := make([]error, 100)

	for i := 0; i < 30; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			errs[idx] = m.TransitTo(ctx, "approved", nil)
		}(i)
	}
	for i := 30; i < 60; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			errs[idx] = m.RunSelf(ctx, "audit", nil)
		}(i)
	}
	for i := 60; i < 90; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			errs[idx] = m.RunSelf(ctx, "poll", nil)
		}(i)
	}
	for i := 90; i < 100; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			errs[idx] = m.TransitTo(ctx, "rejected", nil)
		}(i)
	}

	wg.Wait()

	successCount := 0
	for _, err := range errs {
		if err == nil {
			successCount++
		}
	}
	if successCount < 1 {
		t.Fatal("expected at least one successful operation")
	}

	cur := m.CurrentNode()
	if cur != "approved" && cur != "rejected" && cur != "reviewing" {
		t.Fatalf("unexpected final state: %s", cur)
	}
}

func TestChaos_MultipleMachinesInterleavedErrors(t *testing.T) {
	ctx := context.Background()
	hooks := newChaosHooks[testMeta]()
	g := buildChaosGraph(t, hooks)
	store := newMemoryStore[testMeta]()
	mgr := NewManager(g, WithStore(store))

	m1, _ := mgr.Create(ctx, "order-A")
	transit(t, m1, ctx, "init", "reviewing", "approved", "processing")

	m2, _ := mgr.Create(ctx, "order-B")
	m2.TransitTo(ctx, "init", nil)
	m2.TransitTo(ctx, "reviewing", nil)
	mgr.Cancel(ctx, "order-B", true)

	m3, _ := mgr.Create(ctx, "order-C")
	m3.TransitTo(ctx, "init", nil)
	m3.TransitTo(ctx, "reviewing", nil)
	m3.Cancel(ctx, false)

	_, ok := mgr.Get("order-B")
	if ok {
		t.Fatal("order-B should be removed after force cancel")
	}

	err := m3.TransitTo(ctx, "approved", nil)
	if !errors.Is(err, ErrCancelPending) {
		t.Fatalf("expected ErrCancelPending for order-C, got %v", err)
	}
	_, ok = mgr.Get("order-C")
	if ok {
		t.Fatal("order-C should be removed after cancel pending triggered")
	}

	hooks.fail("processing>failed", errors.New("crash"))
	err = m1.TransitTo(ctx, "failed", nil)
	if err == nil {
		t.Fatal("expected error")
	}
	if m1.CurrentNode() != "processing" {
		t.Fatal("m1 should still be at processing")
	}

	hooks.unfail("processing>failed")
	transit(t, m1, ctx, "shipping", NodeEnd)

	_, ok = mgr.Get("order-A")
	if ok {
		t.Fatal("order-A should be removed after completion")
	}

	all, _ := store.ListAll(ctx)
	if len(all) != 0 {
		t.Fatalf("expected empty store, got %d entries", len(all))
	}
}

func TestChaos_FailLoopForceRecoverComplete(t *testing.T) {
	ctx := context.Background()
	hooks := newChaosHooks[testMeta]()
	g := buildChaosGraph(t, hooks)
	store := newMemoryStore[testMeta]()
	mgr := NewManager(g, WithStore(store))
	m, _ := mgr.Create(ctx, "chaos-11")
	transit(t, m, ctx, "init", "reviewing", "approved", "processing")

	m.TransitTo(ctx, "failed", nil)
	if m.CurrentNode() != "failed" {
		t.Fatal("expected failed")
	}

	m.RunSelf(ctx, "log", nil)
	m.RunSelf(ctx, "retry-prep", nil)

	hooks.fail("failed>shipping", errors.New("shipping API down"))
	for i := 0; i < 3; i++ {
		err := m.TransitTo(ctx, "shipping", nil)
		if err == nil {
			t.Fatal("expected error")
		}
	}
	if m.CurrentNode() != "failed" {
		t.Fatal("should still be at failed")
	}

	m.ForceState(ctx, "shipping")
	hooks.unfail("failed>shipping")

	if err := m.TransitTo(ctx, NodeEnd, nil); err != nil {
		t.Fatal(err)
	}
	if m.State() != MachineCompleted {
		t.Fatal("expected completed")
	}

	_, err := store.Load(ctx, "chaos-11")
	if err == nil {
		t.Fatal("expected snapshot deleted after completion")
	}
}

func TestChaos_RecoverStaleSnapshotsThenComplete(t *testing.T) {
	ctx := context.Background()
	hooks := newChaosHooks[testMeta]()
	g := buildChaosGraph(t, hooks)
	store := newMemoryStore[testMeta]()

	store.Save(ctx, "stale-1", Snapshot[testMeta]{
		MachineID:   "stale-1",
		CurrentNode: "reviewing",
		State:       MachineRunning,
		Metadata:    testMeta{Batch: 1},
	})
	store.Save(ctx, "stale-2", Snapshot[testMeta]{
		MachineID:     "stale-2",
		CurrentNode:   "processing",
		State:         MachineRunning,
		CancelPending: true,
	})
	store.Save(ctx, "stale-3", Snapshot[testMeta]{
		MachineID:   "stale-3",
		CurrentNode: "nonexistent_v2_node",
		State:       MachineRunning,
	})

	mgr := NewManager(g, WithStore(store))
	if err := mgr.Recover(ctx); err != nil {
		t.Fatal(err)
	}

	_, ok := mgr.Get("stale-3")
	if ok {
		t.Fatal("stale-3 should not be recovered (invalid node)")
	}

	m1, ok := mgr.Get("stale-1")
	if !ok {
		t.Fatal("stale-1 should be recovered")
	}
	transit(t, m1, ctx, "approved", "processing", "shipping", NodeEnd)
	if m1.State() != MachineCompleted {
		t.Fatal("stale-1 should be completed")
	}

	m2, ok := mgr.Get("stale-2")
	if !ok {
		t.Fatal("stale-2 should be recovered")
	}
	err := m2.TransitTo(ctx, "shipping", nil)
	if !errors.Is(err, ErrCancelPending) {
		t.Fatalf("expected ErrCancelPending for stale-2, got %v", err)
	}
	if m2.State() != MachineCancelled {
		t.Fatal("stale-2 should be cancelled")
	}

	all, _ := store.ListAll(ctx)
	if len(all) != 1 {
		t.Fatalf("expected 1 orphan snapshot (stale-3), got %d", len(all))
	}
}

func TestChaos_SelfActionFailureMidTransitTo(t *testing.T) {
	ctx := context.Background()
	hooks := newChaosHooks[testMeta]()
	g := buildChaosGraph(t, hooks)
	mgr := NewManager(g)
	m, _ := mgr.Create(ctx, "chaos-12")
	transit(t, m, ctx, "init", "reviewing", "approved", "processing")

	hooks.reset()
	if err := m.TransitTo(ctx, "shipping", nil, "log"); err != nil {
		t.Fatal(err)
	}
	trace := hooks.getTrace()
	if len(trace) < 2 || trace[0] != "fulfillment:log" {
		t.Fatalf("expected fulfillment:log first, got %v", trace)
	}

	m.ForceState(ctx, "processing")
	hooks.reset()

	hooks.fail("fulfillment:log", errors.New("logging service crashed"))
	err := m.TransitTo(ctx, "shipping", nil, "log")
	if err == nil || err.Error() != "logging service crashed" {
		t.Fatalf("expected logging crash, got %v", err)
	}
	if m.CurrentNode() != "processing" {
		t.Fatal("state should not change on self-action failure")
	}

	hooks.unfail("fulfillment:log")
	err = m.TransitTo(ctx, "shipping", nil, "nonexistent")
	if !errors.Is(err, ErrSelfActionNotFound) {
		t.Fatalf("expected ErrSelfActionNotFound for unknown self-action name, got %v", err)
	}
}

func TestChaos_FullLifecycleTorture(t *testing.T) {
	ctx := context.Background()
	hooks := newChaosHooks[testMeta]()
	g := buildChaosGraph(t, hooks)
	store := newMemoryStore[testMeta]()
	mgr := NewManager(g, WithStore(store))
	m, _ := mgr.Create(ctx, "torture-1")
	transit(t, m, ctx, "init", "reviewing", "approved", "processing")

	hooks.fail("processing>shipping", errors.New("timeout"))
	m.TransitTo(ctx, "shipping", nil)
	m.TransitTo(ctx, "shipping", nil)
	hooks.unfail("processing>shipping")

	m.TransitTo(ctx, "failed", nil)

	m.ForceState(ctx, "init")
	if m.State() != MachineRunning {
		t.Fatal("should be running after ForceState to init")
	}

	m.TransitTo(ctx, "rejected", nil)

	m.Cancel(ctx, false)

	m.ForceState(ctx, "shipping")

	hooks.reset()
	if err := m.TransitTo(ctx, NodeEnd, nil); err != nil {
		t.Fatalf("expected clean completion, got %v", err)
	}
	if m.State() != MachineCompleted {
		t.Fatal("expected completed")
	}

	_, ok := mgr.Get("torture-1")
	if ok {
		t.Fatal("completed machine should be removed from manager")
	}
	_, err := store.Load(ctx, "torture-1")
	if err == nil {
		t.Fatal("snapshot should be deleted after completion")
	}

	trace := hooks.getTrace()
	found := map[string]bool{}
	for _, s := range trace {
		found[s] = true
	}
	if !found["exit:shipping"] || !found["shipping>end"] || !found["machine:exit"] {
		t.Fatalf("missing expected hooks in final transit, got %v", trace)
	}
}

// =============================================================================
// === Actor isolation & reentry tests
// =============================================================================

// TestActorCrossCallIsolation verifies that calling Actor B from inside
// Actor A's handler goes through B's mailbox (serialized), NOT bypassing
// it via false reentry detection due to zero-sized ctxKey aliasing.
// Before the fix, new(struct{}) could return the same address for every actor,
// causing ctx.Value(b.ctxKey) to hit a.ctxKey's value → direct call → data race.
func TestActorCrossCallIsolation(t *testing.T) {
	ctx := context.Background()

	var actorB Machine[testMeta]

	b := NewBuilder[testMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) {
		n.Self("call-b", ActionHandlerFunc[testMeta](func(ctx Context[testMeta]) error {
			// Runs inside A's event loop goroutine.
			// Must go through B's mailbox, never bypass it.
			actorB.TransitTo(ctx, "s1", nil)
			return nil
		}))
		n.Transition("s1")
	})
	b.Node("s1", func(n *NodeBuilder[testMeta]) {
		n.Self("call-b", ActionHandlerFunc[testMeta](func(ctx Context[testMeta]) error {
			actorB.TransitTo(ctx, "s2", nil)
			return nil
		}))
		n.Transition("s2")
	})
	b.Node("s2", func(n *NodeBuilder[testMeta]) {
		n.Transition(NodeEnd)
	})
	g, _ := b.Build()

	rawA := New("a", g)
	rawB := New("b", g)
	actorA := NewActor(rawA)
	actorB = NewActor(rawB)
	defer actorA.Close()
	defer actorB.Close()

	// Hammer: some goroutines drive A (whose handler cross-calls B),
	// others drive B directly. With the old bug both paths write to
	// B's inner machine from different goroutines without synchronization.
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			actorA.RunSelf(ctx, "call-b", nil)
		}()
		go func() {
			defer wg.Done()
			actorB.TransitTo(ctx, "s1", nil)
		}()
	}
	wg.Wait()
}

// TestActorSameInstanceReentry verifies that a handler inside an Actor
// can call back into the SAME Actor without deadlock (reentry detection).
func TestActorSameInstanceReentry(t *testing.T) {
	ctx := context.Background()

	var a Machine[testMeta]

	b := NewBuilder[testMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) {
		n.Transition("step1")
	})
	b.Node("step1", func(n *NodeBuilder[testMeta]) {
		// OnEnter runs post-commit: current is already step1.
		// Reentrant call on the same actor must not deadlock.
		n.OnEnter(func(ctx Context[testMeta]) error {
			return a.TransitTo(ctx, "step2", nil)
		})
		n.Transition("step2")
	})
	b.Node("step2", func(n *NodeBuilder[testMeta]) {
		n.Transition(NodeEnd)
	})
	g, _ := b.Build()

	raw := New("test", g)
	a = NewActor(raw)
	defer a.Close()

	if err := a.TransitTo(ctx, "step1", nil); err != nil {
		t.Fatalf("reentrant transit failed: %v", err)
	}
	if a.CurrentNode() != "step2" {
		t.Fatalf("expected step2 after reentry, got %s", a.CurrentNode())
	}
}

func TestActorDoRunsInsideSerialZone(t *testing.T) {
	type ptrMeta struct {
		Count *int
	}

	count := 0
	ctx := context.Background()

	b := NewBuilder[ptrMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[ptrMeta]) {
		n.Self("inc", ActionHandlerFunc[ptrMeta](func(ctx Context[ptrMeta]) error {
			*ctx.Metadata.Count++
			return nil
		}))
		n.Transition("step1")
	})
	b.Node("step1", func(n *NodeBuilder[ptrMeta]) {
		n.Transition(NodeEnd)
	})
	g, _ := b.Build()

	raw := New("test", g, WithMetadata(ptrMeta{Count: &count}))
	a := NewActor(raw)
	defer a.Close()

	err := ActorDo(ctx, a, func(o ActorOwner[ptrMeta]) error {
		if o.CurrentNode() != NodeStart {
			return fmt.Errorf("expected current node %s, got %s", NodeStart, o.CurrentNode())
		}
		if *o.Metadata().Count != 0 {
			return fmt.Errorf("expected initial count 0, got %d", *o.Metadata().Count)
		}
		if err := o.RunSelf("inc", nil); err != nil {
			return err
		}
		if *o.Metadata().Count != 1 {
			return fmt.Errorf("expected live count 1 after self action, got %d", *o.Metadata().Count)
		}
		return o.TransitTo("step1", nil)
	})
	if err != nil {
		t.Fatalf("ActorDo failed: %v", err)
	}
	if a.CurrentNode() != "step1" {
		t.Fatalf("expected step1 after ActorDo, got %s", a.CurrentNode())
	}
	if count != 1 {
		t.Fatalf("expected count 1 after ActorDo, got %d", count)
	}
}

func TestActorDoPersistFlushesDirectMetadataMutation(t *testing.T) {
	type ptrMeta struct {
		Count *int
	}

	cloneMeta := func(m ptrMeta) ptrMeta {
		count := *m.Count
		return ptrMeta{Count: &count}
	}

	ctx := context.Background()
	b := NewBuilder[ptrMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[ptrMeta]) {
		n.Transition(NodeEnd)
	})
	g, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}

	store := newCloningMemoryStore(cloneMeta)
	count := 1
	raw := New("test",
		g,
		WithMetadata(ptrMeta{Count: &count}),
		WithOnPersist(func(ctx context.Context, s Snapshot[ptrMeta]) error {
			return store.Save(ctx, s.MachineID, s)
		}),
	)
	a := NewActor(raw)
	defer a.Close()

	err = ActorDo(ctx, a, func(o ActorOwner[ptrMeta]) error {
		*o.Metadata().Count = 7
		return o.Persist()
	})
	if err != nil {
		t.Fatalf("ActorDo Persist failed: %v", err)
	}

	saved, err := store.Load(ctx, "test")
	if err != nil {
		t.Fatal(err)
	}
	if *saved.Metadata.Count != 7 {
		t.Fatalf("expected persisted count 7, got %d", *saved.Metadata.Count)
	}
	if count != 7 {
		t.Fatalf("expected live count 7, got %d", count)
	}
}

func TestActorDoPersistRequiresConfiguredPersistence(t *testing.T) {
	type ptrMeta struct {
		Count *int
	}

	ctx := context.Background()
	b := NewBuilder[ptrMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[ptrMeta]) {
		n.Transition(NodeEnd)
	})
	g, err := b.Build()
	if err != nil {
		t.Fatal(err)
	}

	count := 1
	a := NewActor(New("test", g, WithMetadata(ptrMeta{Count: &count})))
	defer a.Close()

	err = ActorDo(ctx, a, func(o ActorOwner[ptrMeta]) error {
		*o.Metadata().Count = 3
		return o.Persist()
	})
	if !errors.Is(err, ErrPersistenceDisabled) {
		t.Fatalf("expected ErrPersistenceDisabled, got %v", err)
	}
}

func TestActorDoRejectsBareMachine(t *testing.T) {
	ctx := context.Background()
	b := NewBuilder[testMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) {
		n.Transition(NodeEnd)
	})
	g, _ := b.Build()

	m := New("test", g)
	err := ActorDo(ctx, m, func(o ActorOwner[testMeta]) error {
		return nil
	})
	if !errors.Is(err, ErrActorRequired) {
		t.Fatalf("expected ErrActorRequired, got %v", err)
	}
}

func TestActorDoByKeyUsesManagerActor(t *testing.T) {
	ctx := context.Background()
	b := NewBuilder[testMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) {
		n.Transition("step1")
	})
	b.Node("step1", func(n *NodeBuilder[testMeta]) {
		n.Transition(NodeEnd)
	})
	g, _ := b.Build()

	mgr := NewManager(g, WithActor[testMeta]())
	m, err := mgr.Create(ctx, "order-1")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	err = ActorDoByKey(ctx, mgr, "order-1", func(o ActorOwner[testMeta]) error {
		if o.CurrentNode() != NodeStart {
			return fmt.Errorf("expected current node %s, got %s", NodeStart, o.CurrentNode())
		}
		return o.TransitTo("step1", nil)
	})
	if err != nil {
		t.Fatalf("ActorDoByKey transit failed: %v", err)
	}

	err = ActorDoByKey(ctx, mgr, "order-1", func(o ActorOwner[testMeta]) error {
		if o.CurrentNode() != "step1" {
			return fmt.Errorf("expected current node step1, got %s", o.CurrentNode())
		}
		return nil
	})
	if err != nil {
		t.Fatalf("ActorDoByKey idempotent path failed: %v", err)
	}

	if m.CurrentNode() != "step1" {
		t.Fatalf("expected step1 after ActorDoByKey calls, got %s", m.CurrentNode())
	}
}

func TestActorDoByKeyRejectsBareManagerMachine(t *testing.T) {
	ctx := context.Background()
	b := NewBuilder[testMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) {
		n.Transition(NodeEnd)
	})
	g, _ := b.Build()

	mgr := NewManager(g)
	m, err := mgr.Create(ctx, "order-1")
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()

	err = ActorDoByKey(ctx, mgr, "order-1", func(o ActorOwner[testMeta]) error {
		return nil
	})
	if !errors.Is(err, ErrActorRequired) {
		t.Fatalf("expected ErrActorRequired, got %v", err)
	}
}

// TestActorSnapshotMetadataPointerAliasing demonstrates that when T contains
// pointer fields, Snapshot().Metadata shares those pointers with the Actor's
// internal machine state. This is inherent to Go's shallow-copy semantics with
// generics and is documented as a known limitation: use pure value types for T
// if full Actor concurrency safety is needed.
func TestActorSnapshotMetadataPointerAliasing(t *testing.T) {
	type ptrMeta struct {
		Count *int
	}

	ctx := context.Background()

	b := NewBuilder[ptrMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[ptrMeta]) {
		n.Transition(NodeEnd)
	})
	g, _ := b.Build()

	count := 42
	raw := New("test", g, WithMetadata(ptrMeta{Count: &count}))
	a := NewActor(raw)
	defer a.Close()

	snap := a.Snapshot()

	// Mutating through the snapshot's pointer modifies the shared underlying data.
	*snap.Metadata.Count = 99

	snap2 := a.Snapshot()
	if *snap2.Metadata.Count != 99 {
		t.Fatalf("expected aliased count=99, got %d — pointer aliasing not detected", *snap2.Metadata.Count)
	}

	// Contrast: value-type fields in Snapshot are independent copies.
	_ = ctx
}

// TestActorWithCloneBreaksAliasing verifies that WithClone deep-copies metadata,
// isolating snapshots from subsequent actor mutations.
func TestActorWithCloneBreaksAliasing(t *testing.T) {
	type ptrMeta struct {
		Count *int
	}

	cloneFn := func(m ptrMeta) ptrMeta {
		c := *m.Count
		return ptrMeta{Count: &c}
	}

	b := NewBuilder[ptrMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[ptrMeta]) {
		n.Self("inc", ActionHandlerFunc[ptrMeta](func(ctx Context[ptrMeta]) error {
			*ctx.Metadata.Count += 10
			return nil
		}))
		n.Transition(NodeEnd)
	})
	g, _ := b.Build()

	count := 42
	raw := New("test", g, WithMetadata(ptrMeta{Count: &count}))
	a := NewActor(raw, WithClone(cloneFn))
	defer a.Close()

	snap1 := a.Snapshot()
	if *snap1.Metadata.Count != 42 {
		t.Fatalf("initial snapshot should be 42, got %d", *snap1.Metadata.Count)
	}

	// Mutate via actor — this changes the machine's internal *Count
	ctx := context.Background()
	if err := a.RunSelf(ctx, "inc", nil); err != nil {
		t.Fatal(err)
	}

	// snap1 was cloned before the mutation — should still be 42
	if *snap1.Metadata.Count != 42 {
		t.Fatalf("WithClone should isolate snap1 from actor mutation, got %d want 42", *snap1.Metadata.Count)
	}

	snap2 := a.Snapshot()
	if *snap2.Metadata.Count != 52 {
		t.Fatalf("post-mutation snapshot should be 52, got %d", *snap2.Metadata.Count)
	}
}

// TestActorWithCloneConcurrentReads runs concurrent Snapshot() reads while
// mutations happen, verifying no data race with -race flag.
func TestActorWithCloneConcurrentReads(t *testing.T) {
	type ptrMeta struct {
		Value *int
	}

	cloneFn := func(m ptrMeta) ptrMeta {
		v := *m.Value
		return ptrMeta{Value: &v}
	}

	b := NewBuilder[ptrMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[ptrMeta]) {
		n.Self("inc", ActionHandlerFunc[ptrMeta](func(ctx Context[ptrMeta]) error {
			*ctx.Metadata.Value++
			return nil
		}))
		n.Transition(NodeEnd)
	})
	g, _ := b.Build()

	val := 0
	raw := New("test", g, WithMetadata(ptrMeta{Value: &val}))
	a := NewActor(raw, WithClone(cloneFn))
	defer a.Close()

	ctx := context.Background()
	done := make(chan struct{})

	// Reader goroutine: continuously read snapshots
	go func() {
		defer close(done)
		for i := 0; i < 100; i++ {
			snap := a.Snapshot()
			_ = *snap.Metadata.Value // dereference — would race without clone
		}
	}()

	// Writer: run self-actions that mutate *Value
	for i := 0; i < 100; i++ {
		_ = a.RunSelf(ctx, "inc", nil)
	}

	<-done
}

// TestManagerWithActorCloneRecover verifies that WithClone survives Manager.Recover().
func TestManagerWithActorCloneRecover(t *testing.T) {
	type ptrMeta struct {
		Count *int
	}

	cloneFn := func(m ptrMeta) ptrMeta {
		c := *m.Count
		return ptrMeta{Count: &c}
	}

	b := NewBuilder[ptrMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[ptrMeta]) {
		n.Self("inc", ActionHandlerFunc[ptrMeta](func(ctx Context[ptrMeta]) error {
			*ctx.Metadata.Count += 5
			return nil
		}))
		n.Transition("step1")
	})
	b.Node("step1", func(n *NodeBuilder[ptrMeta]) {
		n.Self("inc", ActionHandlerFunc[ptrMeta](func(ctx Context[ptrMeta]) error {
			*ctx.Metadata.Count += 5
			return nil
		}))
		n.Transition(NodeEnd)
	})
	g, _ := b.Build()

	store := newMemoryStore[ptrMeta]()
	mgr := NewManager(g,
		WithStore[ptrMeta](store),
		WithActor(WithClone(cloneFn)),
	)

	ctx := context.Background()
	count := 10
	m, err := mgr.Create(ctx, "k1", WithMetadata(ptrMeta{Count: &count}))
	if err != nil {
		t.Fatal(err)
	}
	if err := m.TransitTo(ctx, "step1", nil); err != nil {
		t.Fatal(err)
	}
	m.Close()

	// New manager recovers from store — clone should be injected via wrap closure
	mgr2 := NewManager(g,
		WithStore[ptrMeta](store),
		WithActor(WithClone(cloneFn)),
	)
	if err := mgr2.Recover(ctx); err != nil {
		t.Fatal(err)
	}

	recovered, ok := mgr2.Get("k1")
	if !ok {
		t.Fatal("recovered machine not found")
	}
	defer recovered.Close()

	snap1 := recovered.Snapshot()
	if *snap1.Metadata.Count != 10 {
		t.Fatalf("recovered snapshot should be 10, got %d", *snap1.Metadata.Count)
	}

	// Mutate via actor
	if err := recovered.RunSelf(ctx, "inc", nil); err != nil {
		t.Fatal(err)
	}

	// snap1 should be isolated from the mutation
	if *snap1.Metadata.Count != 10 {
		t.Fatalf("Recover+WithClone should isolate snap1, got %d want 10", *snap1.Metadata.Count)
	}

	snap2 := recovered.Snapshot()
	if *snap2.Metadata.Count != 15 {
		t.Fatalf("post-mutation recovered snapshot should be 15, got %d", *snap2.Metadata.Count)
	}
}

// TestActorSnapshotMetadataValueCopy confirms that pure value-type T
// produces independent copies in Actor.Snapshot() — no aliasing.
func TestActorSnapshotMetadataValueCopy(t *testing.T) {
	ctx := context.Background()
	_ = ctx

	b := NewBuilder[testMeta]()
	b.Node(NodeStart, func(n *NodeBuilder[testMeta]) {
		n.Transition(NodeEnd)
	})
	g, _ := b.Build()

	raw := New("test", g, WithMetadata(testMeta{OrderID: "original"}))
	a := NewActor(raw)
	defer a.Close()

	snap := a.Snapshot()
	snap.Metadata.OrderID = "mutated"

	snap2 := a.Snapshot()
	if snap2.Metadata.OrderID != "original" {
		t.Fatalf("value-type T should produce independent copy, got %s", snap2.Metadata.OrderID)
	}
}
