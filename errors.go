package statemachine

import "errors"

var (
	ErrGraphInvalid         = errors.New("statemachine: graph validation failed")
	ErrNodeInMultipleGroups = errors.New("statemachine: node belongs to multiple groups")
	ErrMachineNotRunning    = errors.New("statemachine: machine is not running")
	ErrNoTransition         = errors.New("statemachine: no transition to target state from current node")
	ErrInvalidActionIndex   = errors.New("statemachine: invalid action index")
	ErrNotSelfAction        = errors.New("statemachine: action at index is not a self-action")
	ErrCancelPending        = errors.New("statemachine: cancel is pending, waiting for completion")
	ErrOnEnterFailed        = errors.New("statemachine: OnEnter hook failed after commit")
	ErrOnMachineExitFailed  = errors.New("statemachine: OnMachineExit hook failed after commit")
	ErrStoreFailure         = errors.New("statemachine: store operation failed")
	ErrNodeNotFound         = errors.New("statemachine: node not found in graph")
	ErrMachineExists        = errors.New("statemachine: machine with this id already exists")
	ErrMachineNotFound      = errors.New("statemachine: machine not found")
)
