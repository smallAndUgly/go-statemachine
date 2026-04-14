package statemachine

// ActionDef defines a single action on a node.
type ActionDef[T any] struct {
	Kind    ActionKind
	Target  NodeID // only meaningful for Transition
	Handler ActionHandler[T]
}

// NodeDef is the fully-expanded definition of a node after Build().
type NodeDef[T any] struct {
	ID      NodeID
	Actions []ActionDef[T] // ordered: Group SelfActions → Node SelfActions → Node Transitions
	OnEnter []Hook[T]      // [Group.OnEnter, Node.OnEnter]
	OnExit  []Hook[T]      // [Node.OnExit, Group.OnExit]
}

// GroupDef is the build-time definition of a node group.
// After Build(), groups are expanded into their member NodeDefs.
type GroupDef[T any] struct {
	Name        string
	OnEnter     Hook[T]
	OnExit      Hook[T]
	SelfActions []ActionHandler[T]
}
