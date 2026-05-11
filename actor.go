package statemachine

import (
	"context"
	"fmt"
	"sync/atomic"
)

// ActorOption configures an actor at creation time.
type ActorOption[T any] func(*actor[T])

// ActorOwner is the live per-machine view exposed inside ActorDo.
// It is only valid for the duration of the callback.
type ActorOwner[T any] interface {
	ID() string
	CurrentNode() NodeID
	State() MachineState
	Metadata() T
	TransitTo(target NodeID, event any, selfActions ...string) error
	RunSelf(name string, event any) error
	Persist() error
}

type actorOwner[T any] struct {
	ctx   context.Context
	inner *machine[T]
}

func (o actorOwner[T]) ID() string {
	return o.inner.id
}

func (o actorOwner[T]) CurrentNode() NodeID {
	return o.inner.current
}

func (o actorOwner[T]) State() MachineState {
	return o.inner.state
}

func (o actorOwner[T]) Metadata() T {
	return o.inner.metadata
}

func (o actorOwner[T]) TransitTo(target NodeID, event any, selfActions ...string) error {
	return o.inner.doTransitTo(o.ctx, target, event, selfActions...)
}

func (o actorOwner[T]) RunSelf(name string, event any) error {
	return o.inner.doRunSelf(o.ctx, name, event)
}

func (o actorOwner[T]) Persist() error {
	if o.inner.onPersist == nil {
		return ErrPersistenceDisabled
	}
	snap := o.inner.snapshot()
	if err := o.inner.onPersist(o.ctx, snap); err != nil {
		return fmt.Errorf("%w: %w", ErrStoreFailure, err)
	}
	return nil
}

// ActorDo enters the target machine's actor serial zone and runs fn there.
// It fails directly with ErrActorRequired when m is not actor-backed.
func ActorDo[T any](ctx context.Context, m Machine[T], fn func(ActorOwner[T]) error) error {
	a, ok := m.(*actor[T])
	if !ok {
		return ErrActorRequired
	}

	return a.send(ctx, func(ctx context.Context) error {
		return fn(actorOwner[T]{ctx: ctx, inner: a.inner})
	})
}

// ActorDoByKey looks up a machine in the manager and runs fn inside its actor serial zone.
// It fails directly with ErrMachineNotFound or ErrActorRequired.
func ActorDoByKey[T any](ctx context.Context, mgr *Manager[T], key string, fn func(ActorOwner[T]) error) error {
	m, ok := mgr.Get(key)
	if !ok {
		return ErrMachineNotFound
	}
	return ActorDo(ctx, m, fn)
}

// WithClone sets the deep-copy function for metadata snapshots.
// Required when T contains pointer types and external goroutines read Snapshot().
// Without this, Snapshot().Metadata shares mutable memory with the actor goroutine.
func WithClone[T any](fn func(T) T) ActorOption[T] {
	return func(a *actor[T]) {
		a.clone = fn
	}
}

// op is a serialized operation sent to the actor's event loop.
type op struct {
	fn   func()
	done chan struct{}
}

// actor is the concurrency-safe Machine[T] implementation.
// All mutations are serialized through a goroutine + unbuffered channel.
// Reads are lock-free via atomic snapshot.
// Unexported; created via NewActor().
type actor[T any] struct {
	inner    *machine[T]
	ops      chan op       // mutation mailbox (unbuffered)
	quit     chan struct{} // Close() signal
	done     chan struct{} // event loop exit signal
	ctxKey   *byte         // non-zero-sized → guaranteed unique address per actor instance
	closed   atomic.Int32  // 0=running 1=closed
	snapshot atomic.Value  // stores Snapshot[T], updated after each op
	clone    func(T) T     // deep-copy for metadata; nil = shallow copy
}

// newActor wraps a bare machine in an actor (internal, for Manager use).
func newActor[T any](m *machine[T], opts ...ActorOption[T]) *actor[T] {
	a := &actor[T]{
		inner:  m,
		ops:    make(chan op),
		quit:   make(chan struct{}),
		done:   make(chan struct{}),
		ctxKey: new(byte),
	}
	for _, opt := range opts {
		opt(a)
	}
	a.snapshot.Store(a.cloneSnapshot(m.snapshot()))
	go a.loop()
	return a
}

// NewActor wraps a bare Machine in a concurrency-safe Actor.
// Starts the event loop goroutine. Stores initial snapshot for immediate read availability.
// m must be a bare instance returned by New() or FromSnapshot().
func NewActor[T any](m Machine[T], opts ...ActorOption[T]) Machine[T] {
	return newActor(m.(*machine[T]), opts...)
}

// cloneSnapshot returns a snapshot with deep-copied metadata if clone is set.
func (a *actor[T]) cloneSnapshot(s Snapshot[T]) Snapshot[T] {
	if a.clone != nil {
		s.Metadata = a.clone(s.Metadata)
	}
	return s
}

// loop is the actor's event loop. Processes ops sequentially.
func (a *actor[T]) loop() {
	defer close(a.done)
	for {
		select {
		case o := <-a.ops:
			o.fn()
			close(o.done)
			if a.inner.isTerminal() {
				a.closed.Store(1)
				return
			}
		case <-a.quit:
			a.closed.Store(1)
			return
		}
	}
}

// send serializes a mutation through the event loop.
// Handles reentry (same execution chain) and closed state.
func (a *actor[T]) send(ctx context.Context, fn func(context.Context) error) error {
	// Reentry: same execution chain → direct call, skip channel and writing detection
	if ctx.Value(a.ctxKey) != nil {
		return fn(ctx)
	}

	// Closed: all mutations return ErrMachineNotRunning
	if a.closed.Load() == 1 {
		return ErrMachineNotRunning
	}

	// Inject ownership token and serialize through channel
	enrichedCtx := context.WithValue(ctx, a.ctxKey, struct{}{})
	errCh := make(chan error, 1)
	d := make(chan struct{})

	select {
	case a.ops <- op{
		fn: func() {
			err := fn(enrichedCtx)
			a.snapshot.Store(a.cloneSnapshot(a.inner.snapshot()))
			errCh <- err
		},
		done: d,
	}:
		select {
		case err := <-errCh:
			return err
		case <-ctx.Done():
			return ctx.Err()
		}
	case <-ctx.Done():
		return ctx.Err()
	case <-a.done:
		return ErrMachineNotRunning
	}
}

func (a *actor[T]) ID() string {
	return a.inner.id // immutable
}

func (a *actor[T]) CurrentNode() NodeID {
	return a.snapshot.Load().(Snapshot[T]).CurrentNode
}

func (a *actor[T]) State() MachineState {
	return a.snapshot.Load().(Snapshot[T]).State
}

func (a *actor[T]) IsCompleted() bool {
	return a.snapshot.Load().(Snapshot[T]).State == MachineCompleted
}

func (a *actor[T]) Snapshot() Snapshot[T] {
	return a.snapshot.Load().(Snapshot[T])
}

func (a *actor[T]) BuildContext(ctx context.Context, event any) Context[T] {
	snap := a.snapshot.Load().(Snapshot[T])
	return Context[T]{
		Context:     ctx,
		MachineID:   snap.MachineID,
		CurrentNode: snap.CurrentNode,
		State:       snap.State,
		Metadata:    snap.Metadata,
		Event:       event,
	}
}

func (a *actor[T]) TransitTo(ctx context.Context, target NodeID, event any, selfActions ...string) error {
	return a.send(ctx, func(ctx context.Context) error {
		return a.inner.doTransitTo(ctx, target, event, selfActions...)
	})
}

func (a *actor[T]) RunSelf(ctx context.Context, name string, event any) error {
	return a.send(ctx, func(ctx context.Context) error {
		return a.inner.doRunSelf(ctx, name, event)
	})
}

func (a *actor[T]) Cancel(ctx context.Context, force bool) error {
	return a.send(ctx, func(ctx context.Context) error {
		return a.inner.doCancel(ctx, force)
	})
}

func (a *actor[T]) ForceState(ctx context.Context, targetNode NodeID) error {
	return a.send(ctx, func(ctx context.Context) error {
		return a.inner.doForceState(ctx, targetNode)
	})
}

// Close stops the event loop and waits for it to exit.
// After Close, all mutations return ErrMachineNotRunning.
// Reads return the last known state from the atomic snapshot.
func (a *actor[T]) Close() error {
	if !a.closed.CompareAndSwap(0, 1) {
		return nil // already closed
	}
	close(a.quit)
	<-a.done
	return nil
}
