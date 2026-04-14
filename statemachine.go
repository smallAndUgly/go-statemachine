package statemachine

import "context"

// NodeID is the unique identifier for a node in the graph.
type NodeID string

// System-defined start and end nodes.
const (
	NodeStart NodeID = "__start__"
	NodeEnd   NodeID = "__end__"
)

// ActionKind distinguishes transition actions from self-actions.
type ActionKind int

const (
	Transition ActionKind = iota
	SelfAction
)

// MachineState represents the lifecycle state of a machine instance.
type MachineState int

const (
	MachineRunning MachineState = iota
	MachineCompleted
	MachineCancelled
)

// Context is the execution context passed to handlers and hooks.
// It embeds context.Context for cancellation, deadlines, and value propagation.
// T is the user-defined metadata type for compile-time type safety.
type Context[T any] struct {
	context.Context
	MachineID   string
	CurrentNode NodeID
	State       MachineState
	Metadata    T
}

// ActionHandler is the interface for action execution logic.
type ActionHandler[T any] interface {
	Execute(ctx Context[T]) error
}

// ActionHandlerFunc adapts a plain function to the ActionHandler interface.
type ActionHandlerFunc[T any] func(ctx Context[T]) error

func (f ActionHandlerFunc[T]) Execute(ctx Context[T]) error { return f(ctx) }

// Hook is a lifecycle callback triggered on state entry/exit.
type Hook[T any] func(ctx Context[T]) error

// Snapshot is a serializable snapshot of a machine instance for persistence and recovery.
type Snapshot[T any] struct {
	MachineID     string       `json:"machine_id"`
	CurrentNode   NodeID       `json:"current_node"`
	State         MachineState `json:"state"`
	CancelPending bool         `json:"cancel_pending"`
	Metadata      T            `json:"metadata"`
}
