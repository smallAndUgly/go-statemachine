package statemachine

import "fmt"

// NodeBuilder configures a single node inside a Builder or GroupBuilder closure.
type NodeBuilder[T any] struct {
	id      NodeID
	onEnter []Hook[T]
	onExit  []Hook[T]
	actions []ActionDef[T]
}

func (nb *NodeBuilder[T]) OnEnter(hook Hook[T]) {
	nb.onEnter = append(nb.onEnter, hook)
}

func (nb *NodeBuilder[T]) OnExit(hook Hook[T]) {
	nb.onExit = append(nb.onExit, hook)
}

func (nb *NodeBuilder[T]) Transition(target NodeID, handler ActionHandler[T]) {
	nb.actions = append(nb.actions, ActionDef[T]{
		Kind:    Transition,
		Target:  target,
		Handler: handler,
	})
}

func (nb *NodeBuilder[T]) Self(handler ActionHandler[T]) {
	nb.actions = append(nb.actions, ActionDef[T]{
		Kind:    SelfAction,
		Handler: handler,
	})
}

// GroupBuilder configures a node group inside a Builder closure.
type GroupBuilder[T any] struct {
	name        string
	onEnter     Hook[T]
	onExit      Hook[T]
	selfActions []ActionHandler[T]
	nodes       []*NodeBuilder[T]
}

func (gb *GroupBuilder[T]) OnEnter(hook Hook[T]) {
	gb.onEnter = hook
}

func (gb *GroupBuilder[T]) OnExit(hook Hook[T]) {
	gb.onExit = hook
}

func (gb *GroupBuilder[T]) Self(handler ActionHandler[T]) {
	gb.selfActions = append(gb.selfActions, handler)
}

func (gb *GroupBuilder[T]) Node(id NodeID, configure func(*NodeBuilder[T])) {
	nb := &NodeBuilder[T]{id: id}
	if configure != nil {
		configure(nb)
	}
	gb.nodes = append(gb.nodes, nb)
}

// Builder constructs an immutable Graph using Gin-style closure API.
type Builder[T any] struct {
	nodes          []*NodeBuilder[T]
	groups         []*GroupBuilder[T]
	onMachineEnter Hook[T]
	onMachineExit  Hook[T]
}

func NewBuilder[T any]() *Builder[T] {
	return &Builder[T]{}
}

func (b *Builder[T]) Node(id NodeID, configure func(*NodeBuilder[T])) {
	nb := &NodeBuilder[T]{id: id}
	if configure != nil {
		configure(nb)
	}
	b.nodes = append(b.nodes, nb)
}

func (b *Builder[T]) Group(name string, configure func(*GroupBuilder[T])) {
	gb := &GroupBuilder[T]{name: name}
	configure(gb)
	b.groups = append(b.groups, gb)
}

func (b *Builder[T]) OnMachineEnter(hook Hook[T]) {
	b.onMachineEnter = hook
}

func (b *Builder[T]) OnMachineExit(hook Hook[T]) {
	b.onMachineExit = hook
}

func (b *Builder[T]) Build() (*Graph[T], error) {
	nodes := make(map[NodeID]*NodeDef[T])

	// Process standalone nodes
	for _, nb := range b.nodes {
		if _, exists := nodes[nb.id]; exists {
			return nil, fmt.Errorf("%w: duplicate node %q", ErrGraphInvalid, nb.id)
		}
		nodes[nb.id] = &NodeDef[T]{
			ID:      nb.id,
			Actions: nb.actions,
			OnEnter: nb.onEnter,
			OnExit:  nb.onExit,
		}
	}

	// Process groups — expand into member nodes
	nodeGroupMap := make(map[NodeID]string)
	for _, gb := range b.groups {
		for _, nb := range gb.nodes {
			if existingGroup, exists := nodeGroupMap[nb.id]; exists {
				return nil, fmt.Errorf("%w: node %q in groups %q and %q", ErrNodeInMultipleGroups, nb.id, existingGroup, gb.name)
			}
			if _, exists := nodes[nb.id]; exists {
				return nil, fmt.Errorf("%w: duplicate node %q", ErrGraphInvalid, nb.id)
			}
			nodeGroupMap[nb.id] = gb.name

			var actions []ActionDef[T]
			for _, h := range gb.selfActions {
				actions = append(actions, ActionDef[T]{Kind: SelfAction, Handler: h})
			}
			actions = append(actions, nb.actions...)

			var onEnter []Hook[T]
			if gb.onEnter != nil {
				onEnter = append(onEnter, gb.onEnter)
			}
			onEnter = append(onEnter, nb.onEnter...)

			var onExit []Hook[T]
			onExit = append(onExit, nb.onExit...)
			if gb.onExit != nil {
				onExit = append(onExit, gb.onExit)
			}

			nodes[nb.id] = &NodeDef[T]{
				ID:      nb.id,
				Actions: actions,
				OnEnter: onEnter,
				OnExit:  onExit,
			}
		}
	}

	// Auto-create NodeEnd if not declared
	if _, exists := nodes[NodeEnd]; !exists {
		nodes[NodeEnd] = &NodeDef[T]{ID: NodeEnd}
	}

	// Validate NodeStart exists
	if _, exists := nodes[NodeStart]; !exists {
		return nil, fmt.Errorf("%w: start node %q not found", ErrGraphInvalid, NodeStart)
	}

	// Validate NodeEnd has no transitions
	endNode := nodes[NodeEnd]
	for _, a := range endNode.Actions {
		if a.Kind == Transition {
			return nil, fmt.Errorf("%w: end node %q must not have transitions", ErrGraphInvalid, NodeEnd)
		}
	}

	// Validate all transition targets exist
	for _, node := range nodes {
		for _, a := range node.Actions {
			if a.Kind == Transition {
				if _, exists := nodes[a.Target]; !exists {
					return nil, fmt.Errorf("%w: transition target %q from node %q not found", ErrGraphInvalid, a.Target, node.ID)
				}
			}
		}
	}

	// Validate reachability: all nodes reachable from NodeStart
	reachableFromStart := bfs[T](NodeStart, nodes, false)
	for id := range nodes {
		if !reachableFromStart[id] {
			return nil, fmt.Errorf("%w: node %q not reachable from start", ErrGraphInvalid, id)
		}
	}

	// Validate reachability: all nodes can reach NodeEnd (reverse BFS)
	reachableToEnd := bfs[T](NodeEnd, nodes, true)
	for id := range nodes {
		if !reachableToEnd[id] {
			return nil, fmt.Errorf("%w: node %q cannot reach end", ErrGraphInvalid, id)
		}
	}

	return &Graph[T]{
		nodes:          nodes,
		onMachineEnter: b.onMachineEnter,
		onMachineExit:  b.onMachineExit,
	}, nil
}

func bfs[T any](start NodeID, nodes map[NodeID]*NodeDef[T], reverse bool) map[NodeID]bool {
	visited := make(map[NodeID]bool)
	queue := []NodeID{start}
	visited[start] = true

	if reverse {
		reverseAdj := make(map[NodeID][]NodeID)
		for _, node := range nodes {
			for _, a := range node.Actions {
				if a.Kind == Transition {
					reverseAdj[a.Target] = append(reverseAdj[a.Target], node.ID)
				}
			}
		}
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			for _, neighbor := range reverseAdj[cur] {
				if !visited[neighbor] {
					visited[neighbor] = true
					queue = append(queue, neighbor)
				}
			}
		}
	} else {
		for len(queue) > 0 {
			cur := queue[0]
			queue = queue[1:]
			node := nodes[cur]
			for _, a := range node.Actions {
				if a.Kind == Transition && !visited[a.Target] {
					visited[a.Target] = true
					queue = append(queue, a.Target)
				}
			}
		}
	}

	return visited
}
