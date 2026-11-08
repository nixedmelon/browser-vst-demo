package engine

import (
	"context"
	"encoding/binary"
	"math"
	"time"

	"vst-browser-demo/internal/hostpb"
	"vst-browser-demo/internal/proto"
)

const (
	SampleRate  = 48000
	BlockFrames = 480
)

func (e *Engine) audioLoop(ctx context.Context) {
	ticker := time.NewTicker(time.Duration(BlockFrames) * time.Second / SampleRate)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			e.renderBlock()
		}
	}
}

func (e *Engine) renderBlock() {
	graph := e.graph.Load()
	if graph == nil {
		return
	}

	outputs := make(map[string][]float32, len(graph.Nodes))
	levels := make(map[string]float64, len(graph.Nodes))
	readyNodes := 0

	for _, id := range graph.Order {
		node := graph.ByID[id]
		connection := node.readyConnection()
		if connection == nil {
			continue
		}
		readyNodes++

		input := make([]float32, BlockFrames*2)
		for _, edge := range graph.Incoming[id] {
			upstream, exists := outputs[edge.From]
			if !exists {
				continue
			}
			for index := range input {
				input[index] += upstream[index]
			}
		}

		output, err := connection.render(input, e.takeEvents(id))
		if err != nil {
			e.markNodeFailed(node, err)
			output = input
		}
		outputs[id] = output
		levels[id] = rms(output)
	}

	// Nothing can produce audio until at least one node is ready; don't stream
	// silence or empty level updates into an idle session.
	if readyNodes == 0 {
		e.lastLevels = nil
		e.lastMaster = 0
		return
	}

	master := make([]float32, BlockFrames*2)
	for _, id := range graph.Order {
		if graph.HasOutgoing[id] {
			continue
		}
		output, exists := outputs[id]
		if !exists {
			continue
		}
		for index := range master {
			master[index] += output[index]
		}
	}

	masterRMS := rms(master)
	e.levelCounter++
	if e.levelCounter >= 10 {
		e.levelCounter = 0
		if !sameLevels(levels, e.lastLevels, masterRMS, e.lastMaster) {
			e.lastLevels = levels
			e.lastMaster = masterRMS
			e.sendJSON(levelsMessage{Op: "levels", Nodes: levels, Master: masterRMS}, false)
		}
	}

	if !hasSignal(master) {
		return
	}

	pcm := make([]byte, BlockFrames*2*2)
	for index := 0; index < BlockFrames*2; index++ {
		value := master[index] * 0.8
		if value > 1 {
			value = 1
		}
		if value < -1 {
			value = -1
		}
		binary.LittleEndian.PutUint16(pcm[index*2:], uint16(int16(value*32767)))
	}
	e.send(proto.Frame{Type: proto.PCM, Payload: pcm}, false)
}

func hasSignal(samples []float32) bool {
	for _, sample := range samples {
		if sample != 0 {
			return true
		}
	}
	return false
}

func sameLevels(levels, previous map[string]float64, master, previousMaster float64) bool {
	if len(levels) != len(previous) {
		return false
	}
	for id, value := range levels {
		other, exists := previous[id]
		if !exists || math.Abs(value-other) > 1e-6 {
			return false
		}
	}
	return math.Abs(master-previousMaster) <= 1e-6
}

func (e *Engine) takeEvents(id string) []*hostpb.AudioEvent {
	e.eventsMu.Lock()
	defer e.eventsMu.Unlock()
	events := e.events[id]
	delete(e.events, id)
	return events
}

func (e *Engine) pushEvent(id string, event *hostpb.AudioEvent) {
	e.eventsMu.Lock()
	defer e.eventsMu.Unlock()
	e.events[id] = append(e.events[id], event)
}

func rms(samples []float32) float64 {
	if len(samples) == 0 {
		return 0
	}
	var sum float64
	for _, sample := range samples {
		sum += float64(sample) * float64(sample)
	}
	return math.Sqrt(sum / float64(len(samples)))
}
