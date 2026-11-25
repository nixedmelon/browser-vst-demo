package worker

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"sort"
	"sync"
	"sync/atomic"
	"time"
	"vst-browser-demo/internal/tunnel"

	"github.com/gorilla/websocket"
)

const (
	workerRegistrationTimeout = 10 * time.Second
	workerReservationTimeout  = 10 * time.Second
	workerReapInterval        = 15 * time.Second
	workerIdleTimeout         = 5 * time.Minute
	workerLaunchRetry         = 1 * time.Second
)

type reservation struct {
	expiresAt time.Time
	timer     *time.Timer
	claimed   bool
}

type InstanceController interface {
	CreateInstance(count int)
	RemoveInstance(detail Detail)
}

type Hibernator interface {
	HibernateInstance(detail Detail) bool
}

type PoolOptions struct {
	Token           string
	SkipIdleReaping bool
}

type Pool struct {
	instanceController InstanceController

	upgrader websocket.Upgrader

	token      string
	reaperStop chan struct{}

	BeforeWorkerRemove func(Detail)

	leaseSeq atomic.Uint64

	mu            sync.Mutex
	connections   map[string]*Connection
	workerAcquire map[string]*reservation
	requestCount  int
	notify        chan struct{}
	closed        bool
}

func (pool *Pool) Token() string {
	return pool.token
}

func NewPool(instanceController InstanceController, options PoolOptions) *Pool {
	hub := &Pool{
		upgrader: websocket.Upgrader{
			CheckOrigin: func(*http.Request) bool { return true },
		},
		instanceController: instanceController,
		token:              options.Token,
		connections:        make(map[string]*Connection),
		notify:             make(chan struct{}, 1),
	}

	if !options.SkipIdleReaping {
		hub.reaperStop = make(chan struct{})
		go hub.reapLoop(workerReapInterval, hub.reaperStop)
	} else {
		log.Println("Skip idle reaping flag enabled")
	}

	return hub
}

func (pool *Pool) SetBeforeWorkerRemovalHandler(handler func(detail Detail)) {
	pool.mu.Lock()
	pool.BeforeWorkerRemove = handler
	pool.mu.Unlock()
}

func (pool *Pool) signal() {
	select {
	case pool.notify <- struct{}{}:
	default:
	}
}

func (pool *Pool) reapLoop(interval time.Duration, stop <-chan struct{}) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			pool.reapIdle()
		case <-stop:
			return
		}
	}
}

// reapIdle closes ready workers that have stayed idle past the idle timeout.
// Reserved, leased, and transitioning workers are never evicted.
func (pool *Pool) reapIdle() int {
	type candidate struct {
		id        string
		worker    *Connection
		idleSince time.Time
	}

	now := time.Now()

	pool.mu.Lock()
	if pool.closed {
		pool.mu.Unlock()
		return 0
	}

	candidates := make([]candidate, 0)
	for id, worker := range pool.connections {
		if _, reserved := pool.workerAcquire[id]; reserved {
			continue
		}
		worker.mu.Lock()
		state := worker.state
		dead := worker.dead
		idleSince := worker.idleSince
		worker.mu.Unlock()
		if dead || state != workerReady || idleSince.IsZero() || now.Sub(idleSince) < workerIdleTimeout {
			continue
		}
		candidates = append(candidates, candidate{
			id:        id,
			worker:    worker,
			idleSince: idleSince,
		})
	}

	evicted := make([]candidate, 0, len(candidates))
	for _, candidate := range candidates {
		candidate.worker.mu.Lock()
		if candidate.worker.dead ||
			candidate.worker.state != workerReady ||
			candidate.worker.idleSince != candidate.idleSince {
			candidate.worker.mu.Unlock()
			continue
		}
		candidate.worker.state = workerStopping
		candidate.worker.changedAt = now
		candidate.worker.mu.Unlock()
		delete(pool.connections, candidate.id)
		evicted = append(evicted, candidate)
	}

	pool.mu.Unlock()

	for _, candidate := range evicted {
		go func() {
			log.Printf("evicting idle worker %s after %s", candidate.id, now.Sub(candidate.idleSince))
			info := candidate.worker.info()

			if pool.BeforeWorkerRemove != nil {
				pool.BeforeWorkerRemove(info)
			}

			if hibernator, ok := pool.instanceController.(Hibernator); ok {
				if hibernator.HibernateInstance(info) {
					log.Printf("stopping idle worker %s for warm pool after %s", candidate.id, now.Sub(candidate.idleSince))
					_ = candidate.worker.sendJSON(workerMessage{Op: tunnel.OpHibernate, Worker: candidate.id})
					candidate.worker.close()
					return
				}
			}

			_ = candidate.worker.sendJSON(workerMessage{Op: tunnel.OpEvict, Worker: candidate.id})
			candidate.worker.close()
			if pool.instanceController != nil {
				pool.instanceController.RemoveInstance(info)
			}
		}()
	}

	return len(evicted)
}

func (pool *Pool) remove(worker *Connection) {
	pool.mu.Lock()
	worker.mu.Lock()
	workerID := worker.id
	worker.mu.Unlock()
	if pool.connections[workerID] == worker {
		delete(pool.connections, workerID)
	}
	pool.mu.Unlock()
}

func (pool *Pool) register(worker *Connection, id string) error {

	if pool.closed {
		return errors.New("worker hub is closed")
	}

	var replaced *Connection
	if existing, exists := pool.connections[id]; exists && existing != worker {
		delete(pool.connections, id)
		replaced = existing
	}

	pool.mu.Lock()
	pool.connections[id] = worker
	pool.mu.Unlock()

	if replaced != nil {
		log.Printf("worker %s registered again; closing the previous tunnel", id)
		replaced.close()
	}
	pool.signal()
	return nil
}

func (pool *Pool) Acquire(ctx context.Context) (string, error) {
	pool.mu.Lock()
	pool.requestCount++
	pool.mu.Unlock()
	defer func() {
		pool.mu.Lock()
		pool.requestCount--
		pool.mu.Unlock()
	}()

	for {
		pool.mu.Lock()
		if pool.closed {
			pool.mu.Unlock()
			return "", errors.New("worker hub is closed")
		}
		if pool.workerAcquire == nil {
			pool.workerAcquire = make(map[string]*reservation)
		}

		selectedID := ""
		found := false
		busy := 0
		for id, connection := range pool.connections {
			connection.mu.Lock()
			dead := connection.dead
			available := !dead && connection.state == workerReady
			connection.mu.Unlock()
			if dead {
				continue
			}
			if _, reserved := pool.workerAcquire[id]; reserved {
				busy++
				continue
			}
			if available {
				selectedID = id
				found = true
				break
			}
			busy++
		}

		if found {
			reservation := &reservation{
				expiresAt: time.Now().Add(workerReservationTimeout),
			}
			pool.workerAcquire[selectedID] = reservation
			reservation.timer = time.AfterFunc(workerReservationTimeout, func() {
				pool.mu.Lock()
				reserved := pool.workerAcquire[selectedID]
				exists := reserved == reservation
				if exists && !reserved.claimed {
					delete(pool.workerAcquire, selectedID)
				}
				pool.mu.Unlock()
				if exists {
					pool.signal()
				}
			})
			pool.mu.Unlock()
			return selectedID, nil
		}

		// Every live connected worker is committed here (leased, reserved, or
		// not ready), but the instance controller subtracts all running workers
		// from the requested count. Include the busy workers in the demand so
		// a second concurrent session still provisions a new instance. Dead
		// connections are excluded: their instances are still counted as
		// running until the next list/prune, and counting them again would
		// launch a duplicate.
		demand := pool.requestCount + busy
		controller := pool.instanceController
		pool.mu.Unlock()

		if controller != nil {
			controller.CreateInstance(demand)
			select {
			case <-ctx.Done():
				return "", ctx.Err()
			case <-pool.notify:
			case <-time.After(workerLaunchRetry):
			}
			continue
		}

		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-pool.notify:
		}
	}
}

func (pool *Pool) Take(workerID string, ctx context.Context) (*Connection, net.Conn, error) {
	pool.mu.Lock()

	if pool.closed {
		pool.mu.Unlock()
		return nil, nil, errors.New("worker hub is closed")
	}

	reservation := pool.workerAcquire[workerID]

	if reservation == nil {
		pool.mu.Unlock()
		return nil, nil, errors.New("worker reservation not found")
	}

	if !time.Now().Before(reservation.expiresAt) {
		reservation.timer.Stop()
		delete(pool.workerAcquire, workerID)
		pool.signal()
		pool.mu.Unlock()
		return nil, nil, errors.New("worker reservation expired")
	}

	reservation.claimed = true
	reservation.timer.Stop()

	connection := pool.connections[workerID]

	if connection == nil {
		delete(pool.workerAcquire, workerID)
		pool.mu.Unlock()
		return nil, nil, errors.New("worker not connected")
	}

	pool.mu.Unlock()

	connection.mu.Lock()
	available := !connection.dead && connection.state == workerReady
	if available {
		connection.idleSince = time.Time{}
	}
	connection.mu.Unlock()

	pool.mu.Lock()

	if !available {
		delete(pool.workerAcquire, workerID)
		pool.mu.Unlock()
		return nil, nil, errors.New("worker not ready")
	}
	pool.mu.Unlock()

	pipe, err := connection.StartLease(ctx)

	pool.mu.Lock()

	if err != nil {
		delete(pool.workerAcquire, workerID)
		pool.mu.Unlock()
		return nil, nil, err
	}

	delete(pool.workerAcquire, workerID)
	pool.mu.Unlock()

	return connection, pipe, nil
}

func (pool *Pool) PendingRequests() int {
	pool.mu.Lock()
	defer pool.mu.Unlock()
	return pool.requestCount
}

// Snapshot returns a stable copy of the registry for status reporting.
func (pool *Pool) Snapshot() []Detail {
	pool.mu.Lock()
	workers := make([]*Connection, 0, len(pool.connections))
	for _, worker := range pool.connections {
		workers = append(workers, worker)
	}
	pool.mu.Unlock()

	infos := make([]Detail, 0, len(workers))
	for _, worker := range workers {
		infos = append(infos, worker.info())
	}
	sort.Slice(infos, func(left, right int) bool {
		return infos[left].ID < infos[right].ID
	})
	return infos
}

func (pool *Pool) Close() {
	pool.mu.Lock()
	if pool.closed {
		pool.mu.Unlock()
		return
	}
	pool.closed = true
	stop := pool.reaperStop
	pool.reaperStop = nil
	workers := make([]*Connection, 0, len(pool.connections))
	for _, worker := range pool.connections {
		workers = append(workers, worker)
	}
	pool.connections = make(map[string]*Connection)
	//pool.ready = nil
	pool.mu.Unlock()

	if stop != nil {
		close(stop)
	}
	for _, worker := range workers {
		worker.close()
	}
	pool.signal()
}
