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
func (m *Machine[T]) BuildContext(ctx context.Context) Context[T] {
	return Context[T]{
		Context:     ctx,
		MachineID:   m.id,
		CurrentNode: m.current,
		State:       m.state,
		Metadata:    m.metadata,
	}
}

// TransitTo drives the machine to transit to the target node.
func (m *Machine[T]) TransitTo(ctx context.Context, target NodeID, selfActions ...int) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.state != MachineRunning {
		return ErrMachineNotRunning
	}

	if m.cancelPending {
		m.state = MachineCancelled
		smCtx := m.BuildContext(ctx)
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

	var transAction *ActionDef[T]
	for i := range node.Actions {
		if node.Actions[i].Kind == Transition && node.Actions[i].Target == target {
			transAction = &node.Actions[i]
			break
		}
	}
	if transAction == nil {
		return ErrNoTransition
	}

	smCtx := m.BuildContext(ctx)

	for _, idx := range selfActions {
		if idx < 0 || idx >= len(node.Actions) {
			return ErrInvalidActionIndex
		}
		if node.Actions[idx].Kind != SelfAction {
			return ErrNotSelfAction
		}
		if err := node.Actions[idx].Handler.Execute(smCtx); err != nil {
			return err
		}
	}

	for _, hook := range node.OnExit {
		if err := hook(smCtx); err != nil {
			return err
		}
	}

	if err := transAction.Handler.Execute(smCtx); err != nil {
		return err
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

// RunSelf executes the SelfAction at the given index on the current node.
func (m *Machine[T]) RunSelf(ctx context.Context, actionIndex int) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.state != MachineRunning {
		return ErrMachineNotRunning
	}

	node := m.graph.node(m.current)
	if actionIndex < 0 || actionIndex >= len(node.Actions) {
		return ErrInvalidActionIndex
	}
	if node.Actions[actionIndex].Kind != SelfAction {
		return ErrNotSelfAction
	}

	smCtx := m.BuildContext(ctx)
	return node.Actions[actionIndex].Handler.Execute(smCtx)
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
		smCtx := m.BuildContext(ctx)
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
