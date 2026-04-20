package statemachine

import (
	"context"
	"sync"
)

// ManagerOption configures a Manager.
type ManagerOption[T any] func(*Manager[T])

// WithStore enables persistence with the given Store backend.
func WithStore[T any](s Store[T]) ManagerOption[T] {
	return func(mgr *Manager[T]) {
		mgr.store = s
	}
}

// WithActor enables Actor mode. All machines created by the Manager are
// automatically wrapped in an Actor for concurrency-safe access.
// ActorOption values (e.g. WithClone) are forwarded to every actor instance,
// including those restored by Recover().
func WithActor[T any](opts ...ActorOption[T]) ManagerOption[T] {
	return func(mgr *Manager[T]) {
		mgr.wrap = func(m *machine[T]) Machine[T] {
			return newActor(m, opts...)
		}
	}
}

// Manager manages multiple Machine instances by key, with optional persistence.
type Manager[T any] struct {
	graph    *Graph[T]
	machines map[string]Machine[T]
	store    Store[T]
	wrap     func(*machine[T]) Machine[T] // factory: bare returns *machine, Actor returns *actor
	mu       sync.RWMutex
}

// NewManager creates a Manager bound to the given Graph.
func NewManager[T any](g *Graph[T], opts ...ManagerOption[T]) *Manager[T] {
	mgr := &Manager[T]{
		graph:    g,
		machines: make(map[string]Machine[T]),
		wrap:     func(m *machine[T]) Machine[T] { return m }, // default: bare mode
	}
	for _, opt := range opts {
		opt(mgr)
	}
	return mgr
}

// persistCallback builds the onPersist closure for a machine with the given key.
func (mgr *Manager[T]) persistCallback(key string) func(context.Context, Snapshot[T]) error {
	return func(ctx context.Context, s Snapshot[T]) error {
		if s.State == MachineCompleted || s.State == MachineCancelled {
			// Delete persistent state first; rollback if it fails
			if mgr.store != nil {
				if err := mgr.store.Delete(ctx, key); err != nil {
					return err
				}
			}
			// Only delete from memory after persistence succeeds
			mgr.mu.Lock()
			delete(mgr.machines, key)
			mgr.mu.Unlock()
			return nil
		}
		if mgr.store != nil {
			return mgr.store.Save(ctx, key, s)
		}
		return nil
	}
}

// Create creates a new Machine instance with the given key.
func (mgr *Manager[T]) Create(ctx context.Context, key string, opts ...Option[T]) (Machine[T], error) {
	mgr.mu.Lock()
	defer mgr.mu.Unlock()

	if _, exists := mgr.machines[key]; exists {
		return nil, ErrMachineExists
	}

	m := newMachine(key, mgr.graph, opts...)

	if hook := mgr.graph.OnMachineEnter(); hook != nil {
		if err := hook(m.buildContext(ctx, nil)); err != nil {
			return nil, err
		}
	}

	startNode := mgr.graph.node(NodeStart)
	for _, hook := range startNode.OnEnter {
		if err := hook(m.buildContext(ctx, nil)); err != nil {
			return nil, err
		}
	}

	m.onPersist = mgr.persistCallback(key)

	if mgr.store != nil {
		if err := mgr.store.Save(ctx, key, m.snapshot()); err != nil {
			return nil, err
		}
	}

	wrapped := mgr.wrap(m)
	mgr.machines[key] = wrapped
	return wrapped, nil
}

// Get retrieves a Machine by key.
func (mgr *Manager[T]) Get(key string) (Machine[T], bool) {
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()
	m, exists := mgr.machines[key]
	return m, exists
}

// Cancel cancels the Machine identified by key.
func (mgr *Manager[T]) Cancel(ctx context.Context, key string, force bool) error {
	mgr.mu.RLock()
	m, exists := mgr.machines[key]
	mgr.mu.RUnlock()

	if !exists {
		return ErrMachineNotFound
	}
	return m.Cancel(ctx, force)
}

// ForceState forces the Machine to a specific node, bypassing graph rules.
func (mgr *Manager[T]) ForceState(ctx context.Context, key string, targetNode NodeID) error {
	mgr.mu.RLock()
	m, exists := mgr.machines[key]
	mgr.mu.RUnlock()

	if !exists {
		return ErrMachineNotFound
	}
	return m.ForceState(ctx, targetNode)
}

// Recover restores all incomplete Machine instances from the Store.
func (mgr *Manager[T]) Recover(ctx context.Context) error {
	if mgr.store == nil {
		return nil
	}

	mgr.mu.Lock()
	defer mgr.mu.Unlock()

	snapshots, err := mgr.store.ListAll(ctx)
	if err != nil {
		return err
	}

	for key, snap := range snapshots {
		if _, exists := mgr.machines[key]; exists {
			continue
		}
		if mgr.graph.node(snap.CurrentNode) == nil {
			continue
		}
		m := fromSnapshot(mgr.graph, snap)
		m.onPersist = mgr.persistCallback(key)
		mgr.machines[key] = mgr.wrap(m)
	}

	return nil
}

// Range iterates over all active Machine instances.
// fn returns false to stop early.
// The machines map is snapshotted under a read lock before iteration,
// so fn is free to call any Manager or Machine methods without risk of deadlock.
func (mgr *Manager[T]) Range(fn func(key string, m Machine[T]) bool) {
	mgr.mu.RLock()
	keys := make([]string, 0, len(mgr.machines))
	machines := make([]Machine[T], 0, len(mgr.machines))
	for k, v := range mgr.machines {
		keys = append(keys, k)
		machines = append(machines, v)
	}
	mgr.mu.RUnlock()

	for i, k := range keys {
		if !fn(k, machines[i]) {
			return
		}
	}
}
