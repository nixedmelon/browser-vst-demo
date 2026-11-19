package engine

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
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

	"vst-browser-demo/internal/config"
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

type addedNodeMessage struct {
	Op        string `json:"op"`
	RequestID string `json:"request_id,omitempty"`
	ID        string `json:"id,omitempty"`
	Error     string `json:"error,omitempty"`
}

type snapshotNode struct {
	ID         string `json:"id"`
	Plugin     string `json:"plugin"`
	State      []byte `json:"state,omitempty"`
	StateError string `json:"state_error,omitempty"`
}

const snapshotVersion = 1

type snapshotMessage struct {
	Op        string         `json:"op"`
	Version   int            `json:"version"`
	RequestID string         `json:"request_id,omitempty"`
	Nodes     []snapshotNode `json:"nodes"`
	Edges     []Edge         `json:"edges"`
	Error     string         `json:"error,omitempty"`
}

type restoreResultMessage struct {
	Op        string `json:"op"`
	RequestID string `json:"request_id,omitempty"`
	OK        bool   `json:"ok"`
	Error     string `json:"error,omitempty"`
}

type clientMessage struct {
	Op        string         `json:"op"`
	Version   int            `json:"version,omitempty"`
	RequestID string         `json:"request_id,omitempty"`
	ID        string         `json:"id"`
	Plugin    string         `json:"plugin"`
	From      string         `json:"from"`
	To        string         `json:"to"`
	Node      string         `json:"node"`
	Key       int            `json:"key"`
	Velocity  float64        `json:"velocity"`
	Open      bool           `json:"open"`
	X         int            `json:"x"`
	Y         int            `json:"y"`
	Button    int            `json:"button"`
	Kind      string         `json:"kind"`
	Delta     int            `json:"delta"`
	Keysym    uint32         `json:"keysym"`
	Down      bool           `json:"down"`
	Param     uint32         `json:"param"`
	Value     float64        `json:"value"`
	Nodes     []snapshotNode `json:"nodes"`
	Edges     []Edge         `json:"edges"`
}

type Engine struct {
	ID        string
	WorkDir   string
	Catalog   []Plugin
	HostImage string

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

	stateOpMu    sync.Mutex
	stateMu      sync.Mutex
	stateWaiters map[string]chan stateResult
}

type stateResult struct {
	data []byte
	err  error
}

func Run(cfg config.Engine) error {
	workDir, err := os.MkdirTemp("", "vst-demo-"+cfg.ID+"-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(workDir)

	listener, err := net.Listen("unix", cfg.Socket)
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
		ID:           cfg.ID,
		WorkDir:      workDir,
		HostImage:    cfg.HostImage,
		events:       make(map[string][]*hostpb.AudioEvent),
		out:          make(chan proto.Frame, 1024),
		conn:         connection,
		nodeEvents:   make(chan nodeEvent, 64),
		ctx:          ctx,
		stateWaiters: make(map[string]chan stateResult),
	}
	engine.graph.Store(newGraph())

	go engine.writer()
	go engine.eventLoop(ctx)

	catalogContext, catalogCancel := context.WithTimeout(ctx, 20*time.Second)
	catalog, err := LoadCatalog(catalogContext, cfg.CatalogFile)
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
	if !e.isCurrent(node) {
		return
	}
	e.sendJSON(nodeMessage{Op: "node", nodeState: node.state()}, true)
}

func (e *Engine) sendAddedNode(requestID, id, message string) {
	e.sendJSON(addedNodeMessage{Op: "added_node", RequestID: requestID, ID: id, Error: message}, true)
}

// isCurrent reports whether node is still part of the live graph. Retired
// nodes can still produce events while their containers wind down; those
// events must not resurrect them in the client.
func (e *Engine) isCurrent(node *Node) bool {
	if node == nil || node.isRemoved() {
		return false
	}
	graph := e.graph.Load()
	if graph == nil {
		return false
	}
	return graph.ByID[node.ID] == node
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
		if !e.isCurrent(event.node) || e.closing.Load() {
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
	if !e.isCurrent(event.node) {
		return
	}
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
	case *hostpb.Event_StateSaved:
		e.deliverState(event.node.ID, append([]byte(nil), payload.StateSaved.Data...), nil)
	case *hostpb.Event_StateLoaded:
		if payload.StateLoaded.Ok {
			e.deliverState(event.node.ID, nil, nil)
		} else {
			message := payload.StateLoaded.Error
			if message == "" {
				message = "plugin rejected state load"
			}
			e.deliverState(event.node.ID, nil, errors.New(message))
		}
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
	case "sync":
		e.syncClient()
	case "snapshot":
		e.snapshot(message.RequestID)
	case "restore":
		e.restore(message.RequestID, message.Version, message.Nodes, message.Edges)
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
	case "repaint":
		e.repaint(message.Node)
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

func (e *Engine) syncClient() {
	e.sendJSON(catalogMessage{Op: "catalog", Plugins: e.Catalog}, true)
	e.sendState()
	graph := e.graph.Load()
	if graph == nil {
		return
	}
	for _, node := range graph.Nodes {
		node.mu.Lock()
		parameters := append([]Parameter(nil), node.Parameters...)
		nodeID := node.ID
		node.mu.Unlock()
		e.sendJSON(parametersMessage{Op: "parameters", Node: nodeID, Parameters: parameters}, true)
	}
}

func (e *Engine) snapshot(requestID string) {
	e.stateOpMu.Lock()
	defer e.stateOpMu.Unlock()

	graph := e.graph.Load()
	if graph == nil || e.closing.Load() {
		e.sendJSON(snapshotMessage{
			Op:        "snapshot",
			Version:   snapshotVersion,
			RequestID: requestID,
			Error:     "graph is not ready",
		}, true)
		return
	}

	nodes := make([]snapshotNode, 0, len(graph.Nodes))
	for _, node := range graph.Nodes {
		if !node.isReady() {
			e.sendJSON(snapshotMessage{
				Op:        "snapshot",
				Version:   snapshotVersion,
				RequestID: requestID,
				Error:     fmt.Sprintf("node %s is not ready", node.ID),
			}, true)
			return
		}
		saved := snapshotNode{ID: node.ID, Plugin: node.PluginKey}
		state, err := e.requestState(node, &hostpb.ControlCommand{
			Command: &hostpb.ControlCommand_SaveState{SaveState: &hostpb.SaveState{}},
		})
		if err != nil {
			saved.StateError = err.Error()
			log.Printf("session %s node %s (%s): state save failed: %v", e.ID, node.ID, node.Name, err)
		} else {
			saved.State = state
		}
		nodes = append(nodes, saved)
	}

	e.sendJSON(snapshotMessage{
		Op:        "snapshot",
		Version:   snapshotVersion,
		RequestID: requestID,
		Nodes:     nodes,
		Edges:     graph.Edges,
	}, true)
}

type restorePlanNode struct {
	node  *Node
	state []byte
}

type restorePlan struct {
	graph *Graph
	nodes []restorePlanNode
}

// restore replaces the live graph with a snapshot. The replacement graph is
// validated and built first; only then are the old nodes retired. Restored
// nodes receive fresh IDs, so cleanup of the old containers/workdirs cannot
// collide with the new ones.
func (e *Engine) restore(requestID string, version int, nodes []snapshotNode, edges []Edge) {
	e.stateOpMu.Lock()
	defer e.stateOpMu.Unlock()

	current := e.graph.Load()
	if current == nil {
		e.sendJSON(restoreResultMessage{Op: "restore_result", RequestID: requestID, Error: "engine graph is not ready"}, true)
		return
	}

	plan, err := e.planRestore(version, nodes, edges, current)
	if err != nil {
		e.sendJSON(restoreResultMessage{Op: "restore_result", RequestID: requestID, Error: err.Error()}, true)
		return
	}

	retired := e.replaceGraphForRestore(plan)
	e.cleanupRetiredNodes(retired)
	e.sendState()

	for _, planned := range plan.nodes {
		node := planned.node
		e.startNode(node)
		if !node.isReady() {
			e.sendJSON(restoreResultMessage{
				Op:        "restore_result",
				RequestID: requestID,
				Error:     fmt.Sprintf("node %s failed to start", node.ID),
			}, true)
			return
		}
		if len(planned.state) > 0 {
			if _, err := e.requestState(node, &hostpb.ControlCommand{
				Command: &hostpb.ControlCommand_LoadState{LoadState: &hostpb.LoadState{Data: planned.state}},
			}); err != nil {
				log.Printf("session %s node %s (%s): state load failed: %v", e.ID, node.ID, node.Name, err)
			}
		}
	}

	e.sendState()
	e.sendJSON(restoreResultMessage{Op: "restore_result", RequestID: requestID, OK: true}, true)
}

func (e *Engine) planRestore(version int, nodes []snapshotNode, edges []Edge, current *Graph) (*restorePlan, error) {
	if version != snapshotVersion {
		return nil, fmt.Errorf("unsupported snapshot version %d", version)
	}

	plan := &restorePlan{graph: newGraph()}
	idMap := make(map[string]string, len(nodes))
	seen := make(map[string]struct{}, len(nodes))
	reserved := make(map[string]struct{}, len(nodes)+len(current.Nodes))
	for _, node := range current.Nodes {
		reserved[node.ID] = struct{}{}
	}

	for _, saved := range nodes {
		if saved.ID == "" {
			return nil, errors.New("snapshot contains an empty node id")
		}
		if _, exists := seen[saved.ID]; exists {
			return nil, fmt.Errorf("snapshot contains duplicate node id %q", saved.ID)
		}
		seen[saved.ID] = struct{}{}

		plugin, exists := pluginByKey(e.Catalog, saved.Plugin)
		if !exists {
			return nil, fmt.Errorf("unknown plugin %q", saved.Plugin)
		}

		id := restoreNodeID()
		for {
			if _, exists := reserved[id]; !exists {
				break
			}
			id = restoreNodeID()
		}
		reserved[id] = struct{}{}
		idMap[saved.ID] = id

		node := &Node{
			ID:        id,
			PluginKey: saved.Plugin,
			Name:      plugin.Name,
			Kind:      plugin.Kind,
			Status:    "starting",
			plugin:    plugin,
		}
		if err := plan.graph.addNode(node); err != nil {
			return nil, err
		}
		plan.nodes = append(plan.nodes, restorePlanNode{node: node, state: saved.State})
	}

	for _, edge := range edges {
		from, ok := idMap[edge.From]
		if !ok {
			return nil, fmt.Errorf("cannot restore edge %s -> %s: unknown node %q", edge.From, edge.To, edge.From)
		}
		to, ok := idMap[edge.To]
		if !ok {
			return nil, fmt.Errorf("cannot restore edge %s -> %s: unknown node %q", edge.From, edge.To, edge.To)
		}
		if err := plan.graph.connect(from, to); err != nil {
			return nil, fmt.Errorf("cannot restore edge %s -> %s: %v", edge.From, edge.To, err)
		}
	}

	return plan, nil
}

func (e *Engine) replaceGraphForRestore(plan *restorePlan) []*Node {
	e.graphMu.Lock()
	current := e.graph.Load()
	e.graph.Store(plan.graph)
	e.graphMu.Unlock()

	if current == nil {
		return nil
	}

	retired := append([]*Node(nil), current.Nodes...)
	for _, node := range retired {
		node.mu.Lock()
		node.removed = true
		connection := node.conn
		node.conn = nil
		node.mu.Unlock()
		if connection != nil {
			connection.close()
		}
	}

	e.eventsMu.Lock()
	for _, node := range retired {
		delete(e.events, node.ID)
	}
	e.eventsMu.Unlock()

	return retired
}

func (e *Engine) cleanupRetiredNodes(nodes []*Node) {
	for _, node := range nodes {
		id := node.ID
		go func() {
			stopContainer(containerName(e.ID, id))
			os.RemoveAll(filepath.Join(e.WorkDir, sanitize(id)))
		}()
	}
}

func restoreNodeID() string {
	var buffer [16]byte
	if _, err := rand.Read(buffer[:]); err != nil {
		return randomID()
	}
	return hex.EncodeToString(buffer[:])
}

func (n *Node) isReady() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.Status == "ready" && n.conn != nil
}

func (e *Engine) requestState(node *Node, command *hostpb.ControlCommand) ([]byte, error) {
	waiter := make(chan stateResult, 1)
	e.stateMu.Lock()
	if _, exists := e.stateWaiters[node.ID]; exists {
		e.stateMu.Unlock()
		return nil, errors.New("state request already pending")
	}
	e.stateWaiters[node.ID] = waiter
	e.stateMu.Unlock()
	defer func() {
		e.stateMu.Lock()
		delete(e.stateWaiters, node.ID)
		e.stateMu.Unlock()
	}()

	connection := node.readyConnection()
	if connection == nil {
		return nil, fmt.Errorf("node %s is not ready", node.ID)
	}
	if !e.sendControlOn(node, connection, command) {
		return nil, fmt.Errorf("cannot send state request to node %s", node.ID)
	}

	select {
	case result := <-waiter:
		return result.data, result.err
	case <-time.After(30 * time.Second):
		return nil, fmt.Errorf("state request for node %s timed out", node.ID)
	}
}

func (e *Engine) deliverState(nodeID string, data []byte, err error) {
	e.stateMu.Lock()
	waiter := e.stateWaiters[nodeID]
	e.stateMu.Unlock()
	if waiter == nil {
		return
	}
	select {
	case waiter <- stateResult{data: data, err: err}:
	default:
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
	node, err := e.insertNode(message.Plugin)
	if err != nil {
		e.sendAddedNode(message.RequestID, "", err.Error())
		return
	}
	e.sendAddedNode(message.RequestID, node.ID, "")
	go e.startNode(node)
}

// insertNode lets the engine choose the node ID. The client never supplies one;
// it receives the assigned ID in the add acknowledgment.
func (e *Engine) insertNode(pluginKey string) (*Node, error) {
	plugin, exists := pluginByKey(e.Catalog, pluginKey)
	if !exists {
		return nil, fmt.Errorf("unknown plugin %q", pluginKey)
	}

	for attempt := 0; attempt < 32; attempt++ {
		node := &Node{
			ID:        randomID(),
			PluginKey: pluginKey,
			Name:      plugin.Name,
			Kind:      plugin.Kind,
			Status:    "starting",
			plugin:    plugin,
		}

		e.graphMu.Lock()
		current := e.graph.Load()
		if current == nil {
			e.graphMu.Unlock()
			return nil, errors.New("engine graph is not ready")
		}
		graph := current.clone()
		err := graph.addNode(node)
		if err == nil {
			e.graph.Store(graph)
		}
		e.graphMu.Unlock()

		if errors.Is(err, ErrNodeExists) {
			continue
		}
		if err != nil {
			return nil, err
		}

		e.sendNode(node)
		e.sendState()
		return node, nil
	}

	return nil, errors.New("cannot allocate a unique node id")
}

func (e *Engine) startNode(node *Node) {
	startedAt := time.Now()
	dir := filepath.Join(e.WorkDir, sanitize(node.ID))
	if err := os.MkdirAll(dir, 0777); err != nil {
		e.failNode(node, err)
		return
	}
	name := containerName(e.ID, node.ID)
	if err := startNodeContainer(name, e.ID, dir, node.plugin, e.HostImage); err != nil {
		e.failNode(node, err)
		return
	}
	if !e.isCurrent(node) {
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
	if !e.isCurrent(node) {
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

	if !e.isCurrent(node) {
		node.mu.Lock()
		if node.conn == connection {
			node.conn = nil
		}
		node.mu.Unlock()
		connection.close()
		stopContainer(name)
		return
	}

	log.Printf("session %s node %s (%s) ready in %s", e.ID, node.ID, node.Name, time.Since(startedAt))
	e.sendNode(node)
	e.sendState()
	go connection.readControl(node, e.nodeEvents)
	if openEditor {
		e.sendControlOn(node, connection, editorControl(true))
	}
}

func (e *Engine) failNode(node *Node, err error) {
	if !e.isCurrent(node) {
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
	if !e.isCurrent(node) || e.closing.Load() {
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

func (e *Engine) repaint(nodeID string) {
	e.control(nodeID, &hostpb.ControlCommand{Command: &hostpb.ControlCommand_Repaint{
		Repaint: &hostpb.Repaint{},
	}})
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
