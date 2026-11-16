package engine

import (
	"encoding/json"
	"testing"

	"vst-browser-demo/internal/proto"
)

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
