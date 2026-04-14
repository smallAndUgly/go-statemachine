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
type Machine[T any] struct {
	id            string
	graph         *Graph[T]
	current       NodeID
	state         MachineState
	cancelPending bool
	metadata      T
	onPersist     func(context.Context, Snapshot[T]) error
	mu            sync.Mutex
}

// New creates a new Machine instance at NodeStart.
func New[T any](id string, g *Graph[T], opts ...Option[T]) *Machine[T] {
	m := &Machine[T]{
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

// FromSnapshot restores a Machine from a persisted snapshot.
func FromSnapshot[T any](g *Graph[T], snap Snapshot[T]) *Machine[T] {
	return &Machine[T]{
		id:            snap.MachineID,
		graph:         g,
		current:       snap.CurrentNode,
		state:         snap.State,
		cancelPending: snap.CancelPending,
		metadata:      snap.Metadata,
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

// Snapshot returns a serializable snapshot of the current machine state.
func (m *Machine[T]) Snapshot() Snapshot[T] {
	return Snapshot[T]{
		MachineID:     m.id,
		CurrentNode:   m.current,
		State:         m.state,
		CancelPending: m.cancelPending,
		Metadata:      m.metadata,
	}
}

// BuildContext builds an execution Context from current machine state.
func (m *Machine[T]) BuildContext(ctx context.Context, event any) Context[T] {
	return Context[T]{
		Context:     ctx,
		MachineID:   m.id,
		CurrentNode: m.current,
		State:       m.state,
		Metadata:    m.metadata,
		Event:       event,
	}
}

// TransitTo drives the machine to transit to the target node.
// event is per-call transient data available to all handlers and hooks via ctx.Event; pass nil if unused.
func (m *Machine[T]) TransitTo(ctx context.Context, target NodeID, event any, selfActions ...string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.state != MachineRunning {
		return ErrMachineNotRunning
	}

	if m.cancelPending {
		m.state = MachineCancelled
		smCtx := m.BuildContext(ctx, event)
		var postErr error
		if m.graph.OnMachineExit() != nil {
			if err := m.graph.OnMachineExit()(smCtx); err != nil {
				postErr = fmt.Errorf("%w: %w", ErrOnMachineExitFailed, err)
			}
		}
		if m.onPersist != nil {
			if err := m.onPersist(ctx, m.Snapshot()); err != nil && postErr == nil {
				postErr = fmt.Errorf("%w: %w", ErrStoreFailure, err)
			}
		}
		if postErr != nil {
			return postErr
		}
		return ErrCancelPending
	}

	node := m.graph.node(m.current)

	// Find transition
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

	smCtx := m.BuildContext(ctx, event)

	// Execute named self-actions
	for _, name := range selfActions {
		handler, ok := node.SelfActions[name]
		if !ok {
			return fmt.Errorf("%w: %s", ErrSelfActionNotFound, name)
		}
		if err := handler.Execute(smCtx); err != nil {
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

	// ━━━ Commit point ━━━
	m.current = target
	smCtx.CurrentNode = target

	var postErr error

	targetNode := m.graph.node(target)
	for _, hook := range targetNode.OnEnter {
		if err := hook(smCtx); err != nil {
			postErr = fmt.Errorf("%w: %w", ErrOnEnterFailed, err)
			break
		}
	}

	if target == NodeEnd {
		m.state = MachineCompleted
		smCtx.State = MachineCompleted
		if m.graph.OnMachineExit() != nil {
			if err := m.graph.OnMachineExit()(smCtx); err != nil && postErr == nil {
				postErr = fmt.Errorf("%w: %w", ErrOnMachineExitFailed, err)
			}
		}
	}

	if m.onPersist != nil {
		if err := m.onPersist(ctx, m.Snapshot()); err != nil && postErr == nil {
			postErr = fmt.Errorf("%w: %w", ErrStoreFailure, err)
		}
	}

	return postErr
}

// RunSelf executes the named self-action on the current node.
// event is per-call transient data available to the handler via ctx.Event; pass nil if unused.
func (m *Machine[T]) RunSelf(ctx context.Context, name string, event any) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.state != MachineRunning {
		return ErrMachineNotRunning
	}

	node := m.graph.node(m.current)
	handler, ok := node.SelfActions[name]
	if !ok {
		return fmt.Errorf("%w: %s", ErrSelfActionNotFound, name)
	}

	smCtx := m.BuildContext(ctx, event)
	return handler.Execute(smCtx)
}

// Cancel cancels the machine instance.
func (m *Machine[T]) Cancel(ctx context.Context, force bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.state != MachineRunning {
		return ErrMachineNotRunning
	}

	if force {
		m.state = MachineCancelled
		smCtx := m.BuildContext(ctx, nil)
		var postErr error
		if m.graph.OnMachineExit() != nil {
			if err := m.graph.OnMachineExit()(smCtx); err != nil {
				postErr = fmt.Errorf("%w: %w", ErrOnMachineExitFailed, err)
			}
		}
		if m.onPersist != nil {
			if err := m.onPersist(ctx, m.Snapshot()); err != nil && postErr == nil {
				postErr = fmt.Errorf("%w: %w", ErrStoreFailure, err)
			}
		}
		return postErr
	}

	m.cancelPending = true
	if m.onPersist != nil {
		if err := m.onPersist(ctx, m.Snapshot()); err != nil {
			return fmt.Errorf("%w: %w", ErrStoreFailure, err)
		}
	}
	return nil
}

// ForceState overrides the machine to a specific node, bypassing graph rules.
func (m *Machine[T]) ForceState(ctx context.Context, targetNode NodeID) error {
	m.mu.Lock()
	defer m.mu.Unlock()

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
		return m.onPersist(ctx, m.Snapshot())
	}
	return nil
}
