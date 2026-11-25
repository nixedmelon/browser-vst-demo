package worker

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"vst-browser-demo/internal/tunnel"
)

type fakeWorker struct {
	ws *websocket.Conn

	writeMu sync.Mutex

	registered    chan struct{}
	registeredOne sync.Once
	started       chan string
	stopped       chan string
	snapshots     chan workerMessage
	restores      chan workerMessage
	hibernated    chan workerMessage
	binary        chan []byte
	closed        chan struct{}
	failStart     atomic.Bool

	snapshotData []byte
	restoreErr   string
}

type fakeController struct {
	mu sync.Mutex

	demands      []int
	removed      []Detail
	hibernations []Detail

	hibernate       bool
	createSignal    chan int
	removeSignal    chan Detail
	hibernateSignal chan Detail
}

func (controller *fakeController) CreateInstance(count int) {
	controller.mu.Lock()
	controller.demands = append(controller.demands, count)
	controller.mu.Unlock()
	if controller.createSignal != nil {
		select {
		case controller.createSignal <- count:
		default:
		}
	}
}

func (controller *fakeController) RemoveInstance(detail Detail) {
	controller.mu.Lock()
	controller.removed = append(controller.removed, detail)
	controller.mu.Unlock()
	if controller.removeSignal != nil {
		select {
		case controller.removeSignal <- detail:
		default:
		}
	}
}

func (controller *fakeController) HibernateInstance(detail Detail) bool {
	controller.mu.Lock()
	controller.hibernations = append(controller.hibernations, detail)
	accepted := controller.hibernate
	controller.mu.Unlock()
	if !accepted {
		return false
	}
	if controller.hibernateSignal != nil {
		select {
		case controller.hibernateSignal <- detail:
		default:
		}
	}
	return true
}

func newPoolTestServer(t *testing.T, pool *Pool) string {
	t.Helper()
	upgrader := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		socket, err := upgrader.Upgrade(writer, request, nil)
		if err != nil {
			return
		}
		NewConnection(pool, socket)
	}))
	t.Cleanup(func() {
		pool.Close()
		server.Close()
	})
	return "ws" + strings.TrimPrefix(server.URL, "http")
}

func dialFakeWorker(t *testing.T, serverURL, id string) *fakeWorker {
	t.Helper()
	socket, _, err := websocket.DefaultDialer.Dial(serverURL, nil)
	if err != nil {
		t.Fatalf("dial worker %s: %v", id, err)
	}
	worker := &fakeWorker{
		ws:           socket,
		registered:   make(chan struct{}),
		started:      make(chan string, 8),
		stopped:      make(chan string, 8),
		snapshots:    make(chan workerMessage, 8),
		restores:     make(chan workerMessage, 8),
		hibernated:   make(chan workerMessage, 8),
		binary:       make(chan []byte, 8),
		closed:       make(chan struct{}),
		snapshotData: []byte(`{"op":"snapshot","version":1,"nodes":[],"edges":[]}`),
	}
	go worker.readLoop()
	worker.sendJSON(workerMessage{
		Op:       tunnel.OpRegister,
		Worker:   id,
		Instance: "instance-" + id,
		Zone:     "test-zone",
		Version:  "test-version",
		Catalog:  "catalog-1",
	})
	waitSignal(t, worker.registered, "worker registration")
	t.Cleanup(func() {
		_ = socket.Close()
	})
	return worker
}

func newPoolWithWorker(t *testing.T, controller InstanceController) (*Pool, *fakeWorker) {
	t.Helper()
	pool := NewPool(controller, PoolOptions{})
	serverURL := newPoolTestServer(t, pool)
	worker := dialFakeWorker(t, serverURL, "worker-1")
	return pool, worker
}

func (worker *fakeWorker) readLoop() {
	defer close(worker.closed)
	for {
		kind, payload, err := worker.ws.ReadMessage()
		if err != nil {
			return
		}
		if kind == websocket.BinaryMessage {
			select {
			case worker.binary <- append([]byte(nil), payload...):
			default:
			}
			continue
		}

		var message workerMessage
		if err := json.Unmarshal(payload, &message); err != nil {
			continue
		}
		switch message.Op {
		case tunnel.OpRegistered:
			worker.registeredOne.Do(func() { close(worker.registered) })
		case tunnel.OpStart:
			if worker.failStart.Load() {
				worker.sendJSON(workerMessage{Op: tunnel.OpStartFailed, Session: message.Session, Lease: message.Lease, Error: "start failed"})
				continue
			}
			worker.sendJSON(workerMessage{Op: tunnel.OpStarted, Session: message.Session, Lease: message.Lease})
			worker.started <- message.Lease
		case tunnel.OpStop:
			worker.sendJSON(workerMessage{Op: tunnel.OpStopped, Session: message.Session, Lease: message.Lease})
			worker.stopped <- message.Lease
		case tunnel.OpSnapshot:
			worker.snapshots <- message
			worker.sendJSON(workerMessage{Op: tunnel.OpSnapshotDone, Lease: message.Lease, Data: worker.snapshotData})
		case tunnel.OpRestore:
			worker.restores <- message
			worker.sendJSON(workerMessage{Op: tunnel.OpRestoreDone, Lease: message.Lease, Error: worker.restoreErr})
		case tunnel.OpEvict:
			return
		case tunnel.OpHibernate:
			worker.hibernated <- message
			return
		}
	}
}

func (worker *fakeWorker) sendJSON(message workerMessage) {
	worker.writeMu.Lock()
	defer worker.writeMu.Unlock()
	_ = worker.ws.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_ = worker.ws.WriteJSON(message)
}

func (worker *fakeWorker) sendBinary(payload []byte) error {
	worker.writeMu.Lock()
	defer worker.writeMu.Unlock()
	_ = worker.ws.SetWriteDeadline(time.Now().Add(2 * time.Second))
	return worker.ws.WriteMessage(websocket.BinaryMessage, payload)
}

func waitSignal(t *testing.T, signal <-chan struct{}, name string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for %s", name)
	}
}

func waitClosed(t *testing.T, closed <-chan struct{}, name string) {
	t.Helper()
	waitSignal(t, closed, name+" close")
}

func waitCondition(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if condition() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition was not met")
}

func waitWorkerState(t *testing.T, pool *Pool, id, state string) {
	t.Helper()
	waitCondition(t, func() bool {
		for _, info := range pool.Snapshot() {
			if info.ID == id && info.State == state {
				return true
			}
		}
		return false
	})
}

func waitRegistrySize(t *testing.T, pool *Pool, want int) {
	t.Helper()
	waitCondition(t, func() bool { return len(pool.Snapshot()) == want })
}

func expireWorker(t *testing.T, pool *Pool, id string) {
	t.Helper()
	pool.mu.Lock()
	connection := pool.connections[id]
	pool.mu.Unlock()
	if connection == nil {
		t.Fatalf("worker %s is not connected", id)
	}
	connection.mu.Lock()
	connection.idleSince = time.Now().Add(-workerIdleTimeout - time.Second)
	connection.mu.Unlock()
}

func readConn(t *testing.T, connection net.Conn) []byte {
	t.Helper()
	type result struct {
		payload []byte
		err     error
	}
	done := make(chan result, 1)
	go func() {
		buffer := make([]byte, 256)
		count, err := connection.Read(buffer)
		done <- result{payload: append([]byte(nil), buffer[:count]...), err: err}
	}()
	select {
	case result := <-done:
		if result.err != nil {
			t.Fatalf("read connection: %v", result.err)
		}
		return result.payload
	case <-time.After(3 * time.Second):
		t.Fatal("timed out reading connection")
		return nil
	}
}

func TestWorkerRegistrationReplacesDuplicateID(t *testing.T) {
	pool := NewPool(nil, PoolOptions{})
	serverURL := newPoolTestServer(t, pool)
	first := dialFakeWorker(t, serverURL, "duplicate")
	dialFakeWorker(t, serverURL, "duplicate")

	waitClosed(t, first.closed, "replaced worker")
	infos := pool.Snapshot()
	if len(infos) != 1 {
		t.Fatalf("registry = %+v, want one worker", infos)
	}
	info := infos[0]
	if info.ID != "duplicate" || info.State != "ready" {
		t.Fatalf("registry = %+v", info)
	}
	if info.Instance != "instance-duplicate" || info.Zone != "test-zone" ||
		info.Version != "test-version" || info.Catalog != "catalog-1" {
		t.Fatalf("metadata = %+v", info)
	}
}

func TestAcquireTakeAndEndSessionReusesWorker(t *testing.T) {
	pool, worker := newPoolWithWorker(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	workerID, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	if workerID != "worker-1" {
		t.Fatalf("worker id = %q", workerID)
	}

	connection, pipe, err := pool.Take(workerID, ctx)
	if err != nil {
		t.Fatalf("take: %v", err)
	}
	if connection == nil || pipe == nil {
		t.Fatal("take returned a nil connection")
	}
	select {
	case <-worker.started:
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not receive the start")
	}
	if infos := pool.Snapshot(); len(infos) != 1 || infos[0].State != "leased" {
		t.Fatalf("registry = %+v, want one leased worker", infos)
	}

	if err := worker.sendBinary([]byte("from-engine")); err != nil {
		t.Fatalf("worker write: %v", err)
	}
	if payload := readConn(t, pipe); string(payload) != "from-engine" {
		t.Fatalf("gateway payload = %q", payload)
	}
	if err := connection.SendBinary([]byte("to-engine")); err != nil {
		t.Fatalf("send to engine: %v", err)
	}
	select {
	case payload := <-worker.binary:
		if string(payload) != "to-engine" {
			t.Fatalf("worker payload = %q", payload)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not receive the browser payload")
	}

	if err := connection.EndSession(ctx); err != nil {
		t.Fatalf("end session: %v", err)
	}
	select {
	case <-worker.stopped:
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not receive the stop")
	}
	waitWorkerState(t, pool, "worker-1", "ready")

	workerID, err = pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("second acquire: %v", err)
	}
	connection, _, err = pool.Take(workerID, ctx)
	if err != nil {
		t.Fatalf("second take: %v", err)
	}
	if err := connection.EndSession(ctx); err != nil {
		t.Fatalf("second end session: %v", err)
	}
}

func TestAcquireWaitsAndTimesOut(t *testing.T) {
	pool := NewPool(nil, PoolOptions{})
	t.Cleanup(pool.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := pool.Acquire(ctx)
		done <- err
	}()

	waitCondition(t, func() bool { return pool.PendingRequests() == 1 })
	if err := <-done; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("acquire error = %v, want %v", err, context.DeadlineExceeded)
	}
	waitCondition(t, func() bool { return pool.PendingRequests() == 0 })
}

func TestAcquireRequestsInstancesFromController(t *testing.T) {
	controller := &fakeController{createSignal: make(chan int, 4)}
	pool := NewPool(controller, PoolOptions{})
	t.Cleanup(pool.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := pool.Acquire(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("acquire error = %v, want %v", err, context.DeadlineExceeded)
	}

	select {
	case demand := <-controller.createSignal:
		if demand != 1 {
			t.Fatalf("demand = %d, want 1", demand)
		}
	case <-time.After(time.Second):
		t.Fatal("controller was not asked to create an instance")
	}
}

func TestAcquireCountsBusyWorkersInDemand(t *testing.T) {
	controller := &fakeController{createSignal: make(chan int, 4)}
	pool, _ := newPoolWithWorker(t, controller)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	workerID, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	if _, _, err := pool.Take(workerID, ctx); err != nil {
		t.Fatalf("take: %v", err)
	}

	waitCtx, waitCancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer waitCancel()
	done := make(chan error, 1)
	go func() {
		_, err := pool.Acquire(waitCtx)
		done <- err
	}()

	select {
	case demand := <-controller.createSignal:
		if demand != 2 {
			t.Fatalf("demand = %d, want 2 (one pending request plus one busy worker)", demand)
		}
	case <-time.After(time.Second):
		t.Fatal("controller was not asked to create an instance")
	}
	if err := <-done; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("acquire error = %v, want %v", err, context.DeadlineExceeded)
	}
}

func TestAcquireIgnoresDeadConnectionsInDemand(t *testing.T) {
	controller := &fakeController{createSignal: make(chan int, 4)}
	pool := NewPool(controller, PoolOptions{})
	t.Cleanup(pool.Close)

	dead := &Connection{id: "dead"}
	dead.dead = true
	pool.mu.Lock()
	pool.connections["dead"] = dead
	pool.mu.Unlock()
	defer func() {
		pool.mu.Lock()
		delete(pool.connections, "dead")
		pool.mu.Unlock()
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := pool.Acquire(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("acquire error = %v, want %v", err, context.DeadlineExceeded)
	}
	select {
	case demand := <-controller.createSignal:
		if demand != 1 {
			t.Fatalf("demand = %d, want 1 (the dead connection must not count)", demand)
		}
	case <-time.After(time.Second):
		t.Fatal("controller was not asked to create an instance")
	}
}

func TestFailedStartRemovesWorker(t *testing.T) {
	pool, worker := newPoolWithWorker(t, nil)
	worker.failStart.Store(true)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	workerID, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	if _, _, err := pool.Take(workerID, ctx); err == nil {
		t.Fatal("take succeeded, want a start failure")
	}
	waitRegistrySize(t, pool, 0)
	waitClosed(t, worker.closed, "failed worker")
}

func TestStaleEngineExitIsIgnored(t *testing.T) {
	pool, worker := newPoolWithWorker(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	workerID, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	if _, _, err := pool.Take(workerID, ctx); err != nil {
		t.Fatalf("take: %v", err)
	}

	var lease string
	select {
	case lease = <-worker.started:
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not receive the start")
	}

	worker.sendJSON(workerMessage{Op: tunnel.OpEngineExit, Session: "stale", Lease: "stale", Error: "stale engine exit"})
	time.Sleep(50 * time.Millisecond)
	if infos := pool.Snapshot(); len(infos) != 1 || infos[0].State != "leased" {
		t.Fatalf("registry after stale exit = %+v, want one leased worker", infos)
	}
	select {
	case <-worker.closed:
		t.Fatal("stale engine exit closed the worker")
	default:
	}

	worker.sendJSON(workerMessage{Op: tunnel.OpEngineExit, Session: "test", Lease: lease, Error: "engine exited"})
	waitClosed(t, worker.closed, "engine exit")
	waitRegistrySize(t, pool, 0)
}

func TestPoolCanSkipIdleReaping(t *testing.T) {
	pool := NewPool(nil, PoolOptions{SkipIdleReaping: true})
	t.Cleanup(pool.Close)
	if pool.reaperStop != nil {
		t.Fatal("idle reaper was started")
	}
}

func TestReapIdleEvictsReadyWorker(t *testing.T) {
	pool, worker := newPoolWithWorker(t, nil)
	expireWorker(t, pool, "worker-1")

	if evicted := pool.reapIdle(); evicted != 1 {
		t.Fatalf("evicted = %d, want 1", evicted)
	}
	waitClosed(t, worker.closed, "idle worker")
	waitRegistrySize(t, pool, 0)
}

func TestReapIdleSkipsLeasedAndReservedWorkers(t *testing.T) {
	pool, worker := newPoolWithWorker(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	workerID, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	expireWorker(t, pool, workerID)
	if evicted := pool.reapIdle(); evicted != 0 {
		t.Fatalf("reserved worker evictions = %d, want 0", evicted)
	}

	connection, _, err := pool.Take(workerID, ctx)
	if err != nil {
		t.Fatalf("take: %v", err)
	}
	expireWorker(t, pool, workerID)
	if evicted := pool.reapIdle(); evicted != 0 {
		t.Fatalf("leased worker evictions = %d, want 0", evicted)
	}

	if err := connection.EndSession(ctx); err != nil {
		t.Fatalf("end session: %v", err)
	}
	waitWorkerState(t, pool, workerID, "ready")
	expireWorker(t, pool, workerID)
	if evicted := pool.reapIdle(); evicted != 1 {
		t.Fatalf("ready worker evictions = %d, want 1", evicted)
	}
	waitClosed(t, worker.closed, "idle worker")
}

func TestReapIdleInvokesRemovalHooks(t *testing.T) {
	controller := &fakeController{removeSignal: make(chan Detail, 1)}
	pool, worker := newPoolWithWorker(t, controller)
	beforeRemoval := make(chan Detail, 1)
	pool.SetBeforeWorkerRemovalHandler(func(detail Detail) {
		beforeRemoval <- detail
	})

	expireWorker(t, pool, "worker-1")
	if evicted := pool.reapIdle(); evicted != 1 {
		t.Fatalf("evicted = %d, want 1", evicted)
	}

	select {
	case detail := <-beforeRemoval:
		if detail.ID != "worker-1" || detail.Instance != "instance-worker-1" {
			t.Fatalf("before removal detail = %+v", detail)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("before-removal handler was not called")
	}

	select {
	case detail := <-controller.removeSignal:
		if detail.ID != "worker-1" || detail.Instance != "instance-worker-1" {
			t.Fatalf("removed detail = %+v", detail)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("controller was not asked to remove the instance")
	}
	waitClosed(t, worker.closed, "idle worker")
}

func TestReapIdleHibernatesReadyWorker(t *testing.T) {
	controller := &fakeController{
		hibernate:       true,
		hibernateSignal: make(chan Detail, 1),
		removeSignal:    make(chan Detail, 1),
	}
	pool, worker := newPoolWithWorker(t, controller)
	expireWorker(t, pool, "worker-1")

	if evicted := pool.reapIdle(); evicted != 1 {
		t.Fatalf("evicted = %d, want 1", evicted)
	}

	select {
	case detail := <-controller.hibernateSignal:
		if detail.ID != "worker-1" || detail.Instance != "instance-worker-1" {
			t.Fatalf("hibernation detail = %+v", detail)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("controller was not asked to hibernate the instance")
	}
	select {
	case message := <-worker.hibernated:
		if message.Op != tunnel.OpHibernate {
			t.Fatalf("worker op = %q, want %q", message.Op, tunnel.OpHibernate)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not receive the hibernate request")
	}
	waitClosed(t, worker.closed, "hibernated worker")
	waitRegistrySize(t, pool, 0)

	select {
	case detail := <-controller.removeSignal:
		t.Fatalf("hibernated instance was removed: %+v", detail)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestSnapshotAndRestoreStateOperations(t *testing.T) {
	pool, worker := newPoolWithWorker(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	workerID, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	connection, _, err := pool.Take(workerID, ctx)
	if err != nil {
		t.Fatalf("take: %v", err)
	}

	snapshotResults, err := connection.Snapshot(ctx)
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	snapshot := <-snapshotResults
	if snapshot.Err != nil {
		t.Fatalf("snapshot error: %v", snapshot.Err)
	}
	if string(snapshot.Data) != string(worker.snapshotData) {
		t.Fatalf("snapshot data = %q, want %q", snapshot.Data, worker.snapshotData)
	}
	select {
	case message := <-worker.snapshots:
		if message.Lease == "" {
			t.Fatal("snapshot request has no lease")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not receive the snapshot request")
	}

	restoreData := []byte(`{"op":"snapshot","version":1,"nodes":[{"id":"n1","plugin":"surge-xt"}],"edges":[]}`)
	restoreResults, err := connection.Restore(ctx, restoreData)
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	restore := <-restoreResults
	if restore.Err != nil {
		t.Fatalf("restore error: %v", restore.Err)
	}
	select {
	case message := <-worker.restores:
		if string(message.Data) != string(restoreData) {
			t.Fatalf("restore data = %q, want %q", message.Data, restoreData)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not receive the restore request")
	}
}
