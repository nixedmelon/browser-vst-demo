package worker

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"strconv"
	"sync"
	"time"
	"vst-browser-demo/internal/tunnel"

	"github.com/gorilla/websocket"
)

type workerMessage = tunnel.Message

type workerState string

const (
	workerStarting workerState = "starting"
	workerReady    workerState = "ready"
	workerLeasing  workerState = "leasing"
	workerLeased   workerState = "leased"
	workerStopping workerState = "stopping"
	workerFailed   workerState = "failed"
	workerClosed   workerState = "closed"
)

const (
	keepaliveInterval = 10 * time.Second
	keepaliveTimeout  = 30 * time.Second
	writeTimeout      = 15 * time.Second
	startLeaseTimeout = 30 * time.Second
	endSessionTimeout = 10 * time.Second
)

type Detail struct {
	ID             string     `json:"id"`
	State          string     `json:"state"`
	Instance       string     `json:"instance,omitempty"`
	Zone           string     `json:"zone,omitempty"`
	Version        string     `json:"version,omitempty"`
	Catalog        string     `json:"catalog,omitempty"`
	ConnectedAt    time.Time  `json:"connected_at"`
	StateChangedAt time.Time  `json:"state_changed_at"`
	IdleSince      *time.Time `json:"idle_since,omitempty"`
}

type MessageEvent struct {
	op    string
	err   error
	lease string
}

type SnapshotResult struct {
	Data []byte
	Err  error
}

type stateRequest struct {
	op     string
	result chan SnapshotResult
	done   chan struct{}
	once   sync.Once
}

func (request *stateRequest) complete(result SnapshotResult) {
	request.once.Do(func() {
		request.result <- result
		close(request.done)
	})
}

type Connection struct {
	pool *Pool

	ws     *websocket.Conn
	reader net.Conn
	writer net.Conn

	writeMu sync.Mutex
	mu      sync.Mutex

	dead bool

	id       string
	instance string
	zone     string
	version  string
	catalog  string

	closedOnce sync.Once

	connectedAt time.Time
	changedAt   time.Time
	idleSince   time.Time
	state       workerState
	lease       string

	commandResultChan chan MessageEvent
	stateOp           *stateRequest
	closedChan        chan struct{}
	binaryChan        chan []byte
	writerDone        chan struct{}
	overflowOnce      *sync.Once

	keepaliveOnce     sync.Once
	keepaliveStopChan chan struct{}
	keepAliveStop     sync.Once
}

func NewConnection(pool *Pool, ws *websocket.Conn) *Connection {
	now := time.Now()
	connection := &Connection{
		pool:              pool,
		ws:                ws,
		connectedAt:       now,
		changedAt:         now,
		idleSince:         now,
		binaryChan:        make(chan []byte, 32),
		commandResultChan: make(chan MessageEvent, 1),
		closedChan:        make(chan struct{}),
		writerDone:        make(chan struct{}),
		keepaliveStopChan: make(chan struct{}),
		overflowOnce:      new(sync.Once),
		state:             workerStarting,
	}
	_ = ws.SetReadDeadline(now.Add(workerRegistrationTimeout))
	connection.startSocketReadLoop()
	return connection
}

func (connection *Connection) sendJSON(value workerMessage) error {
	connection.writeMu.Lock()
	defer connection.writeMu.Unlock()
	_ = connection.ws.SetWriteDeadline(time.Now().Add(writeTimeout))
	return connection.ws.WriteJSON(value)
}

func (connection *Connection) SendBinary(payload []byte) error {
	connection.writeMu.Lock()
	defer connection.writeMu.Unlock()
	_ = connection.ws.SetWriteDeadline(time.Now().Add(writeTimeout))
	return connection.ws.WriteMessage(websocket.BinaryMessage, payload)
}

func (connection *Connection) sendPing() error {
	connection.writeMu.Lock()
	defer connection.writeMu.Unlock()
	return connection.ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeTimeout))
}

func (connection *Connection) startKeepalive() {

	_ = connection.extendReadDeadline()

	connection.ws.SetPongHandler(func(string) error {
		return connection.extendReadDeadline()
	})

	connection.keepaliveOnce.Do(func() {
		go func() {
			ticker := time.NewTicker(keepaliveInterval)
			defer ticker.Stop()
			for {
				select {
				case <-ticker.C:
					if err := connection.sendPing(); err != nil {
						connection.close()
						return
					}
				case <-connection.keepaliveStopChan:
					return
				}
			}
		}()
	})
}

func (connection *Connection) stopKeepalive() {
	connection.keepAliveStop.Do(func() {
		close(connection.keepaliveStopChan)
	})
}

func (connection *Connection) extendReadDeadline() error {
	return connection.ws.SetReadDeadline(time.Now().Add(keepaliveTimeout))
}

func (connection *Connection) acceptLease(lease string) bool {
	connection.mu.Lock()
	defer connection.mu.Unlock()
	return lease != "" && connection.lease == lease
}

func (connection *Connection) deliverCommandResult(message workerMessage) {
	result := MessageEvent{
		op:    message.Op,
		lease: message.Lease,
	}
	if message.Error != "" {
		result.err = errors.New(message.Error)
	}

	select {
	case connection.commandResultChan <- result:
	case <-connection.closedChan:
	default:
		connection.close()
	}
}

func (connection *Connection) deliverStateResult(message workerMessage) {
	connection.mu.Lock()
	request := connection.stateOp
	lease := connection.lease
	if request == nil || lease == "" || message.Lease != lease || message.Op != request.op {
		connection.mu.Unlock()
		return
	}
	connection.stateOp = nil
	connection.mu.Unlock()

	result := SnapshotResult{
		Data: append([]byte(nil), message.Data...),
	}
	if message.Error != "" {
		result.Err = errors.New(message.Error)
	}
	request.complete(result)
}

func (connection *Connection) clearState(request *stateRequest) bool {
	connection.mu.Lock()
	defer connection.mu.Unlock()
	if connection.stateOp != request {
		return false
	}
	connection.stateOp = nil
	return true
}

func (connection *Connection) startSocketReadLoop() {
	defer func() {
		connection.close()
	}()

	go func() {
		defer close(connection.writerDone)
		for {
			connection.mu.Lock()
			binaryChan := connection.binaryChan
			writer := connection.writer
			connection.mu.Unlock()

			select {
			case data, ok := <-binaryChan:
				if !ok {
					continue
				}
				if writer != nil {
					_, _ = writer.Write(data)
				}
			case <-connection.closedChan:
				return
			}
		}
	}()

	for {
		kind, payload, err := connection.ws.ReadMessage()

		if err != nil {
			return
		}

		if kind == websocket.BinaryMessage {
			connection.mu.Lock()
			if connection.lease != "" && connection.writer != nil {
				select {
				case connection.binaryChan <- payload:
				default:
					connection.overflowOnce.Do(func() {
						go func() {
							_ = connection.EndSession(context.Background())
						}()
					})
				}
			}
			connection.mu.Unlock()
			continue
		}

		var message workerMessage
		//TODO
		if err := json.Unmarshal(payload, &message); err != nil {
			continue
		}

		switch message.Op {
		case tunnel.OpRegister:
			id := message.Worker

			connection.mu.Lock()
			connection.id = id
			connection.instance = message.Instance
			connection.zone = message.Zone
			connection.version = message.Version
			connection.catalog = message.Catalog
			connection.mu.Unlock()

			if err := connection.pool.register(connection, id); err != nil {
				return
			}

			if err := connection.sendJSON(workerMessage{Op: tunnel.OpRegistered, Worker: id}); err != nil {
				return
			}

			connection.startKeepalive()

			connection.mu.Lock()
			connection.state = workerReady
			connection.changedAt = time.Now()
			connection.idleSince = connection.changedAt
			connection.mu.Unlock()
			connection.pool.signal()

		case tunnel.OpStopped, tunnel.OpStarted:
			connection.deliverCommandResult(message)
		case tunnel.OpSnapshotDone, tunnel.OpRestoreDone:
			connection.deliverStateResult(message)
		case tunnel.OpStartFailed, tunnel.OpError:
			connection.deliverCommandResult(message)
			connection.close()
		case tunnel.OpEngineExit:
			if connection.acceptLease(message.Lease) {
				connection.close()
			}
		}
	}
}

func (connection *Connection) closeAndCreateBinaryChannel() {
	previous := connection.binaryChan
	connection.binaryChan = make(chan []byte, 32)
	if previous != nil {
		close(previous)
	}
}

func (connection *Connection) StartLease(ctx context.Context) (net.Conn, error) {
	connection.mu.Lock()
	workerID := connection.id
	if connection.state != workerReady {
		state := connection.state
		connection.mu.Unlock()
		return nil, fmt.Errorf("worker %s is %s", workerID, state)
	}

	lease := strconv.FormatUint(connection.pool.leaseSeq.Add(1), 10)
	connection.lease = lease
	connection.state = workerLeasing
	connection.overflowOnce = new(sync.Once)
	connection.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, startLeaseTimeout)
	defer cancel()

	if err := connection.sendJSON(workerMessage{Op: tunnel.OpStart, Lease: lease}); err != nil {
		connection.cleanupSession(err)
		return nil, err
	}

	select {
	case response := <-connection.commandResultChan:
		if connection.acceptLease(response.lease) {
			if response.op == tunnel.OpStarted && response.err == nil {
				connection.mu.Lock()
				if connection.dead || connection.state != workerLeasing || connection.lease != lease {
					state := connection.state
					connection.mu.Unlock()
					connection.close()
					return nil, fmt.Errorf("worker %s is %s while starting lease %s", workerID, state, lease)
				}
				reader, writer := net.Pipe()
				connection.reader = reader
				connection.writer = writer
				connection.closeAndCreateBinaryChannel()
				connection.idleSince = time.Time{}
				connection.changedAt = time.Now()
				connection.state = workerLeased
				connection.mu.Unlock()
				return reader, nil
			}
		}
		connection.close()
		return nil, fmt.Errorf("worker %s start failed: expected %s for lease %s, got op=%s lease=%s err=%v", workerID, tunnel.OpStarted, lease, response.op, response.lease, response.err)
	case <-ctx.Done():
		connection.cleanupSession(ctx.Err())
		return nil, fmt.Errorf("worker %s start lease %s: %w", workerID, lease, ctx.Err())
	case <-connection.closedChan:
		return nil, fmt.Errorf("worker %s closed while starting lease %s", workerID, lease)
	}
}

func (connection *Connection) Suspend() {
	connection.mu.Lock()
	connection.closePipes()
	connection.mu.Unlock()
}

func (connection *Connection) Resume() (net.Conn, error) {
	connection.mu.Lock()
	if connection.state != workerLeased {
		state := connection.state
		connection.mu.Unlock()
		return nil, fmt.Errorf("worker %s is %s", connection.id, state)
	}

	connection.closePipes()
	reader, writer := net.Pipe()
	connection.reader = reader
	connection.writer = writer
	connection.closeAndCreateBinaryChannel()
	connection.mu.Unlock()
	return reader, nil
}

func (connection *Connection) EndSession(ctx context.Context) error {
	connection.mu.Lock()
	workerID := connection.id
	if connection.state != workerLeased {
		state := connection.state
		connection.mu.Unlock()
		return fmt.Errorf("worker %s is %s", workerID, state)
	}

	lease := connection.lease
	if lease == "" {
		connection.mu.Unlock()
		return fmt.Errorf("worker %s has no active lease", workerID)
	}

	connection.state = workerStopping
	connection.changedAt = time.Now()
	connection.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, endSessionTimeout)
	defer cancel()

	if err := connection.sendJSON(workerMessage{Op: tunnel.OpStop, Lease: lease}); err != nil {
		connection.cleanupSession(err)
		return err
	}

	select {
	case response := <-connection.commandResultChan:
		if connection.acceptLease(response.lease) {
			if response.op == tunnel.OpStopped && response.err == nil {
				connection.cleanupSession(nil)
				return nil
			}
		}
		connection.close()
		return fmt.Errorf("worker %s stop failed: expected %s for lease %s, got op=%s lease=%s err=%v", workerID, tunnel.OpStopped, lease, response.op, response.lease, response.err)
	case <-ctx.Done():
		connection.cleanupSession(ctx.Err())
		return fmt.Errorf("worker %s stop lease %s: %w", workerID, lease, ctx.Err())
	case <-connection.closedChan:
		return fmt.Errorf("worker %s closed while stopping lease %s", workerID, lease)
	}
}

func (connection *Connection) Snapshot(ctx context.Context) (<-chan SnapshotResult, error) {
	return connection.requestState(ctx, tunnel.OpSnapshot, tunnel.OpSnapshotDone, nil)
}

func (connection *Connection) Restore(ctx context.Context, data []byte) (<-chan SnapshotResult, error) {
	if len(data) == 0 {
		return nil, errors.New("snapshot data is empty")
	}
	return connection.requestState(ctx, tunnel.OpRestore, tunnel.OpRestoreDone, data)
}

func (connection *Connection) requestState(ctx context.Context, op, doneOp string, data []byte) (<-chan SnapshotResult, error) {
	connection.mu.Lock()
	workerID := connection.id
	if connection.dead || connection.state != workerLeased || connection.lease == "" {
		state := connection.state
		connection.mu.Unlock()
		return nil, fmt.Errorf("worker %s is %s", workerID, state)
	}
	if connection.stateOp != nil {
		connection.mu.Unlock()
		return nil, errors.New("state operation already in progress")
	}
	if err := ctx.Err(); err != nil {
		connection.mu.Unlock()
		return nil, err
	}

	lease := connection.lease
	request := &stateRequest{
		op:     doneOp,
		result: make(chan SnapshotResult, 1),
		done:   make(chan struct{}),
	}
	connection.stateOp = request
	connection.mu.Unlock()

	if err := connection.sendJSON(workerMessage{Op: op, Lease: lease, Data: data}); err != nil {
		connection.clearState(request)
		return nil, err
	}

	go func() {
		select {
		case <-ctx.Done():
			if connection.clearState(request) {
				request.complete(SnapshotResult{Err: ctx.Err()})
			}
		case <-connection.closedChan:
			if connection.clearState(request) {
				request.complete(SnapshotResult{Err: errors.New("worker connection closed")})
			}
		case <-request.done:
		}
	}()

	return request.result, nil
}

func (connection *Connection) closePipes() {
	if connection.reader != nil {
		_ = connection.reader.Close()
	}
	if connection.writer != nil {
		_ = connection.writer.Close()
	}
	connection.reader = nil
	connection.writer = nil
}

func (connection *Connection) cleanupSession(err error) {
	connection.mu.Lock()
	if connection.dead {
		connection.mu.Unlock()
		return
	}

	connection.lease = ""
	connection.overflowOnce = new(sync.Once)
	connection.closePipes()
	stateOp := connection.stateOp
	connection.stateOp = nil

	now := time.Now()
	connection.changedAt = now
	if err != nil {
		connection.state = workerFailed
		connection.idleSince = time.Time{}
	} else {
		connection.state = workerReady
		connection.idleSince = now
	}
	connection.mu.Unlock()

	if stateOp != nil {
		stateOp.complete(SnapshotResult{Err: errors.New("worker lease ended")})
	}

	if err != nil {
		connection.close()
		return
	}

	connection.pool.signal()
}

func (connection *Connection) close() {
	connection.closedOnce.Do(func() {
		connection.mu.Lock()
		connection.stopKeepalive()
		connection.state = workerClosed
		connection.dead = true
		connection.lease = ""
		connection.changedAt = time.Time{}
		connection.idleSince = time.Time{}
		connection.closePipes()
		stateOp := connection.stateOp
		connection.stateOp = nil
		connection.mu.Unlock()
		if stateOp != nil {
			stateOp.complete(SnapshotResult{Err: errors.New("worker connection closed")})
		}
		close(connection.closedChan)
		<-connection.writerDone
		_ = connection.ws.Close()
		connection.pool.remove(connection)
	})
}

func (connection *Connection) info() Detail {
	connection.mu.Lock()
	defer connection.mu.Unlock()
	info := Detail{
		ID:             connection.id,
		State:          string(connection.state),
		Instance:       connection.instance,
		Zone:           connection.zone,
		Version:        connection.version,
		Catalog:        connection.catalog,
		ConnectedAt:    connection.connectedAt,
		StateChangedAt: connection.changedAt,
	}
	if !connection.idleSince.IsZero() {
		idleSince := connection.idleSince
		info.IdleSince = &idleSince
	}
	return info
}
