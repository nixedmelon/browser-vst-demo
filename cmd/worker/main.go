package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"

	"vst-browser-demo/internal/config"
	"vst-browser-demo/internal/proto"
	"vst-browser-demo/internal/tunnel"
)

type workerMessage = tunnel.Message

const (
	workerWriteTimeout        = 15 * time.Second
	workerReadTimeout         = 45 * time.Second
	snapshotTimeout           = 60 * time.Second
	restoreTimeout            = 3 * time.Minute
	hibernationReconnectDelay = 10 * time.Second
)

type worker struct {
	id string
	ws *websocket.Conn

	writeMu       sync.Mutex
	engineWriteMu sync.Mutex
	mu            sync.Mutex
	opMu          sync.Mutex
	cmd           *exec.Cmd
	conn          net.Conn
	dir           string
	session       string
	lease         string
	evicting      atomic.Bool
	hibernating   atomic.Bool

	stateMu  sync.Mutex
	stateSeq atomic.Uint64
	state    *engineRequest
}

type snapshotResult struct {
	data []byte
	err  error
}

type engineRequest struct {
	id     string
	op     string
	result chan snapshotResult
	done   chan struct{}
	once   sync.Once
}

func (request *engineRequest) complete(result snapshotResult) {
	request.once.Do(func() {
		request.result <- result
		close(request.done)
	})
}

func main() {
	cfg, err := config.LoadWorker(os.Args[1:], os.Getenv)
	if err != nil {
		log.Fatal(err)
	}

	headers := http.Header{}
	if cfg.Token != "" {
		headers.Set("Authorization", "Bearer "+cfg.Token)
	}

	for {
		socket, _, err := websocket.DefaultDialer.Dial(cfg.GatewayURL, headers)
		if err != nil {
			log.Printf("cannot connect to gateway: %v; retrying", err)
			time.Sleep(2 * time.Second)
			continue
		}
		_ = socket.SetReadDeadline(time.Now().Add(workerReadTimeout))
		socket.SetPingHandler(func(payload string) error {
			if err := socket.WriteControl(websocket.PongMessage, []byte(payload), time.Now().Add(5*time.Second)); err != nil {
				return err
			}
			return socket.SetReadDeadline(time.Now().Add(workerReadTimeout))
		})

		worker := &worker{id: cfg.ID, ws: socket}
		if err := worker.sendJSON(workerMessage{
			Op:       tunnel.OpRegister,
			Worker:   worker.id,
			Instance: cfg.Instance,
			Zone:     cfg.Zone,
			Version:  cfg.Version,
			Catalog:  cfg.Catalog,
		}); err != nil {
			log.Printf("cannot register: %v", err)
			_ = socket.Close()
			time.Sleep(2 * time.Second)
			continue
		}
		log.Printf("worker %s connected to %s", worker.id, cfg.GatewayURL)
		worker.readLoop(cfg.EnginePath)
		worker.stopEngine("")
		_ = socket.Close()

		if worker.evicting.Load() {
			log.Printf("worker %s evicted by gateway", worker.id)
			return
		}
		if worker.hibernating.Load() {
			worker.hibernating.Store(false)
			log.Printf("worker %s hibernating; reconnecting after resume", worker.id)
			time.Sleep(hibernationReconnectDelay)
		} else {
			log.Printf("worker %s disconnected from gateway; reconnecting", worker.id)
			time.Sleep(2 * time.Second)
		}
	}
}

func (w *worker) sendJSON(message workerMessage) error {
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	_ = w.ws.SetWriteDeadline(time.Now().Add(workerWriteTimeout))
	return w.ws.WriteJSON(message)
}

func (w *worker) sendBinary(payload []byte) error {
	w.writeMu.Lock()
	defer w.writeMu.Unlock()
	_ = w.ws.SetWriteDeadline(time.Now().Add(workerWriteTimeout))
	return w.ws.WriteMessage(websocket.BinaryMessage, payload)
}

func (w *worker) readLoop(enginePath string) {
	for {
		kind, payload, err := w.ws.ReadMessage()
		if err != nil {
			return
		}
		if kind == websocket.BinaryMessage {
			w.mu.Lock()
			connection := w.conn
			w.mu.Unlock()
			w.engineWriteMu.Lock()
			if connection != nil {
				_, _ = connection.Write(payload)
			}
			w.engineWriteMu.Unlock()
			continue
		}
		var message workerMessage
		if err := json.Unmarshal(payload, &message); err != nil {
			continue
		}
		switch message.Op {
		case tunnel.OpRegistered:
			log.Printf("worker %s registered with gateway", w.id)
		case tunnel.OpStart:
			go w.startEngine(enginePath, message.Lease)
		case tunnel.OpStop:
			go w.stopEngine(message.Lease)
		case tunnel.OpSnapshot:
			go w.snapshotEngine(message.Lease)
		case tunnel.OpRestore:
			go w.restoreEngine(message.Lease, message.Data)
		case tunnel.OpEvict:
			w.evicting.Store(true)
			return
		case tunnel.OpHibernate:
			w.hibernating.Store(true)
			return
		case tunnel.OpError:
			log.Printf("gateway error: %s", message.Error)
		}
	}
}

func (w *worker) startEngine(enginePath, lease string) {
	w.opMu.Lock()
	defer w.opMu.Unlock()

	if lease == "" {
		w.sendJSON(workerMessage{Op: tunnel.OpStartFailed, Error: "lease is required"})
		return
	}
	session := w.id + "-" + lease

	w.mu.Lock()
	running := w.conn != nil
	w.mu.Unlock()
	if running {
		w.sendJSON(workerMessage{Op: tunnel.OpStartFailed, Session: session, Lease: lease, Error: "worker already has a session"})
		return
	}

	dir, err := os.MkdirTemp("", "vst-worker-"+session+"-")
	if err != nil {
		w.sendJSON(workerMessage{Op: tunnel.OpStartFailed, Session: session, Lease: lease, Error: err.Error()})
		return
	}
	sock := filepath.Join(dir, "engine.sock")
	command := exec.Command(enginePath, "--id", session, "--sock", sock)
	command.Stderr = os.Stderr
	if err := command.Start(); err != nil {
		_ = os.RemoveAll(dir)
		w.sendJSON(workerMessage{Op: tunnel.OpStartFailed, Session: session, Lease: lease, Error: err.Error()})
		return
	}
	connection, err := dialRetry(sock, 15*time.Second)
	if err != nil {
		_ = command.Process.Kill()
		_, _ = command.Process.Wait()
		_ = os.RemoveAll(dir)
		w.sendJSON(workerMessage{Op: tunnel.OpStartFailed, Session: session, Lease: lease, Error: err.Error()})
		return
	}

	w.mu.Lock()
	w.cmd = command
	w.conn = connection
	w.dir = dir
	w.session = session
	w.lease = lease
	w.mu.Unlock()

	if err := w.sendJSON(workerMessage{Op: tunnel.OpStarted, Session: session, Lease: lease}); err != nil {
		w.stopEngine(lease)
		return
	}
	go w.readEngine(connection, session, lease)
}

func (w *worker) readEngine(connection net.Conn, session, lease string) {
	for {
		frame, err := proto.Read(connection)
		if err != nil {
			break
		}
		if frame.Type == proto.JSON {
			var envelope struct {
				Op        string `json:"op"`
				RequestID string `json:"request_id"`
				OK        bool   `json:"ok"`
				Error     string `json:"error"`
			}
			if json.Unmarshal(frame.Payload, &envelope) == nil {
				switch envelope.Op {
				case "snapshot":
					w.deliverState("snapshot", envelope.RequestID, frame.Payload, envelope.Error)
					continue
				case "restore_result":
					messageErr := envelope.Error
					if !envelope.OK && messageErr == "" {
						messageErr = "restore failed"
					}
					w.deliverState("restore_result", envelope.RequestID, nil, messageErr)
					continue
				}
			}
		}

		var buffer bytes.Buffer
		if err := proto.Write(&buffer, frame.Type, frame.Payload); err != nil {
			break
		}
		if err := w.sendBinary(buffer.Bytes()); err != nil {
			break
		}
	}

	w.failState(errors.New("engine connection closed"))
	w.mu.Lock()
	active := w.session == session && w.lease == lease
	w.mu.Unlock()
	if active {
		_ = w.sendJSON(workerMessage{Op: tunnel.OpEngineExit, Session: session, Lease: lease, Error: "engine connection closed"})
	}
}

func (w *worker) stopEngine(expectedLease string) {
	w.opMu.Lock()
	defer w.opMu.Unlock()

	w.mu.Lock()
	connection := w.conn
	command := w.cmd
	dir := w.dir
	session := w.session
	lease := w.lease
	if expectedLease != "" && session != "" && expectedLease != lease {
		w.mu.Unlock()
		return
	}
	w.conn = nil
	w.cmd = nil
	w.dir = ""
	w.session = ""
	w.lease = ""
	w.mu.Unlock()

	w.failState(errors.New("engine stopped"))

	if connection != nil {
		_ = connection.Close()
	}
	if command != nil && command.Process != nil {
		done := make(chan struct{})
		go func() {
			_, _ = command.Process.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			_ = command.Process.Kill()
			<-done
		}
	}
	if dir != "" {
		_ = os.RemoveAll(dir)
	}
	if session != "" {
		replyLease := expectedLease
		if replyLease == "" {
			replyLease = lease
		}
		_ = w.sendJSON(workerMessage{Op: tunnel.OpStopped, Session: session, Lease: replyLease})
	}
}

func (w *worker) snapshotEngine(expectedLease string) {
	w.mu.Lock()
	connection := w.conn
	lease := w.lease
	w.mu.Unlock()

	if connection == nil {
		w.sendSnapshotDone(expectedLease, snapshotResult{err: errors.New("engine is not running")})
		return
	}
	if expectedLease == "" || expectedLease != lease {
		w.sendSnapshotDone(expectedLease, snapshotResult{err: errors.New("lease mismatch")})
		return
	}

	w.stateMu.Lock()
	if w.state != nil {
		w.stateMu.Unlock()
		w.sendSnapshotDone(expectedLease, snapshotResult{err: errors.New("state operation already in progress")})
		return
	}
	request := &engineRequest{
		id:     fmt.Sprintf("%s-%d", w.id, w.stateSeq.Add(1)),
		op:     "snapshot",
		result: make(chan snapshotResult, 1),
		done:   make(chan struct{}),
	}
	w.state = request
	w.stateMu.Unlock()

	payload, err := json.Marshal(struct {
		Op        string `json:"op"`
		RequestID string `json:"request_id"`
	}{
		Op:        "snapshot",
		RequestID: request.id,
	})
	if err != nil {
		w.clearState(request)
		w.sendSnapshotDone(expectedLease, snapshotResult{err: err})
		return
	}

	w.engineWriteMu.Lock()
	err = proto.Write(connection, proto.JSON, payload)
	w.engineWriteMu.Unlock()
	if err != nil {
		w.clearState(request)
		w.sendSnapshotDone(expectedLease, snapshotResult{err: err})
		return
	}

	var result snapshotResult
	select {
	case <-request.done:
		result = <-request.result
	case <-time.After(snapshotTimeout):
		if w.clearState(request) {
			result = snapshotResult{err: errors.New("snapshot timed out")}
		} else {
			<-request.done
			result = <-request.result
		}
	}

	w.sendSnapshotDone(expectedLease, result)
}

func (w *worker) restoreEngine(expectedLease string, data []byte) {
	w.mu.Lock()
	connection := w.conn
	lease := w.lease
	w.mu.Unlock()

	if connection == nil {
		w.sendRestoreDone(expectedLease, errors.New("engine is not running"))
		return
	}
	if expectedLease == "" || expectedLease != lease {
		w.sendRestoreDone(expectedLease, errors.New("lease mismatch"))
		return
	}
	if len(data) == 0 {
		w.sendRestoreDone(expectedLease, errors.New("snapshot is empty"))
		return
	}

	var saved struct {
		Version int             `json:"version"`
		Nodes   json.RawMessage `json:"nodes"`
		Edges   json.RawMessage `json:"edges"`
		Error   string          `json:"error"`
	}
	if err := json.Unmarshal(data, &saved); err != nil {
		w.sendRestoreDone(expectedLease, err)
		return
	}
	if saved.Error != "" {
		w.sendRestoreDone(expectedLease, errors.New(saved.Error))
		return
	}

	w.stateMu.Lock()
	if w.state != nil {
		w.stateMu.Unlock()
		w.sendRestoreDone(expectedLease, errors.New("state operation already in progress"))
		return
	}
	request := &engineRequest{
		id:     fmt.Sprintf("%s-%d", w.id, w.stateSeq.Add(1)),
		op:     "restore_result",
		result: make(chan snapshotResult, 1),
		done:   make(chan struct{}),
	}
	w.state = request
	w.stateMu.Unlock()

	payload, err := json.Marshal(struct {
		Op        string          `json:"op"`
		Version   int             `json:"version"`
		RequestID string          `json:"request_id"`
		Nodes     json.RawMessage `json:"nodes"`
		Edges     json.RawMessage `json:"edges"`
	}{
		Op:        "restore",
		Version:   saved.Version,
		RequestID: request.id,
		Nodes:     saved.Nodes,
		Edges:     saved.Edges,
	})
	if err != nil {
		w.clearState(request)
		w.sendRestoreDone(expectedLease, err)
		return
	}

	w.engineWriteMu.Lock()
	err = proto.Write(connection, proto.JSON, payload)
	w.engineWriteMu.Unlock()
	if err != nil {
		w.clearState(request)
		w.sendRestoreDone(expectedLease, err)
		return
	}

	var result snapshotResult
	select {
	case <-request.done:
		result = <-request.result
	case <-time.After(restoreTimeout):
		if w.clearState(request) {
			result = snapshotResult{err: errors.New("restore timed out")}
		} else {
			<-request.done
			result = <-request.result
		}
	}

	w.sendRestoreDone(expectedLease, result.err)
}

func (w *worker) clearState(request *engineRequest) bool {
	w.stateMu.Lock()
	defer w.stateMu.Unlock()
	if w.state != request {
		return false
	}
	w.state = nil
	return true
}

func (w *worker) failState(err error) {
	w.stateMu.Lock()
	request := w.state
	w.state = nil
	w.stateMu.Unlock()
	if request != nil {
		request.complete(snapshotResult{err: err})
	}
}

func (w *worker) deliverState(op, requestID string, data []byte, messageErr string) {
	w.stateMu.Lock()
	request := w.state
	if request == nil || request.id != requestID || request.op != op {
		w.stateMu.Unlock()
		return
	}
	w.state = nil
	w.stateMu.Unlock()

	result := snapshotResult{data: append([]byte(nil), data...)}
	if messageErr != "" {
		result.err = errors.New(messageErr)
	}
	request.complete(result)
}

func (w *worker) sendSnapshotDone(lease string, result snapshotResult) {
	message := workerMessage{
		Op:    tunnel.OpSnapshotDone,
		Lease: lease,
		Data:  result.data,
	}
	if result.err != nil {
		message.Error = result.err.Error()
	}
	if err := w.sendJSON(message); err != nil {
		log.Printf("worker %s snapshot response: %v", w.id, err)
	}
}

func (w *worker) sendRestoreDone(lease string, err error) {
	message := workerMessage{
		Op:    tunnel.OpRestoreDone,
		Lease: lease,
	}
	if err != nil {
		message.Error = err.Error()
	}
	if err := w.sendJSON(message); err != nil {
		log.Printf("worker %s restore response: %v", w.id, err)
	}
}

func dialRetry(path string, timeout time.Duration) (net.Conn, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		connection, err := net.Dial("unix", path)
		if err == nil {
			return connection, nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	return nil, fmt.Errorf("engine did not start")
}
