package engine

import (
	"encoding/json"
	"testing"

	"vst-browser-demo/internal/proto"
)

func restoreTestCatalog() []Plugin {
	return []Plugin{
		{Key: "surge-xt", Name: "Surge XT", Kind: "instrument"},
		{Key: "valhalla", Name: "Valhalla", Kind: "effect"},
	}
}

func TestRestoreRejectsUnknownVersion(t *testing.T) {
	engine := &Engine{out: make(chan proto.Frame, 1)}
	engine.graph.Store(newGraph())

	engine.restore("request-1", snapshotVersion+1, nil, nil)

	frame := <-engine.out
	if frame.Type != proto.JSON {
		t.Fatalf("frame type = %v, want JSON", frame.Type)
	}
	var message restoreResultMessage
	if err := json.Unmarshal(frame.Payload, &message); err != nil {
		t.Fatalf("unmarshal restore result: %v", err)
	}
	if message.Op != "restore_result" {
		t.Fatalf("op = %q, want restore_result", message.Op)
	}
	if message.RequestID != "request-1" {
		t.Fatalf("request id = %q, want request-1", message.RequestID)
	}
	if message.OK {
		t.Fatal("unsupported snapshot version was accepted")
	}
	if message.Error == "" {
		t.Fatal("unsupported snapshot version produced no error")
	}
}

func TestPlanRestoreRegeneratesIDsAndRemapsEdges(t *testing.T) {
	engine := &Engine{Catalog: restoreTestCatalog()}
	current := newGraph()

	plan, err := engine.planRestore(
		snapshotVersion,
		[]snapshotNode{
			{ID: "old-1", Plugin: "surge-xt", State: []byte("state-1")},
			{ID: "old-2", Plugin: "valhalla"},
		},
		[]Edge{{From: "old-1", To: "old-2"}},
		current,
	)
	if err != nil {
		t.Fatalf("plan restore: %v", err)
	}

	if len(plan.nodes) != 2 {
		t.Fatalf("planned nodes = %d, want 2", len(plan.nodes))
	}
	first := plan.nodes[0].node
	second := plan.nodes[1].node
	if first.ID == "" || second.ID == "" {
		t.Fatal("restored node id is empty")
	}
	if first.ID == "old-1" || second.ID == "old-2" || first.ID == second.ID {
		t.Fatalf("restored ids = %q, %q, want fresh unique ids", first.ID, second.ID)
	}
	if string(plan.nodes[0].state) != "state-1" {
		t.Fatalf("planned state = %q, want state-1", plan.nodes[0].state)
	}
	if len(plan.graph.Edges) != 1 || plan.graph.Edges[0] != (Edge{From: first.ID, To: second.ID}) {
		t.Fatalf("planned edges = %+v, want %s -> %s", plan.graph.Edges, first.ID, second.ID)
	}
	if len(current.Nodes) != 0 {
		t.Fatal("planRestore mutated the current graph")
	}
}

func TestPlanRestoreRejectsInvalidSnapshots(t *testing.T) {
	engine := &Engine{Catalog: restoreTestCatalog()}

	cases := []struct {
		name  string
		nodes []snapshotNode
		edges []Edge
	}{
		{
			name:  "unknown plugin",
			nodes: []snapshotNode{{ID: "n1", Plugin: "missing"}},
		},
		{
			name:  "empty id",
			nodes: []snapshotNode{{ID: "", Plugin: "surge-xt"}},
		},
		{
			name:  "duplicate id",
			nodes: []snapshotNode{{ID: "n1", Plugin: "surge-xt"}, {ID: "n1", Plugin: "valhalla"}},
		},
		{
			name:  "missing edge node",
			nodes: []snapshotNode{{ID: "n1", Plugin: "valhalla"}},
			edges: []Edge{{From: "n1", To: "missing"}},
		},
		{
			name:  "instrument input",
			nodes: []snapshotNode{{ID: "n1", Plugin: "valhalla"}, {ID: "n2", Plugin: "surge-xt"}},
			edges: []Edge{{From: "n1", To: "n2"}},
		},
		{
			name:  "cycle",
			nodes: []snapshotNode{{ID: "n1", Plugin: "valhalla"}, {ID: "n2", Plugin: "valhalla"}},
			edges: []Edge{{From: "n1", To: "n2"}, {From: "n2", To: "n1"}},
		},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			if _, err := engine.planRestore(snapshotVersion, test.nodes, test.edges, newGraph()); err == nil {
				t.Fatal("invalid snapshot was accepted")
			}
		})
	}
}

func TestRestoreReplacesExistingGraph(t *testing.T) {
	engine := &Engine{
		out:     make(chan proto.Frame, 8),
		WorkDir: t.TempDir(),
		Catalog: restoreTestCatalog(),
	}
	oldGraph := newGraph()
	oldNode := &Node{ID: "old-node", PluginKey: "valhalla", Name: "Valhalla", Kind: "effect", Status: "ready"}
	if err := oldGraph.addNode(oldNode); err != nil {
		t.Fatalf("add old node: %v", err)
	}
	engine.graph.Store(oldGraph)

	engine.restore("request-2", snapshotVersion, nil, nil)

	var result restoreResultMessage
	for len(engine.out) > 0 {
		frame := <-engine.out
		if frame.Type != proto.JSON {
			continue
		}
		var candidate restoreResultMessage
		if json.Unmarshal(frame.Payload, &candidate) == nil && candidate.Op == "restore_result" {
			result = candidate
		}
	}
	if !result.OK {
		t.Fatalf("restore result = %+v, want OK", result)
	}
	if result.RequestID != "request-2" {
		t.Fatalf("request id = %q, want request-2", result.RequestID)
	}
	if graph := engine.graph.Load(); len(graph.Nodes) != 0 {
		t.Fatalf("graph nodes = %d, want empty", len(graph.Nodes))
	}
	if !oldNode.isRemoved() {
		t.Fatal("old node was not retired")
	}
}

func TestRestorePlanFailureLeavesGraphIntact(t *testing.T) {
	engine := &Engine{
		out:     make(chan proto.Frame, 4),
		WorkDir: t.TempDir(),
		Catalog: restoreTestCatalog(),
	}
	graph := newGraph()
	oldNode := &Node{ID: "old-node", PluginKey: "valhalla", Name: "Valhalla", Kind: "effect", Status: "ready"}
	if err := graph.addNode(oldNode); err != nil {
		t.Fatalf("add old node: %v", err)
	}
	engine.graph.Store(graph)

	engine.restore("request-3", snapshotVersion, []snapshotNode{{ID: "n1", Plugin: "missing"}}, nil)

	var result restoreResultMessage
	for len(engine.out) > 0 {
		frame := <-engine.out
		var candidate restoreResultMessage
		if json.Unmarshal(frame.Payload, &candidate) == nil && candidate.Op == "restore_result" {
			result = candidate
		}
	}
	if result.OK || result.Error == "" {
		t.Fatalf("restore result = %+v, want an error", result)
	}
	current := engine.graph.Load()
	if len(current.Nodes) != 1 || current.ByID["old-node"] != oldNode {
		t.Fatal("plan failure changed the current graph")
	}
	if oldNode.isRemoved() {
		t.Fatal("plan failure retired the old node")
	}
}

func TestSendNodeSkipsRemovedNode(t *testing.T) {
	engine := &Engine{out: make(chan proto.Frame, 1)}
	graph := newGraph()
	node := &Node{ID: "node-1", PluginKey: "valhalla", Name: "Valhalla", Kind: "effect", Status: "ready"}
	if err := graph.addNode(node); err != nil {
		t.Fatalf("add node: %v", err)
	}
	engine.graph.Store(graph)
	node.mu.Lock()
	node.removed = true
	node.mu.Unlock()

	engine.sendNode(node)

	select {
	case frame := <-engine.out:
		t.Fatalf("removed node produced a frame: %v", frame)
	default:
	}
}
