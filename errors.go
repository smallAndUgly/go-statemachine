package statemachine

import "errors"

var (
	ErrGraphInvalid         = errors.New("statemachine: graph validation failed")
	ErrNodeInMultipleGroups = errors.New("statemachine: node belongs to multiple groups")
	ErrSelfActionConflict   = errors.New("statemachine: self-action name conflict between group and node")
	ErrActorRequired        = errors.New("statemachine: actor plugin is required")
	ErrMachineNotRunning    = errors.New("statemachine: machine is not running")
	ErrNoTransition         = errors.New("statemachine: no transition to target state from current node")
	ErrSelfActionNotFound   = errors.New("statemachine: self-action not found by name")
	ErrCancelPending        = errors.New("statemachine: cancel is pending, waiting for completion")
	ErrOnEnterFailed        = errors.New("statemachine: OnEnter hook failed after commit")
	ErrOnMachineExitFailed  = errors.New("statemachine: OnMachineExit hook failed after commit")
	ErrPersistenceDisabled  = errors.New("statemachine: persistence is not enabled")
	ErrStoreFailure         = errors.New("statemachine: store operation failed")
	ErrNodeNotFound         = errors.New("statemachine: node not found in graph")
	ErrMachineExists        = errors.New("statemachine: machine with this id already exists")
	ErrMachineNotFound      = errors.New("statemachine: machine not found")
)
