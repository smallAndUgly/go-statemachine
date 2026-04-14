package statemachine

// TransitionDef defines a single transition (edge) from a node.
type TransitionDef[T any] struct {
	Target   NodeID             // target node
	Handlers []ActionHandler[T] // optional: empty means pure state recording (event mode)
}

// NodeDef is the fully-expanded definition of a node after Build().
type NodeDef[T any] struct {
	ID          NodeID
	Transitions []TransitionDef[T]          // transition list
	SelfActions map[string]ActionHandler[T] // named self-actions (Group expanded + Node own)
	OnEnter     []Hook[T]                   // [Group.OnEnter, Node.OnEnter]
	OnExit      []Hook[T]                   // [Node.OnExit, Group.OnExit]
}

// GroupDef is the build-time definition of a node group.
// After Build(), groups are expanded into their member NodeDefs.
type GroupDef[T any] struct {
	Name        string
	OnEnter     Hook[T]
	OnExit      Hook[T]
	SelfActions map[string]ActionHandler[T]
}
