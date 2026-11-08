package engine

import (
	"errors"
	"testing"
)

func TestGraphConnectRejectsInstrumentInput(t *testing.T) {
	graph := newGraph()
	synth := &Node{ID: "synth", Kind: "instrument"}
	effect := &Node{ID: "effect", Kind: "effect"}
	if err := graph.addNode(synth); err != nil {
		t.Fatalf("add synth: %v", err)
	}
	if err := graph.addNode(effect); err != nil {
		t.Fatalf("add effect: %v", err)
	}

	if err := graph.connect("effect", "synth"); !errors.Is(err, ErrInstrumentInput) {
		t.Fatalf("effect -> synth error = %v, want %v", err, ErrInstrumentInput)
	}
	if err := graph.connect("synth", "effect"); err != nil {
		t.Fatalf("synth -> effect: %v", err)
	}
}
