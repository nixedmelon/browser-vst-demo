package engine

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"vst-browser-demo/internal/hostpb"
	"vst-browser-demo/internal/proto"
)

type Node struct {
	ID         string
	PluginKey  string
	Name       string
	Kind       string
	Status     string
	Error      string
	EditorOpen bool
	Width      uint16
	Height     uint16
	Parameters []Parameter

	plugin          Plugin
	conn            *nodeConnection
	removed         bool
	failureReported bool
	mu              sync.Mutex
}

type Parameter struct {
	ID        uint32  `json:"id"`
	Name      string  `json:"name"`
	Module    string  `json:"module,omitempty"`
	Flags     uint32  `json:"flags"`
	StepCount uint32  `json:"stepCount,omitempty"`
	Min       float64 `json:"min"`
	Max       float64 `json:"max"`
	Default   float64 `json:"default"`
	Value     float64 `json:"value"`
	Text      string  `json:"text,omitempty"`
}

type nodeState struct {
	ID     string `json:"id"`
	Plugin string `json:"plugin"`
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
	Editor bool   `json:"editor"`
	Width  uint16 `json:"width,omitempty"`
	Height uint16 `json:"height,omitempty"`
}

type nodeMessage struct {
	Op string `json:"op"`
	nodeState
}

type stateMessage struct {
	Op    string      `json:"op"`
	Nodes []nodeState `json:"nodes"`
	Edges []Edge      `json:"edges"`
}

type catalogMessage struct {
	Op      string   `json:"op"`
	Plugins []Plugin `json:"plugins"`
}

type levelsMessage struct {
	Op     string             `json:"op"`
	Nodes  map[string]float64 `json:"nodes"`
	Master float64            `json:"master"`
}

type parametersMessage struct {
	Op         string      `json:"op"`
	Node       string      `json:"node"`
	Parameters []Parameter `json:"parameters"`
}

type errorMessage struct {
	Op      string `json:"op"`
	Message string `json:"message"`
}

type clientMessage struct {
	Op       string  `json:"op"`
	ID       string  `json:"id"`
	Plugin   string  `json:"plugin"`
	From     string  `json:"from"`
	To       string  `json:"to"`
	Node     string  `json:"node"`
	Key      int     `json:"key"`
	Velocity float64 `json:"velocity"`
	Open     bool    `json:"open"`
	X        int     `json:"x"`
	Y        int     `json:"y"`
	Button   int     `json:"button"`
	Kind     string  `json:"kind"`
	Delta    int     `json:"delta"`
	Keysym   uint32  `json:"keysym"`
	Down     bool    `json:"down"`
	Param    uint32  `json:"param"`
	Value    float64 `json:"value"`
}

type Engine struct {
	ID      string
	WorkDir string
	Catalog []Plugin

	graph        atomic.Pointer[Graph]
	graphMu      sync.Mutex
	eventsMu     sync.Mutex
	events       map[string][]*hostpb.AudioEvent
	out          chan proto.Frame
	conn         net.Conn
	nodeEvents   chan nodeEvent
	levelCounter int
	lastLevels   map[string]float64
	lastMaster   float64
	ctx          context.Context
	startOnce    sync.Once
	closing      atomic.Bool
}

func Run(id, sock string) error {
	workDir, err := os.MkdirTemp("", "vst-demo-"+id+"-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(workDir)

	listener, err := net.Listen("unix", sock)
	if err != nil {
		return err
	}
	defer listener.Close()

	connection, err := listener.Accept()
	if err != nil {
		return err
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	engine := &Engine{
		ID:         id,
		WorkDir:    workDir,
		events:     make(map[string][]*hostpb.AudioEvent),
		out:        make(chan proto.Frame, 1024),
		conn:       connection,
		nodeEvents: make(chan nodeEvent, 64),
		ctx:        ctx,
	}
	engine.graph.Store(newGraph())

	go engine.writer()
	go engine.eventLoop(ctx)

	catalogContext, catalogCancel := context.WithTimeout(ctx, 20*time.Second)
	catalog, err := LoadCatalog(catalogContext)
	catalogCancel()
	if err != nil {
		engine.sendJSON(errorMessage{Op: "error", Message: err.Error()}, true)
		engine.shutdown()
		return err
	}
	engine.Catalog = catalog
	engine.sendJSON(catalogMessage{Op: "catalog", Plugins: catalog}, true)
	engine.sendState()

	engine.readClient()

	cancel()
	engine.shutdown()
	return nil
}

func (e *Engine) writer() {
	for frame := range e.out {
		if err := proto.Write(e.conn, frame.Type, frame.Payload); err != nil {
			return
		}
	}
}

func (e *Engine) send(frame proto.Frame, blocking bool) {
	if blocking {
		e.out <- frame
		return
	}
	select {
	case e.out <- frame:
	default:
	}
}

func (e *Engine) sendJSON(value any, blocking bool) {
	payload, err := json.Marshal(value)
	if err != nil {
		return
	}
	e.send(proto.Frame{Type: proto.JSON, Payload: payload}, blocking)
}

func (e *Engine) sendError(message string) {
	e.sendJSON(errorMessage{Op: "error", Message: message}, true)
}

func (e *Engine) sendNode(node *Node) {
	e.sendJSON(nodeMessage{Op: "node", nodeState: node.state()}, true)
}

func (e *Engine) sendState() {
	graph := e.graph.Load()
	if graph == nil {
		return
	}
	nodes := make([]nodeState, 0, len(graph.Nodes))
	for _, node := range graph.Nodes {
		nodes = append(nodes, node.state())
	}
	e.sendJSON(stateMessage{Op: "state", Nodes: nodes, Edges: graph.Edges}, true)
}

func (e *Engine) eventLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case event := <-e.nodeEvents:
			e.handleNodeEvent(event)
		}
	}
}

func (e *Engine) handleNodeEvent(event nodeEvent) {
	switch event.kind {
	case "event":
		e.handleHostEvent(event)
	case "closed":
		if event.node.isRemoved() || e.closing.Load() {
			return
		}
		cause := event.err
		if cause == nil {
			cause = fmt.Errorf("connection closed")
		}
		e.markNodeFailed(event.node, cause)
	}
}

func finite(value float64) float64 {
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0
	}
	return value
}

func (e *Engine) handleHostEvent(event nodeEvent) {
	switch payload := event.event.Event.(type) {
	case *hostpb.Event_Video:
		video := payload.Video
		event.node.mu.Lock()
		event.node.Width = uint16(video.Width)
		event.node.Height = uint16(video.Height)
		event.node.EditorOpen = true
		event.node.mu.Unlock()
		e.send(proto.Frame{Type: proto.JPEG, Payload: encodeVideoFrame(event.node.ID, video)}, true)
	case *hostpb.Event_Editor:
		editor := payload.Editor
		event.node.mu.Lock()
		event.node.EditorOpen = editor.Open
		if editor.Open {
			event.node.Width = uint16(editor.Width)
			event.node.Height = uint16(editor.Height)
		}
		event.node.mu.Unlock()
		e.sendNode(event.node)
	case *hostpb.Event_Parameters:
		parameters := make([]Parameter, 0, len(payload.Parameters.Parameters))
		for _, parameter := range payload.Parameters.Parameters {
			parameters = append(parameters, Parameter{
				ID:        parameter.Id,
				Name:      parameter.Name,
				Module:    parameter.Module,
				Flags:     parameter.Flags,
				StepCount: parameter.StepCount,
				Min:       finite(parameter.MinValue),
				Max:       finite(parameter.MaxValue),
				Default:   finite(parameter.DefaultValue),
				Value:     finite(parameter.Value),
				Text:      parameter.Text,
			})
		}
		event.node.mu.Lock()
		event.node.Parameters = parameters
		event.node.mu.Unlock()
		e.sendJSON(parametersMessage{Op: "parameters", Node: event.node.ID, Parameters: parameters}, true)
	case *hostpb.Event_Error:
		log.Printf("session %s node %s (%s): host error: %s", e.ID, event.node.ID, event.node.Name, payload.Error.Message)
		event.node.mu.Lock()
		event.node.EditorOpen = false
		event.node.Status = "error"
		event.node.Error = payload.Error.Message
		event.node.mu.Unlock()
		e.sendNode(event.node)
	}
}

func encodeVideoFrame(id string, video *hostpb.VideoFrame) []byte {
	payload := make([]byte, 1+len(id)+8+len(video.Jpeg))
	payload[0] = byte(len(id))
	copy(payload[1:], id)
	offset := 1 + len(id)
	binary.LittleEndian.PutUint16(payload[offset:], uint16(video.Width))
	binary.LittleEndian.PutUint16(payload[offset+2:], uint16(video.Height))
	binary.LittleEndian.PutUint32(payload[offset+4:], video.Sequence)
	copy(payload[offset+8:], video.Jpeg)
	return payload
}

func (e *Engine) readClient() {
	for {
		frame, err := proto.Read(e.conn)
		if err != nil {
			return
		}
		if frame.Type != proto.JSON {
			continue
		}
		var message clientMessage
		if err := json.Unmarshal(frame.Payload, &message); err != nil {
			e.sendError(err.Error())
			continue
		}
		if message.Op == "quit" {
			return
		}
		e.handleClient(message)
	}
}

func (e *Engine) handleClient(message clientMessage) {
	switch message.Op {
	case "start":
		e.startOnce.Do(func() {
			go e.audioLoop(e.ctx)
		})
	case "add_node":
		e.addNode(message)
	case "remove_node":
		e.removeNode(message.ID)
	case "connect":
		e.connectNodes(message.From, message.To)
	case "disconnect":
		e.disconnectNodes(message.From, message.To)
	case "note_on":
		e.pushEvent(message.Node, &hostpb.AudioEvent{Event: &hostpb.AudioEvent_NoteOn{
			NoteOn: &hostpb.NoteOn{Key: int32(message.Key), Velocity: message.Velocity},
		}})
	case "note_off":
		e.pushEvent(message.Node, &hostpb.AudioEvent{Event: &hostpb.AudioEvent_NoteOff{
			NoteOff: &hostpb.NoteOff{Key: int32(message.Key)},
		}})
	case "param":
		e.pushEvent(message.Node, &hostpb.AudioEvent{Event: &hostpb.AudioEvent_ParamValue{
			ParamValue: &hostpb.ParamValue{Id: message.Param, Value: message.Value},
		}})
	case "editor":
		e.editor(message.Node, message.Open)
	case "pointer":
		e.pointer(message)
	case "scroll":
		e.control(message.Node, &hostpb.ControlCommand{Command: &hostpb.ControlCommand_Scroll{
			Scroll: &hostpb.ScrollCommand{X: int32(message.X), Y: int32(message.Y), Delta: int32(message.Delta)},
		}})
	case "key":
		e.control(message.Node, &hostpb.ControlCommand{Command: &hostpb.ControlCommand_Key{
			Key: &hostpb.KeyCommand{Keysym: message.Keysym, Down: message.Down},
		}})
	}
}

func (e *Engine) pointer(message clientMessage) {
	kind := hostpb.PointerKind_POINTER_MOVE
	switch message.Kind {
	case "down":
		kind = hostpb.PointerKind_POINTER_DOWN
	case "up":
		kind = hostpb.PointerKind_POINTER_UP
	}
	button := int32(message.Button)
	if kind == hostpb.PointerKind_POINTER_MOVE {
		button = -1
	}
	e.control(message.Node, &hostpb.ControlCommand{Command: &hostpb.ControlCommand_Pointer{
		Pointer: &hostpb.PointerCommand{
			X:      int32(message.X),
			Y:      int32(message.Y),
			Button: button,
			Kind:   kind,
		},
	}})
}

func (e *Engine) addNode(message clientMessage) {
	plugin, exists := pluginByKey(e.Catalog, message.Plugin)
	if !exists {
		e.sendError(fmt.Sprintf("unknown plugin %q", message.Plugin))
		return
	}
	id := message.ID
	if id == "" {
		id = randomID()
	}
	node := &Node{
		ID:        id,
		PluginKey: message.Plugin,
		Name:      plugin.Name,
		Kind:      plugin.Kind,
		Status:    "starting",
		plugin:    plugin,
	}

	e.graphMu.Lock()
	graph := e.graph.Load().clone()
	if err := graph.addNode(node); err != nil {
		e.graphMu.Unlock()
		e.sendError(err.Error())
		return
	}
	e.graph.Store(graph)
	e.graphMu.Unlock()

	e.sendNode(node)
	e.sendState()
	go e.startNode(node)
}

func (e *Engine) startNode(node *Node) {
	dir := filepath.Join(e.WorkDir, sanitize(node.ID))
	if err := os.MkdirAll(dir, 0777); err != nil {
		e.failNode(node, err)
		return
	}
	name := containerName(e.ID, node.ID)
	if err := startNodeContainer(name, e.ID, dir, node.plugin); err != nil {
		e.failNode(node, err)
		return
	}
	if node.isRemoved() {
		stopContainer(name)
		return
	}
	startup := node.plugin.Startup
	if startup <= 0 {
		startup = 30 * time.Second
	}
	connection, err := dialNode(dir, startup)
	if err != nil {
		e.failNode(node, err)
		stopContainer(name)
		return
	}
	if err := connection.waitReady(startup); err != nil {
		connection.close()
		e.failNode(node, err)
		stopContainer(name)
		return
	}
	if node.isRemoved() {
		connection.close()
		stopContainer(name)
		return
	}

	node.mu.Lock()
	node.conn = connection
	node.Status = "ready"
	node.Error = ""
	openEditor := node.EditorOpen
	node.mu.Unlock()

	e.sendNode(node)
	e.sendState()
	go connection.readControl(node, e.nodeEvents)
	if openEditor {
		e.sendControlOn(node, connection, editorControl(true))
	}
}

func (e *Engine) failNode(node *Node, err error) {
	if node.isRemoved() {
		return
	}
	node.setStatus("error", err.Error())
	e.sendNode(node)
	e.logContainerFailure(node, err)
	stopContainer(containerName(e.ID, node.ID))
}

// markNodeFailed handles an unexpected connection loss after the node was
// ready. The raw error is usually just "broken pipe"; the container's own
// stderr is far more useful, so keep the container until its logs are read.
func (e *Engine) markNodeFailed(node *Node, cause error) {
	if node.isRemoved() || e.closing.Load() {
		return
	}
	node.mu.Lock()
	if node.failureReported {
		node.mu.Unlock()
		return
	}
	node.failureReported = true
	if node.Status == "ready" {
		node.Status = "offline"
		node.Error = "plugin container disconnected"
	}
	node.mu.Unlock()
	e.sendNode(node)
	go e.reportContainerFailure(node, cause)
}

func (e *Engine) reportContainerFailure(node *Node, cause error) {
	state, hasState := e.logContainerFailure(node, cause)
	if !node.isRemoved() && !e.closing.Load() && hasState && !state.Running {
		switch {
		case state.OOMKilled:
			node.setStatus("error", "plugin container was OOM-killed")
		case state.ExitCode != 0:
			node.setStatus("error", fmt.Sprintf("plugin container exited with code %d", state.ExitCode))
		default:
			node.setStatus("offline", "plugin container exited")
		}
		e.sendNode(node)
	}
	stopContainer(containerName(e.ID, node.ID))
}

func (e *Engine) logContainerFailure(node *Node, cause error) (containerState, bool) {
	name := containerName(e.ID, node.ID)
	log.Printf("session %s node %s (%s): plugin container failed: %v", e.ID, node.ID, node.Name, cause)

	state, stateErr := inspectContainer(name)
	if stateErr != nil {
		log.Printf("session %s node %s (%s): cannot inspect container: %v", e.ID, node.ID, node.Name, stateErr)
	} else if state.Error != "" {
		log.Printf("session %s node %s (%s): container status=%s exit=%d oomKilled=%t error=%q",
			e.ID, node.ID, node.Name, state.Status, state.ExitCode, state.OOMKilled, state.Error)
	} else {
		log.Printf("session %s node %s (%s): container status=%s exit=%d oomKilled=%t",
			e.ID, node.ID, node.Name, state.Status, state.ExitCode, state.OOMKilled)
	}

	output, outputErr := containerOutput(name)
	if outputErr != nil {
		log.Printf("session %s node %s (%s): cannot read container output: %v", e.ID, node.ID, node.Name, outputErr)
	} else if strings.TrimSpace(output) != "" {
		for _, line := range strings.Split(strings.TrimRight(output, "\n"), "\n") {
			log.Printf("session %s node %s (%s) | %s", e.ID, node.ID, node.Name, line)
		}
	}

	if stateErr != nil {
		return containerState{}, false
	}
	return state, true
}

func (e *Engine) removeNode(id string) {
	e.graphMu.Lock()
	graph := e.graph.Load().clone()
	node, exists := graph.ByID[id]
	if exists {
		graph.removeNode(id)
		e.graph.Store(graph)
	}
	e.graphMu.Unlock()
	if !exists {
		return
	}

	node.mu.Lock()
	node.removed = true
	connection := node.conn
	node.conn = nil
	node.mu.Unlock()
	if connection != nil {
		connection.close()
	}

	go func() {
		stopContainer(containerName(e.ID, id))
		os.RemoveAll(filepath.Join(e.WorkDir, sanitize(id)))
	}()
	e.sendState()
}

func (e *Engine) connectNodes(from, to string) {
	e.graphMu.Lock()
	graph := e.graph.Load().clone()
	err := graph.connect(from, to)
	if err == nil {
		e.graph.Store(graph)
	}
	e.graphMu.Unlock()
	if err != nil {
		e.sendError(err.Error())
		return
	}
	e.sendState()
}

func (e *Engine) disconnectNodes(from, to string) {
	e.graphMu.Lock()
	graph := e.graph.Load().clone()
	graph.disconnect(from, to)
	e.graph.Store(graph)
	e.graphMu.Unlock()
	e.sendState()
}

func (e *Engine) editor(nodeID string, open bool) {
	node := e.node(nodeID)
	if node == nil {
		return
	}
	node.mu.Lock()
	node.EditorOpen = open
	connection := node.conn
	node.mu.Unlock()
	e.sendControlOn(node, connection, editorControl(open))
	e.sendNode(node)
}

func editorControl(open bool) *hostpb.ControlCommand {
	return &hostpb.ControlCommand{Command: &hostpb.ControlCommand_Editor{
		Editor: &hostpb.EditorCommand{Open: open},
	}}
}

func (e *Engine) control(nodeID string, command *hostpb.ControlCommand) {
	node := e.node(nodeID)
	if node == nil {
		return
	}
	e.sendControlOn(node, node.connection(), command)
}

func (e *Engine) sendControlOn(node *Node, connection *nodeConnection, command *hostpb.ControlCommand) bool {
	if connection == nil {
		return false
	}
	if err := connection.send(command); err != nil {
		e.markNodeFailed(node, err)
		return false
	}
	return true
}

func (e *Engine) node(id string) *Node {
	graph := e.graph.Load()
	if graph == nil {
		return nil
	}
	return graph.ByID[id]
}

func (e *Engine) shutdown() {
	e.closing.Store(true)
	graph := e.graph.Load()
	if graph != nil {
		for _, node := range graph.Nodes {
			node.mu.Lock()
			connection := node.conn
			node.conn = nil
			node.mu.Unlock()
			if connection != nil {
				connection.close()
			}
		}
	}
	cleanupSession(e.ID)
	_ = e.conn.Close()
}

func (n *Node) state() nodeState {
	n.mu.Lock()
	defer n.mu.Unlock()
	return nodeState{
		ID:     n.ID,
		Plugin: n.PluginKey,
		Name:   n.Name,
		Kind:   n.Kind,
		Status: n.Status,
		Error:  n.Error,
		Editor: n.EditorOpen,
		Width:  n.Width,
		Height: n.Height,
	}
}

func (n *Node) setStatus(status, message string) {
	n.mu.Lock()
	n.Status = status
	n.Error = message
	n.mu.Unlock()
}

func (n *Node) readyConnection() *nodeConnection {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.Status != "ready" {
		return nil
	}
	return n.conn
}

func (n *Node) connection() *nodeConnection {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.conn
}

func (n *Node) isRemoved() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.removed
}

func randomID() string {
	buffer := make([]byte, 4)
	if _, err := rand.Read(buffer); err != nil {
		return fmt.Sprintf("n%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buffer)
}

func containerName(session, node string) string {
	return "vst-demo-" + sanitize(session) + "-" + sanitize(node)
}

func sanitize(value string) string {
	var builder strings.Builder
	for _, character := range value {
		if (character >= 'a' && character <= 'z') ||
			(character >= 'A' && character <= 'Z') ||
			(character >= '0' && character <= '9') ||
			character == '-' || character == '_' {
			builder.WriteRune(character)
		}
	}
	result := builder.String()
	if len(result) > 40 {
		result = result[:40]
	}
	if result == "" {
		return "node"
	}
	return result
}
