package engine

import (
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"sync"
	"time"

	hostpb "vst-browser-demo/internal/hostpb"
	wire "vst-browser-demo/internal/proto"

	"google.golang.org/protobuf/proto"
)

const (
	hostFrameBlock    byte = 1
	hostFrameCommands byte = 2
	hostFrameEvent    byte = 3
	hostFrameAudio    byte = 4
)

type nodeConnection struct {
	control net.Conn
	audio   net.Conn
	sendMu  sync.Mutex
}

type nodeEvent struct {
	node  *Node
	kind  string
	event *hostpb.Event
	err   error
}

func dialNode(dir string, timeout time.Duration) (*nodeConnection, error) {
	controlPath := filepath.Join(dir, "control.sock")
	audioPath := filepath.Join(dir, "audio.sock")
	deadline := time.Now().Add(timeout)

	var control net.Conn
	var audio net.Conn
	for time.Now().Before(deadline) {
		if control == nil {
			control, _ = net.Dial("unix", controlPath)
		}
		if audio == nil {
			audio, _ = net.Dial("unix", audioPath)
		}
		if control != nil && audio != nil {
			return &nodeConnection{control: control, audio: audio}, nil
		}
		time.Sleep(50 * time.Millisecond)
	}

	if control != nil {
		control.Close()
	}
	if audio != nil {
		audio.Close()
	}
	return nil, fmt.Errorf("cannot connect to node sockets in %s", dir)
}

func (c *nodeConnection) waitReady(timeout time.Duration) error {
	c.control.SetReadDeadline(time.Now().Add(timeout))
	frame, err := wire.Read(c.control)
	c.control.SetReadDeadline(time.Time{})
	if err != nil {
		return err
	}
	if frame.Type != hostFrameEvent {
		return fmt.Errorf("unexpected first frame type %d", frame.Type)
	}
	var event hostpb.Event
	if err := proto.Unmarshal(frame.Payload, &event); err != nil {
		return err
	}
	switch payload := event.Event.(type) {
	case *hostpb.Event_Ready:
		return nil
	case *hostpb.Event_Error:
		return errors.New(payload.Error.Message)
	default:
		return fmt.Errorf("unexpected first event %T", payload)
	}
}

func (c *nodeConnection) send(commands ...*hostpb.ControlCommand) error {
	payload, err := proto.Marshal(&hostpb.CommandBatch{Commands: commands})
	if err != nil {
		return err
	}
	c.sendMu.Lock()
	defer c.sendMu.Unlock()
	return wire.Write(c.control, hostFrameCommands, payload)
}

func (c *nodeConnection) render(input []float32, events []*hostpb.AudioEvent) ([]float32, error) {
	frames := len(input) / 2
	block := &hostpb.Block{
		Frames:   uint32(frames),
		Channels: 2,
		Input:    input,
		Events:   events,
	}
	payload, err := proto.Marshal(block)
	if err != nil {
		return nil, err
	}
	if err := wire.Write(c.audio, hostFrameBlock, payload); err != nil {
		return nil, err
	}

	c.audio.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
	frame, err := wire.Read(c.audio)
	c.audio.SetReadDeadline(time.Time{})
	if err != nil {
		return nil, err
	}
	if frame.Type != hostFrameAudio {
		return nil, fmt.Errorf("unexpected audio frame type %d", frame.Type)
	}

	var chunk hostpb.AudioChunk
	if err := proto.Unmarshal(frame.Payload, &chunk); err != nil {
		return nil, err
	}
	if chunk.Frames != uint32(frames) || chunk.Channels != 2 || len(chunk.Samples) != len(input) {
		return nil, fmt.Errorf("unexpected audio chunk: %d frames, %d channels, %d samples", chunk.Frames, chunk.Channels, len(chunk.Samples))
	}
	return chunk.Samples, nil
}

func (c *nodeConnection) readControl(node *Node, events chan<- nodeEvent) {
	for {
		frame, err := wire.Read(c.control)
		if err != nil {
			events <- nodeEvent{node: node, kind: "closed", err: err}
			return
		}
		if frame.Type != hostFrameEvent {
			continue
		}
		var event hostpb.Event
		if err := proto.Unmarshal(frame.Payload, &event); err != nil {
			continue
		}
		events <- nodeEvent{node: node, kind: "event", event: &event}
	}
}

func (c *nodeConnection) close() {
	if c.control != nil {
		c.control.Close()
	}
	if c.audio != nil {
		c.audio.Close()
	}
}
