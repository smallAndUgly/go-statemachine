package statemachine

import (
	"context"
	"fmt"
	"sync"
)

// Option configures a Machine at creation time.
type Option[T any] func(*Machine[T])

// WithMetadata attaches business metadata to the machine instance.
func WithMetadata[T any](md T) Option[T] {
	return func(m *Machine[T]) {
		m.metadata = md
	}
}

// Machine is a state machine instance that traverses a Graph.
//
// Concurrency: Split-Phase Locking with Context-Based Ownership.
// mu protects field reads/writes (microsecond-level holds).
// busy serializes entire operation trees (handler execution).
// ctxKey enables reentrant calls within the same execution tree.
// No user code (handlers, hooks) ever executes while mu is held.
type Machine[T any] struct {
	id            string
	graph         *Graph[T]
	current       NodeID
	state         MachineState
	cancelPending bool
	metadata      T
	onPersist     func(context.Context, Snapshot[T]) error
	mu            sync.Mutex
	busy          bool
	ctxKey        *struct{} // per-instance context key for ownership token
}

// New creates a new Machine instance at NodeStart.
func New[T any](id string, g *Graph[T], opts ...Option[T]) *Machine[T] {
	m := &Machine[T]{
		id:      id,
		graph:   g,
		current: NodeStart,
		state:   MachineRunning,
		ctxKey:  new(struct{}),
	}
	for _, opt := range opts {
		opt(m)
	}
	return m
}

// FromSnapshot restores a Machine from a persisted snapshot.
func FromSnapshot[T any](g *Graph[T], snap Snapshot[T]) *Machine[T] {
	return &Machine[T]{
		id:            snap.MachineID,
		graph:         g,
		current:       snap.CurrentNode,
		state:         snap.State,
		cancelPending: snap.CancelPending,
		metadata:      snap.Metadata,
		ctxKey:        new(struct{}),
	}
}

// SetOnPersist registers the persistence callback, injected by Manager.
func (m *Machine[T]) SetOnPersist(fn func(context.Context, Snapshot[T]) error) {
	m.onPersist = fn
}

func (m *Machine[T]) ID() string {
	return m.id
}

func (m *Machine[T]) CurrentNode() NodeID {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.current
}

func (m *Machine[T]) State() MachineState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state
}

func (m *Machine[T]) IsCompleted() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.state == MachineCompleted
}

// snapshot is the internal unlocked version; callers must hold m.mu.
func (m *Machine[T]) snapshot() Snapshot[T] {
	return Snapshot[T]{
		MachineID:     m.id,
		CurrentNode:   m.current,
		State:         m.state,
		CancelPending: m.cancelPending,
		Metadata:      m.metadata,
	}
}

// Snapshot returns a serializable snapshot of the current machine state.
func (m *Machine[T]) Snapshot() Snapshot[T] {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.snapshot()
}

// buildContext is the internal unlocked version; callers must hold m.mu.
func (m *Machine[T]) buildContext(ctx context.Context, event any) Context[T] {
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
func (m *Machine[T]) BuildContext(ctx context.Context, event any) Context[T] {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.buildContext(ctx, event)
}

// acquireBusy attempts to acquire execution ownership. Caller must hold mu.
// Same call-chain (reentrant via context token): allowed, non-root.
// External concurrent caller when busy: rejected.
// First acquisition: sets busy=true, enriches ctx with ownership token.
func (m *Machine[T]) acquireBusy(ctx context.Context) (context.Context, bool, bool) {
	if ctx.Value(m.ctxKey) != nil {
		return ctx, false, true // reentrant
	}
	if m.busy {
		return ctx, false, false // rejected
	}
	m.busy = true
	return context.WithValue(ctx, m.ctxKey, struct{}{}), true, true
}

// releaseBusy releases execution ownership. Caller must hold mu.
func (m *Machine[T]) releaseBusy() {
	m.busy = false
}

// TransitTo drives the machine to transit to the target node.
// event is per-call transient data available to all handlers and hooks via ctx.Event; pass nil if unused.
//
// Split-phase execution: mu is only held during field access, never during handler/hook execution.
// The busy flag serializes operations; context-based ownership allows reentrant calls.
func (m *Machine[T]) TransitTo(ctx context.Context, target NodeID, event any, selfActions ...string) error {
	// ── Phase 1: Acquire & Validate (mu locked) ──────────────────────────
	m.mu.Lock()

	enrichedCtx, isRoot, ok := m.acquireBusy(ctx)
	if !ok {
		m.mu.Unlock()
		return ErrMachineBusy
	}

	if m.state != MachineRunning {
		if isRoot {
			m.releaseBusy()
		}
		m.mu.Unlock()
		return ErrMachineNotRunning
	}

	if m.cancelPending {
		m.state = MachineCancelled
		m.cancelPending = false
		smCtx := m.buildContext(enrichedCtx, event)
		m.mu.Unlock()

		var postErr error
		if m.graph.OnMachineExit() != nil {
			if err := m.graph.OnMachineExit()(smCtx); err != nil {
				postErr = fmt.Errorf("%w: %w", ErrOnMachineExitFailed, err)
			}
		}
		m.mu.Lock()
		snap := m.snapshot()
		if isRoot {
			m.releaseBusy()
		}
		m.mu.Unlock()
		if m.onPersist != nil {
			if err := m.onPersist(ctx, snap); err != nil && postErr == nil {
				postErr = fmt.Errorf("%w: %w", ErrStoreFailure, err)
			}
		}
		if postErr != nil {
			return postErr
		}
		return ErrCancelPending
	}

	node := m.graph.node(m.current)

	var trans *TransitionDef[T]
	for i := range node.Transitions {
		if node.Transitions[i].Target == target {
			trans = &node.Transitions[i]
			break
		}
	}
	if trans == nil {
		if isRoot {
			m.releaseBusy()
		}
		m.mu.Unlock()
		return ErrNoTransition
	}

	for _, name := range selfActions {
		if _, exists := node.SelfActions[name]; !exists {
			if isRoot {
				m.releaseBusy()
			}
			m.mu.Unlock()
			return fmt.Errorf("%w: %s", ErrSelfActionNotFound, name)
		}
	}

	smCtx := m.buildContext(enrichedCtx, event)
	m.mu.Unlock()

	// ── Phase 2: Pre-commit Execution (UNLOCKED) ────────────────────────
	for _, name := range selfActions {
		if err := node.SelfActions[name].Execute(smCtx); err != nil {
			if isRoot {
				m.mu.Lock()
				m.releaseBusy()
				m.mu.Unlock()
			}
			return err
		}
	}

	for _, hook := range node.OnExit {
		if err := hook(smCtx); err != nil {
			if isRoot {
				m.mu.Lock()
				m.releaseBusy()
				m.mu.Unlock()
			}
			return err
		}
	}

	for _, h := range trans.Handlers {
		if err := h.Execute(smCtx); err != nil {
			if isRoot {
				m.mu.Lock()
				m.releaseBusy()
				m.mu.Unlock()
			}
			return err
		}
	}

	// ── Phase 3: Commit (mu locked) ─────────────────────────────────────
	m.mu.Lock()
	m.current = target
	smCtx.CurrentNode = target
	completed := target == NodeEnd
	if completed {
		m.state = MachineCompleted
		smCtx.State = MachineCompleted
	}
	m.mu.Unlock()

	// ── Phase 4: Post-commit Execution (UNLOCKED) ───────────────────────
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

	// ── Phase 5: Finalize ───────────────────────────────────────────────
	m.mu.Lock()
	snap := m.snapshot()
	if isRoot {
		m.releaseBusy()
	}
	m.mu.Unlock()

	if m.onPersist != nil {
		if err := m.onPersist(ctx, snap); err != nil && postErr == nil {
			postErr = fmt.Errorf("%w: %w", ErrStoreFailure, err)
		}
	}

	return postErr
}

// RunSelf executes the named self-action on the current node.
// event is per-call transient data available to the handler via ctx.Event; pass nil if unused.
func (m *Machine[T]) RunSelf(ctx context.Context, name string, event any) error {
	// ── Phase 1: Acquire & Validate (mu locked) ──────────────────────────
	m.mu.Lock()

	enrichedCtx, isRoot, ok := m.acquireBusy(ctx)
	if !ok {
		m.mu.Unlock()
		return ErrMachineBusy
	}

	if m.state != MachineRunning {
		if isRoot {
			m.releaseBusy()
		}
		m.mu.Unlock()
		return ErrMachineNotRunning
	}

	node := m.graph.node(m.current)
	handler, exists := node.SelfActions[name]
	if !exists {
		if isRoot {
			m.releaseBusy()
		}
		m.mu.Unlock()
		return fmt.Errorf("%w: %s", ErrSelfActionNotFound, name)
	}

	smCtx := m.buildContext(enrichedCtx, event)
	m.mu.Unlock()

	// ── Phase 2: Execute (UNLOCKED) ─────────────────────────────────────
	err := handler.Execute(smCtx)

	// ── Phase 3: Release ────────────────────────────────────────────────
	if isRoot {
		m.mu.Lock()
		m.releaseBusy()
		m.mu.Unlock()
	}

	return err
}

// Cancel cancels the machine instance.
// force=true when idle: immediate cancellation with OnMachineExit.
// force=true when busy: degrades to cancelPending (takes effect after in-flight operation).
// force=false: sets cancelPending, takes effect on next TransitTo.
func (m *Machine[T]) Cancel(ctx context.Context, force bool) error {
	m.mu.Lock()

	if m.state != MachineRunning {
		m.mu.Unlock()
		return ErrMachineNotRunning
	}

	if !force {
		m.cancelPending = true
		snap := m.snapshot()
		m.mu.Unlock()
		if m.onPersist != nil {
			if err := m.onPersist(ctx, snap); err != nil {
				return fmt.Errorf("%w: %w", ErrStoreFailure, err)
			}
		}
		return nil
	}

	// force=true, but an operation is in flight — degrade to cancelPending
	if m.busy {
		m.cancelPending = true
		snap := m.snapshot()
		m.mu.Unlock()
		if m.onPersist != nil {
			if err := m.onPersist(ctx, snap); err != nil {
				return fmt.Errorf("%w: %w", ErrStoreFailure, err)
			}
		}
		return nil
	}

	// force=true, idle — immediate cancellation
	m.state = MachineCancelled
	smCtx := m.buildContext(ctx, nil)
	m.mu.Unlock()

	var postErr error
	if m.graph.OnMachineExit() != nil {
		if err := m.graph.OnMachineExit()(smCtx); err != nil {
			postErr = fmt.Errorf("%w: %w", ErrOnMachineExitFailed, err)
		}
	}

	m.mu.Lock()
	snap := m.snapshot()
	m.mu.Unlock()

	if m.onPersist != nil {
		if err := m.onPersist(ctx, snap); err != nil && postErr == nil {
			postErr = fmt.Errorf("%w: %w", ErrStoreFailure, err)
		}
	}
	return postErr
}

// ForceState overrides the machine to a specific node, bypassing graph rules.
func (m *Machine[T]) ForceState(ctx context.Context, targetNode NodeID) error {
	m.mu.Lock()

	if m.busy {
		m.mu.Unlock()
		return ErrMachineBusy
	}

	if m.graph.node(targetNode) == nil {
		m.mu.Unlock()
		return ErrNodeNotFound
	}

	m.current = targetNode
	m.cancelPending = false

	if targetNode == NodeEnd {
		m.state = MachineCompleted
	} else {
		m.state = MachineRunning
	}

	snap := m.snapshot()
	m.mu.Unlock()

	if m.onPersist != nil {
		return m.onPersist(ctx, snap)
	}
	return nil
}
