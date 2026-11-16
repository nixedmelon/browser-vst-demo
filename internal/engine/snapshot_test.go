package engine

import (
	"encoding/json"
	"testing"

	"vst-browser-demo/internal/proto"
)

func TestSnapshotIncludesRequestID(t *testing.T) {
	engine := &Engine{out: make(chan proto.Frame, 1)}
	engine.graph.Store(newGraph())

	engine.snapshot("request-1")

	frame := <-engine.out
	if frame.Type != proto.JSON {
		t.Fatalf("frame type = %v, want JSON", frame.Type)
	}

	var message snapshotMessage
	if err := json.Unmarshal(frame.Payload, &message); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	if message.Op != "snapshot" {
		t.Fatalf("op = %q, want snapshot", message.Op)
	}
	if message.Version != snapshotVersion {
		t.Fatalf("version = %d, want %d", message.Version, snapshotVersion)
	}
	if message.RequestID != "request-1" {
		t.Fatalf("request id = %q, want request-1", message.RequestID)
	}
	if message.Error != "" {
		t.Fatalf("snapshot error = %q", message.Error)
	}
}

func TestSnapshotRequiresGraph(t *testing.T) {
	engine := &Engine{out: make(chan proto.Frame, 1)}

	engine.snapshot("request-2")

	frame := <-engine.out
	var message snapshotMessage
	if err := json.Unmarshal(frame.Payload, &message); err != nil {
		t.Fatalf("unmarshal snapshot: %v", err)
	}
	if message.Version != snapshotVersion {
		t.Fatalf("version = %d, want %d", message.Version, snapshotVersion)
	}
	if message.RequestID != "request-2" {
		t.Fatalf("request id = %q, want request-2", message.RequestID)
	}
	if message.Error == "" {
		t.Fatal("expected an error for a missing graph")
	}
}
