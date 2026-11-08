package engine

import (
	"testing"

	"vst-browser-demo/internal/proto"
)

func TestRenderBlockDoesNotEmitWithoutReadyNodes(t *testing.T) {
	engine := &Engine{out: make(chan proto.Frame, 4)}
	graph := newGraph()
	if err := graph.addNode(&Node{ID: "n1", Status: "starting"}); err != nil {
		t.Fatalf("add node: %v", err)
	}
	engine.graph.Store(graph)

	engine.renderBlock()

	select {
	case frame := <-engine.out:
		t.Fatalf("unexpected frame type %d with no ready nodes", frame.Type)
	default:
	}
}

func TestHasSignal(t *testing.T) {
	if hasSignal(make([]float32, BlockFrames*2)) {
		t.Fatal("silence buffer reported as signal")
	}
	samples := make([]float32, BlockFrames*2)
	samples[123] = 0.001
	if !hasSignal(samples) {
		t.Fatal("non-zero sample reported as silence")
	}
}
