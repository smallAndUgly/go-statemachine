package statemachine

import (
	"context"
	"fmt"
	"sync/atomic"
)

// Option configures a machine at creation time.
type Option[T any] func(*machine[T])

// WithMetadata attaches business metadata to the machine instance.
func WithMetadata[T any](md T) Option[T] {
	return func(m *machine[T]) {
		m.metadata = md
	}
}

// WithOnPersist sets the persistence callback (for standalone usage without Manager).
func WithOnPersist[T any](fn func(context.Context, Snapshot[T]) error) Option[T] {
	return func(m *machine[T]) {
		m.onPersist = fn
	}
}

// machine is the bare Machine[T] implementation, not concurrency-safe.
// Concurrent access panics (same as Go map's hashWriting detection).
// Unexported; created via New() or FromSnapshot().
type machine[T any] struct {
	id            string
	graph         *Graph[T]
	current       NodeID
	state         MachineState
	cancelPending bool
	metadata      T
	onPersist     func(context.Context, Snapshot[T]) error
	writing       atomic.Uint32 // concurrent access detection (same as Go map hashWriting)
}

// newMachine creates a bare machine (internal, returns *machine for same-package use).
func newMachine[T any](id string, g *Graph[T], opts ...Option[T]) *machine[T] {
	m := &machine[T]{
		id:      id,
		graph:   g,
		current: NodeStart,
		state:   MachineRunning,
	}
	for _, opt := range opts {
		opt(m)
	}
	return m
}

// New creates a bare machine instance at NodeStart, returning Machine[T] interface.
// Concurrent access panics (same as Go map).
func New[T any](id string, g *Graph[T], opts ...Option[T]) Machine[T] {
	return newMachine(id, g, opts...)
}

// fromSnapshot restores a bare machine from snapshot (internal).
func fromSnapshot[T any](g *Graph[T], snap Snapshot[T]) *machine[T] {
	return &machine[T]{
		id:            snap.MachineID,
		graph:         g,
		current:       snap.CurrentNode,
		state:         snap.State,
		cancelPending: snap.CancelPending,
		metadata:      snap.Metadata,
	}
}

// FromSnapshot restores a machine from a persisted snapshot, returning Machine[T] interface.
func FromSnapshot[T any](g *Graph[T], snap Snapshot[T]) Machine[T] {
	return fromSnapshot(g, snap)
}

// enterWrite starts a write operation. Panics on concurrent access.
func (m *machine[T]) enterWrite() {
	if !m.writing.CompareAndSwap(0, 1) {
		panic("concurrent access to statemachine.Machine")
	}
}

// exitWrite ends a write operation.
func (m *machine[T]) exitWrite() {
	m.writing.Store(0)
}

// checkRead panics if a write is in progress (concurrent read and write).
func (m *machine[T]) checkRead() {
	if m.writing.Load() != 0 {
		panic("concurrent read and write on statemachine.Machine")
	}
}

func (m *machine[T]) ID() string {
	return m.id // immutable, no check needed
}

func (m *machine[T]) CurrentNode() NodeID {
	m.checkRead()
	return m.current
}

func (m *machine[T]) State() MachineState {
	m.checkRead()
	return m.state
}

func (m *machine[T]) IsCompleted() bool {
	m.checkRead()
	return m.state == MachineCompleted
}

// snapshot returns a serializable snapshot (internal, no read check).
func (m *machine[T]) snapshot() Snapshot[T] {
	return Snapshot[T]{
		MachineID:     m.id,
		CurrentNode:   m.current,
		State:         m.state,
		CancelPending: m.cancelPending,
		Metadata:      m.metadata,
	}
}

// Snapshot returns a serializable snapshot of the current machine state.
func (m *machine[T]) Snapshot() Snapshot[T] {
	m.checkRead()
	return m.snapshot()
}

// buildContext builds an execution Context from current machine state (internal, no read check).
func (m *machine[T]) buildContext(ctx context.Context, event any) Context[T] {
	return Context[T]{
		Context:     ctx,
		MachineID:   m.id,
		CurrentNode: m.current,
		State:       m.state,
		Metadata:    m.metadata,
		Event:       event,
	}
}

// BuildContext builds an execution Context from current machine state.
func (m *machine[T]) BuildContext(ctx context.Context, event any) Context[T] {
	m.checkRead()
	return m.buildContext(ctx, event)
}

// isTerminal returns true if the machine is in a terminal state.
func (m *machine[T]) isTerminal() bool {
	return m.state == MachineCompleted || m.state == MachineCancelled
}

// Close is a no-op for bare machine. Implements Machine[T].
func (m *machine[T]) Close() error {
	return nil
}

// TransitTo drives the machine to transit to the target node.
// Public shell: enterWrite + doTransitTo + exitWrite.
func (m *machine[T]) TransitTo(ctx context.Context, target NodeID, event any, selfActions ...string) error {
	m.enterWrite()
	defer m.exitWrite()
	return m.doTransitTo(ctx, target, event, selfActions...)
}

// doTransitTo is the actual transition logic. No writing check.
// Actor calls this directly (same package access).
func (m *machine[T]) doTransitTo(ctx context.Context, target NodeID, event any, selfActions ...string) error {
	// ── 1. State validation ──
	if m.state != MachineRunning {
		return ErrMachineNotRunning
	}
	if m.cancelPending {
		m.state = MachineCancelled
		m.cancelPending = false
		smCtx := m.buildContext(ctx, event)
		var postErr error
		if m.graph.OnMachineExit() != nil {
			if err := m.graph.OnMachineExit()(smCtx); err != nil {
				postErr = fmt.Errorf("%w: %w", ErrOnMachineExitFailed, err)
			}
		}
		if m.onPersist != nil {
			snap := m.snapshot()
			if err := m.onPersist(ctx, snap); err != nil && postErr == nil {
				postErr = fmt.Errorf("%w: %w", ErrStoreFailure, err)
			}
		}
		if postErr != nil {
			return postErr
		}
		return ErrCancelPending
	}

	// ── 2. Lookup and validate ──
	node := m.graph.node(m.current)
	var trans *TransitionDef[T]
	for i := range node.Transitions {
		if node.Transitions[i].Target == target {
			trans = &node.Transitions[i]
			break
		}
	}
	if trans == nil {
		return ErrNoTransition
	}
	for _, name := range selfActions {
		if _, ok := node.SelfActions[name]; !ok {
			return fmt.Errorf("%w: %s", ErrSelfActionNotFound, name)
		}
	}

	smCtx := m.buildContext(ctx, event)

	// ── 3. Pre-commit execution ──
	for _, name := range selfActions {
		if err := node.SelfActions[name].Execute(smCtx); err != nil {
			return err
		}
	}
	for _, hook := range node.OnExit {
		if err := hook(smCtx); err != nil {
			return err
		}
	}
	for _, h := range trans.Handlers {
		if err := h.Execute(smCtx); err != nil {
			return err
		}
	}

	// ── 4. Commit ──
	m.current = target
	smCtx.CurrentNode = target
	completed := target == NodeEnd
	if completed {
		m.state = MachineCompleted
		smCtx.State = MachineCompleted
	}

	// ── 5. Post-commit execution ──
	var postErr error
	targetNode := m.graph.node(target)
	for _, hook := range targetNode.OnEnter {
		if err := hook(smCtx); err != nil {
			postErr = fmt.Errorf("%w: %w", ErrOnEnterFailed, err)
			break
		}
	}
	if completed && m.graph.OnMachineExit() != nil {
		if err := m.graph.OnMachineExit()(smCtx); err != nil && postErr == nil {
			postErr = fmt.Errorf("%w: %w", ErrOnMachineExitFailed, err)
		}
	}

	// ── 6. Persist ──
	if m.onPersist != nil {
		snap := m.snapshot()
		if err := m.onPersist(ctx, snap); err != nil && postErr == nil {
			postErr = fmt.Errorf("%w: %w", ErrStoreFailure, err)
		}
	}

	return postErr
}

// RunSelf executes the named self-action on the current node.
// Public shell: enterWrite + doRunSelf + exitWrite.
func (m *machine[T]) RunSelf(ctx context.Context, name string, event any) error {
	m.enterWrite()
	defer m.exitWrite()
	return m.doRunSelf(ctx, name, event)
}

// doRunSelf is the actual self-action logic. No writing check.
func (m *machine[T]) doRunSelf(ctx context.Context, name string, event any) error {
	if m.state != MachineRunning {
		return ErrMachineNotRunning
	}
	node := m.graph.node(m.current)
	handler, exists := node.SelfActions[name]
	if !exists {
		return fmt.Errorf("%w: %s", ErrSelfActionNotFound, name)
	}
	smCtx := m.buildContext(ctx, event)
	if err := handler.Execute(smCtx); err != nil {
		return err
	}
	if m.onPersist != nil {
		snap := m.snapshot()
		if err := m.onPersist(ctx, snap); err != nil {
			return fmt.Errorf("%w: %w", ErrStoreFailure, err)
		}
	}
	return nil
}

// Cancel cancels the machine instance.
// Public shell: enterWrite + doCancel + exitWrite.
func (m *machine[T]) Cancel(ctx context.Context, force bool) error {
	m.enterWrite()
	defer m.exitWrite()
	return m.doCancel(ctx, force)
}

// doCancel is the actual cancel logic. No writing check.
func (m *machine[T]) doCancel(ctx context.Context, force bool) error {
	if m.state != MachineRunning {
		return ErrMachineNotRunning
	}

	if !force {
		m.cancelPending = true
		if m.onPersist != nil {
			snap := m.snapshot()
			if err := m.onPersist(ctx, snap); err != nil {
				return fmt.Errorf("%w: %w", ErrStoreFailure, err)
			}
		}
		return nil
	}

	// force=true — immediate cancellation
	m.state = MachineCancelled
	smCtx := m.buildContext(ctx, nil)
	var postErr error
	if m.graph.OnMachineExit() != nil {
		if err := m.graph.OnMachineExit()(smCtx); err != nil {
			postErr = fmt.Errorf("%w: %w", ErrOnMachineExitFailed, err)
		}
	}
	if m.onPersist != nil {
		snap := m.snapshot()
		if err := m.onPersist(ctx, snap); err != nil && postErr == nil {
			postErr = fmt.Errorf("%w: %w", ErrStoreFailure, err)
		}
	}
	return postErr
}

// ForceState overrides the machine to a specific node, bypassing graph rules.
// Public shell: enterWrite + doForceState + exitWrite.
func (m *machine[T]) ForceState(ctx context.Context, targetNode NodeID) error {
	m.enterWrite()
	defer m.exitWrite()
	return m.doForceState(ctx, targetNode)
}

// doForceState is the actual force-state logic. No writing check.
func (m *machine[T]) doForceState(ctx context.Context, targetNode NodeID) error {
	if m.graph.node(targetNode) == nil {
		return ErrNodeNotFound
	}

	m.current = targetNode
	m.cancelPending = false

	if targetNode == NodeEnd {
		m.state = MachineCompleted
	} else {
		m.state = MachineRunning
	}

	if m.onPersist != nil {
		snap := m.snapshot()
		return m.onPersist(ctx, snap)
	}
	return nil
}
