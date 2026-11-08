package engine

import (
	"errors"
	"sort"
)

var (
	ErrNodeExists      = errors.New("node already exists")
	ErrNodeMissing     = errors.New("node not found")
	ErrSelfEdge        = errors.New("cannot connect a node to itself")
	ErrDuplicateEdge   = errors.New("edge already exists")
	ErrCycle           = errors.New("connection would create a cycle")
	ErrInstrumentInput = errors.New("instruments do not accept audio input")
)

type Edge struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type Graph struct {
	Nodes       []*Node
	Edges       []Edge
	Order       []string
	ByID        map[string]*Node
	Incoming    map[string][]Edge
	HasOutgoing map[string]bool
}

func newGraph() *Graph {
	return &Graph{
		ByID:        make(map[string]*Node),
		Incoming:    make(map[string][]Edge),
		HasOutgoing: make(map[string]bool),
	}
}

func (g *Graph) clone() *Graph {
	copied := newGraph()
	copied.Nodes = append([]*Node(nil), g.Nodes...)
	copied.Edges = append([]Edge(nil), g.Edges...)
	copied.Order = append([]string(nil), g.Order...)
	for key, value := range g.ByID {
		copied.ByID[key] = value
	}
	for key, value := range g.Incoming {
		copied.Incoming[key] = append([]Edge(nil), value...)
	}
	for key, value := range g.HasOutgoing {
		copied.HasOutgoing[key] = value
	}
	return copied
}

func (g *Graph) addNode(node *Node) error {
	if _, exists := g.ByID[node.ID]; exists {
		return ErrNodeExists
	}
	g.Nodes = append(g.Nodes, node)
	g.ByID[node.ID] = node
	return g.recompute()
}

func (g *Graph) removeNode(id string) {
	nodes := g.Nodes[:0]
	for _, node := range g.Nodes {
		if node.ID != id {
			nodes = append(nodes, node)
		}
	}
	g.Nodes = nodes
	delete(g.ByID, id)
	edges := g.Edges[:0]
	for _, edge := range g.Edges {
		if edge.From != id && edge.To != id {
			edges = append(edges, edge)
		}
	}
	g.Edges = edges
	_ = g.recompute()
}

func (g *Graph) connect(from, to string) error {
	if from == to {
		return ErrSelfEdge
	}
	if _, exists := g.ByID[from]; !exists {
		return ErrNodeMissing
	}
	toNode, exists := g.ByID[to]
	if !exists {
		return ErrNodeMissing
	}
	if toNode.Kind == "instrument" {
		return ErrInstrumentInput
	}
	for _, edge := range g.Edges {
		if edge.From == from && edge.To == to {
			return ErrDuplicateEdge
		}
	}
	g.Edges = append(g.Edges, Edge{From: from, To: to})
	if err := g.recompute(); err != nil {
		g.Edges = g.Edges[:len(g.Edges)-1]
		_ = g.recompute()
		return err
	}
	return nil
}

func (g *Graph) disconnect(from, to string) {
	edges := g.Edges[:0]
	for _, edge := range g.Edges {
		if edge.From != from || edge.To != to {
			edges = append(edges, edge)
		}
	}
	g.Edges = edges
	_ = g.recompute()
}

func (g *Graph) recompute() error {
	g.Incoming = make(map[string][]Edge)
	g.HasOutgoing = make(map[string]bool)
	indegree := make(map[string]int)
	adjacency := make(map[string][]string)
	for _, node := range g.Nodes {
		indegree[node.ID] = 0
	}
	for _, edge := range g.Edges {
		g.Incoming[edge.To] = append(g.Incoming[edge.To], edge)
		g.HasOutgoing[edge.From] = true
		adjacency[edge.From] = append(adjacency[edge.From], edge.To)
		indegree[edge.To]++
	}

	queue := make([]string, 0)
	for _, node := range g.Nodes {
		if indegree[node.ID] == 0 {
			queue = append(queue, node.ID)
		}
	}
	sort.Strings(queue)

	order := make([]string, 0, len(g.Nodes))
	for len(queue) > 0 {
		id := queue[0]
		queue = queue[1:]
		order = append(order, id)
		for _, next := range adjacency[id] {
			indegree[next]--
			if indegree[next] == 0 {
				queue = append(queue, next)
				sort.Strings(queue)
			}
		}
	}
	if len(order) != len(g.Nodes) {
		return ErrCycle
	}
	g.Order = order
	return nil
}
