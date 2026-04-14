package statemachine

// Graph is the immutable directed graph built at compile time and shared by all Machine instances.
type Graph[T any] struct {
	nodes          map[NodeID]*NodeDef[T]
	onMachineEnter Hook[T]
	onMachineExit  Hook[T]
}

func (g *Graph[T]) Node(id NodeID) (NodeDef[T], bool) {
	n, ok := g.nodes[id]
	if !ok {
		return NodeDef[T]{}, false
	}
	def := NodeDef[T]{ID: n.ID}
	if len(n.Transitions) > 0 {
		def.Transitions = make([]TransitionDef[T], len(n.Transitions))
		for i, t := range n.Transitions {
			def.Transitions[i] = TransitionDef[T]{Target: t.Target}
			if len(t.Handlers) > 0 {
				def.Transitions[i].Handlers = make([]ActionHandler[T], len(t.Handlers))
				copy(def.Transitions[i].Handlers, t.Handlers)
			}
		}
	}
	if len(n.SelfActions) > 0 {
		def.SelfActions = make(map[string]ActionHandler[T], len(n.SelfActions))
		for k, v := range n.SelfActions {
			def.SelfActions[k] = v
		}
	}
	if len(n.OnEnter) > 0 {
		def.OnEnter = make([]Hook[T], len(n.OnEnter))
		copy(def.OnEnter, n.OnEnter)
	}
	if len(n.OnExit) > 0 {
		def.OnExit = make([]Hook[T], len(n.OnExit))
		copy(def.OnExit, n.OnExit)
	}
	return def, true
}

// node returns the internal *NodeDef without copying.
func (g *Graph[T]) node(id NodeID) *NodeDef[T] {
	return g.nodes[id]
}

func (g *Graph[T]) OnMachineEnter() Hook[T] {
	return g.onMachineEnter
}

func (g *Graph[T]) OnMachineExit() Hook[T] {
	return g.onMachineExit
}
