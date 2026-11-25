package engine

import (
	"encoding/json"
	"testing"

	"vst-browser-demo/internal/proto"
)

func TestInsertNodeAssignsEngineID(t *testing.T) {
	engine := &Engine{
		Catalog: restoreTestCatalog(),
		out:     make(chan proto.Frame, 4),
	}
	engine.graph.Store(newGraph())

	node, err := engine.insertNode("surge-xt")
	if err != nil {
		t.Fatalf("insert node: %v", err)
	}
	if node.ID == "" {
		t.Fatal("engine assigned an empty node id")
	}
	if graph := engine.graph.Load(); graph.ByID[node.ID] != node {
		t.Fatalf("node %q is not in the graph", node.ID)
	}
	if node.PluginKey != "surge-xt" || node.Name != "Surge XT" || node.Kind != "instrument" {
		t.Fatalf("node = %+v", node)
	}
}

func TestAddNodeReportsErrorsWithRequestID(t *testing.T) {
	engine := &Engine{
		Catalog: restoreTestCatalog(),
		out:     make(chan proto.Frame, 4),
	}
	engine.graph.Store(newGraph())

	engine.addNode(clientMessage{Op: "add_node", Plugin: "missing", RequestID: "request-1"})

	frame := <-engine.out
	if frame.Type != proto.JSON {
		t.Fatalf("frame type = %v, want JSON", frame.Type)
	}
	var message addedNodeMessage
	if err := json.Unmarshal(frame.Payload, &message); err != nil {
		t.Fatalf("unmarshal add result: %v", err)
	}
	if message.Op != "added_node" {
		t.Fatalf("op = %q, want added_node", message.Op)
	}
	if message.RequestID != "request-1" {
		t.Fatalf("request id = %q, want request-1", message.RequestID)
	}
	if message.ID != "" {
		t.Fatalf("error ack included node id %q", message.ID)
	}
	if message.Error == "" {
		t.Fatal("error ack has no error message")
	}
}
