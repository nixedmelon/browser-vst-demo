package session

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"maps"
	"net"
	"sync"
	"time"
	"vst-browser-demo/internal/gateway/snapshots"
	"vst-browser-demo/internal/gateway/worker"
)

const (
	initialSessionTimeout = 30 * time.Second
	sessionIdleTimeout    = 10 * time.Minute
	detachGrace           = 60 * time.Second
	maxSessionDuration    = 60 * time.Minute
	workerWaitTimeout     = 20 * time.Second
	resumeWindow          = 10 * time.Minute
	snapshotTimeout       = 30 * time.Second
	restoreTimeout        = 3*time.Minute + 30*time.Second
)

type sessionState string

const (
	sessionAttaching sessionState = "attaching"
	sessionAttached  sessionState = "attached"
	sessionDetached  sessionState = "detached"
	sessionStopping  sessionState = "stopping"
)

var ErrSessionMissing = errors.New("session not found")
var ErrSessionInUse = errors.New("session in use")
var ErrSessionStopping = errors.New("session stopping")
var ErrSessionInvalid = errors.New("invalid session token")

var sessionNotFound error = errors.New("session not found")
var invalidSessionState error = errors.New("invalid session state")

type Session struct {
	ID       string
	Token    string
	clientId string
	workerID string

	workerConnection *worker.Connection

	expiresAt time.Time
	snapshot  []byte

	state        sessionState
	deleted      bool
	lastActivity time.Time
	idleTimer    *time.Timer
	initTimeout  *time.Timer

	detachTimer *time.Timer
	expiryTimer *time.Timer
	resumeTimer *time.Timer
	mu          sync.Mutex
}

type SessionOptions struct {
	SkipSessionExpiration bool
}

type SessionManager struct {
	workerPool      *worker.Pool
	snapshotService *snapshots.Service
	options         SessionOptions
	mu              sync.Mutex
	sessions        map[string]*Session
}

func NewSessionManager(pool *worker.Pool, options SessionOptions, snapshotService *snapshots.Service) *SessionManager {
	sessionManager := &SessionManager{
		snapshotService: snapshotService,
		workerPool:      pool,
		options:         options,
		//initialTimeout:     initialSessionTimeout,
		//idleTimeout:        sessionIdleTimeout,
		//detachGrace:        detachGrace,
		//maxSessionDuration: maxSessionDuration,
		//workerWaitTimeout:  workerWaitTimeout,
		//resumeWindow:       resumeWindow,
		sessions: make(map[string]*Session),
	}

	if pool != nil {
		pool.SetBeforeWorkerRemovalHandler(sessionManager.handleWorkerRemoved)
	}

	if options.SkipSessionExpiration {
		log.Println("Skip session expiration flag enabled")
	}

	return sessionManager
}

func (sessionManager *SessionManager) Reserve() (*Session, error) {
	return sessionManager.CreateReservation(context.Background())
}

func (sessionManager *SessionManager) CreateReservation(ctx context.Context) (*Session, error) {
	startedAt := time.Now()
	id := randomID()

	token, err := randomToken()

	if err != nil {
		return nil, fmt.Errorf("session token: %w", err)
	}

	clientId, err := randomToken()

	if err != nil {
		return nil, fmt.Errorf("client token: %w", err)
	}

	startCtx := ctx

	var cancel context.CancelFunc
	startCtx, cancel = context.WithTimeout(ctx, workerWaitTimeout)
	defer cancel()

	workerId, err := sessionManager.workerPool.Acquire(startCtx)

	if err != nil {
		log.Printf("session %s create failed: %v", id, err)
		return nil, err
	}

	var expiresAt time.Time

	expiresAt = time.Now().Add(maxSessionDuration)

	session := &Session{
		clientId:  clientId,
		ID:        id,
		Token:     token,
		workerID:  workerId,
		state:     sessionAttaching,
		expiresAt: expiresAt,
	}

	session.mu.Lock()
	sessionManager.mu.Lock()
	sessionManager.sessions[id] = session
	sessionManager.mu.Unlock()

	session.initTimeout = time.AfterFunc(initialSessionTimeout, func() {
		sessionManager.Delete(session)
	})
	if !expiresAt.IsZero() {
		session.expiryTimer = time.AfterFunc(time.Until(expiresAt), func() {
			sessionManager.Delete(session)
		})
	}
	session.mu.Unlock()

	log.Printf("session %s created worker=%s duration=%s", id, workerId, time.Since(startedAt))
	return session, nil
}

func (sessionManager *SessionManager) ConsumeReservation(ctx context.Context, session *Session) (*worker.Connection, net.Conn, error) {
	if session == nil {
		return nil, nil, ErrSessionMissing
	}

	session.mu.Lock()
	switch session.state {
	case sessionAttached:
		session.mu.Unlock()
		return nil, nil, ErrSessionInUse
	case sessionAttaching:
		workerID := session.workerID
		if workerID == "" {
			session.mu.Unlock()
			return nil, nil, ErrSessionMissing
		}
		if session.initTimeout != nil {
			session.initTimeout.Stop()
			session.initTimeout = nil
		}

		taken, stream, err := sessionManager.workerPool.Take(workerID, ctx)

		if err != nil {
			session.workerID = ""
			session.mu.Unlock()
			sessionManager.Delete(session)
			return nil, nil, err
		}

		session.state = sessionAttached
		session.lastActivity = time.Now()
		session.workerConnection = taken
		session.mu.Unlock()

		if !sessionManager.options.SkipSessionExpiration {
			sessionManager.initTimers(session)
		}

		return taken, stream, nil
	case sessionDetached:
		session.mu.Unlock()
		return sessionManager.resume(session)
	default:
		session.mu.Unlock()
		return nil, nil, ErrSessionStopping
	}
}
func (sessionManager *SessionManager) initTimers(session *Session) {
	session.mu.Lock()
	defer session.mu.Unlock()

	if session.idleTimer != nil {
		session.idleTimer.Stop()
	}

	session.idleTimer = time.AfterFunc(sessionIdleTimeout, func() {
		sessionManager.expireInactive(session)
	})

	session.expiresAt = time.Now().Add(maxSessionDuration)
	if session.expiryTimer != nil {
		session.expiryTimer.Stop()
	}

	session.expiryTimer = time.AfterFunc(time.Until(session.expiresAt), func() {
		sessionManager.Delete(session)
	})
}

func (sessionManager *SessionManager) Touch(session *Session) {
	if session == nil {
		return
	}
	session.mu.Lock()
	if session.state == sessionAttached {
		session.lastActivity = time.Now()
		if session.idleTimer != nil {
			session.idleTimer.Reset(sessionIdleTimeout)
		}
	}
	session.mu.Unlock()
}

func (sessionManager *SessionManager) Get(id string) (*Session, error) {
	sessionManager.mu.Lock()
	defer sessionManager.mu.Unlock()

	session, exists := sessionManager.sessions[id]

	if !exists {
		return nil, ErrSessionMissing
	}

	return session, nil
}

// Limit returns the session deadline and configured maximum. ok is false when
// the session is unknown or has no cap.
func (sessionManager *SessionManager) Limit(session *Session) (time.Time, time.Duration, bool) {
	if session == nil {
		return time.Time{}, 0, false
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.expiresAt.IsZero() {
		return time.Time{}, 0, false
	}
	return session.expiresAt, maxSessionDuration, true
}

func (sessionManager *SessionManager) expireInactive(session *Session) {
	session.mu.Lock()
	if session.state != sessionAttached {
		session.mu.Unlock()
		return
	}
	remaining := sessionIdleTimeout - time.Since(session.lastActivity)
	if remaining > 0 {
		session.idleTimer.Reset(remaining)
		session.mu.Unlock()
		return
	}
	session.state = sessionStopping
	session.mu.Unlock()
	sessionManager.Delete(session)
}

//func (sessionManager *SessionManager) expireSession(id string) {
//	session, _ := sessionManager.Get(id)
//	if session == nil {
//		return
//	}
//
//	session.mu.Lock()
//	switch session.state {
//	case "stopping", "suspending", "suspended", "resuming":
//		session.mu.Unlock()
//		return
//	}
//	connection, suspended := sessionManager.beginSuspendLocked(session)
//	if !suspended {
//		session.state = "stopping"
//		session.mu.Unlock()
//		sessionManager.Delete(id)
//		return
//	}
//	session.mu.Unlock()
//	log.Printf("session %s suspended with a %d-byte snapshot; resume window %s", id, len(session.snapshot), sessionManager.resumeWindow)
//	sessionManager.finishSuspend(id, session, connection)
//}

// beginSuspendLocked snapshots are already stored; this stops using the current
// lease but keeps the session record for a later resume. Caller holds session.mu.
/*func (sessionManager *SessionManager) beginSuspendLocked(session *Session) (net.Conn, bool) {
	if len(session.snapshot) == 0 || sessionManager.resumeWindow <= 0 {
		return nil, false
	}
	session.state = "suspending"
	connection := session.conn
	session.conn = nil
	session.expiresAt = time.Time{}
	if session.detachTimer != nil {
		session.detachTimer.Stop()
		session.detachTimer = nil
	}
	if session.expiryTimer != nil {
		session.expiryTimer.Stop()
		session.expiryTimer = nil
	}
	id := session.ID
	session.resumeTimer = time.AfterFunc(sessionManager.resumeWindow, func() {
		sessionManager.Delete(id)
	})
	return connection, true
}*/

/*func (sessionManager *SessionManager) finishSuspend(id string, session *Session, connection net.Conn) {
	if connection != nil {
		_ = connection.Close()
	}
	_ = sessionManager.workerPool.Stop(context.Background(), id)

	session.mu.Lock()
	if session.state == "suspending" {
		session.state = "suspended"
	}
	session.mu.Unlock()
}*/

// StoreSnapshot keeps the latest engine snapshot so a capped session can be
// restored on a fresh worker.
//func (sessionManager *SessionManager) StoreSnapshot(id string, payload []byte) {
//	if len(payload) == 0 || len(payload) > maxSnapshotSize {
//		return
//	}
//	session, exists := sessionManager.Get(id)
//	if !exists {
//		return
//	}
//	copyOfPayload := append([]byte(nil), payload...)
//	session.mu.Lock()
//	if session.state != "stopping" {
//		session.snapshot = copyOfPayload
//	}
//	session.mu.Unlock()
//}
//
//// LatestSnapshot returns the latest engine snapshot for debugging and export.
//func (sessionManager *SessionManager) LatestSnapshot(id string) ([]byte, bool) {
//	session, exists := sessionManager.Get(id)
//	if !exists {
//		return nil, false
//	}
//	session.mu.Lock()
//	defer session.mu.Unlock()
//	if len(session.snapshot) == 0 {
//		return nil, false
//	}
//	return append([]byte(nil), session.snapshot...), true
//}

//func (sessionManager *SessionManager) armExpiryLocked(session *Session) {
//	if sessionManager.maxSessionDuration <= 0 {
//		session.expiresAt = time.Time{}
//		if session.expiryTimer != nil {
//			session.expiryTimer.Stop()
//			session.expiryTimer = nil
//		}
//		return
//	}
//	session.expiresAt = time.Now().Add(sessionManager.maxSessionDuration)
//	if session.expiryTimer != nil {
//		session.expiryTimer.Stop()
//	}
//	id := session.ID
//	session.expiryTimer = time.AfterFunc(time.Until(session.expiresAt), func() {
//		sessionManager.expireSession(id)
//	})
//}

func (sessionManager *SessionManager) resume(session *Session) (*worker.Connection, net.Conn, error) {
	session.mu.Lock()
	if session.state != sessionDetached {
		state := session.state
		session.mu.Unlock()
		if state == sessionAttached {
			return nil, nil, ErrSessionInUse
		}
		return nil, nil, ErrSessionStopping
	}

	stream, err := session.workerConnection.Resume()

	if err != nil {
		session.mu.Unlock()
		return nil, nil, err
	}

	session.state = sessionAttached
	session.lastActivity = time.Now()
	connection := session.workerConnection

	if session.detachTimer != nil {
		session.detachTimer.Stop()
		session.detachTimer = nil
	}

	session.mu.Unlock()

	if !sessionManager.options.SkipSessionExpiration {
		sessionManager.initTimers(session)
	}

	return connection, stream, nil
}

//func writeRestore(connection net.Conn, snapshot []byte) error {
//	var saved struct {
//		Nodes json.RawMessage `json:"nodes"`
//		Edges json.RawMessage `json:"edges"`
//	}
//	if err := json.Unmarshal(snapshot, &saved); err != nil {
//		return err
//	}
//	payload, err := json.Marshal(struct {
//		Op    string          `json:"op"`
//		Nodes json.RawMessage `json:"nodes"`
//		Edges json.RawMessage `json:"edges"`
//	}{Op: "restore", Nodes: saved.Nodes, Edges: saved.Edges})
//	if err != nil {
//		return err
//	}
//	return proto.Write(connection, proto.JSON, payload)
//}

// Validate checks the high-entropy token issued when the session was created.
func (sessionManager *SessionManager) Validate(id, token string) (*Session, error) {
	if token == "" {
		return nil, ErrSessionInvalid
	}

	session, err := sessionManager.Get(id)
	if err != nil {
		return nil, ErrSessionMissing
	}

	if subtle.ConstantTimeCompare([]byte(session.Token), []byte(token)) != 1 {
		return nil, ErrSessionInvalid
	}

	return session, nil
}

func (session *Session) ClientID() string {
	return session.clientId
}

func (sessionManager *SessionManager) DoSnapshot(ctx context.Context, session *Session) (*snapshots.Info, error) {
	if session == nil {
		return nil, ErrSessionMissing
	}
	if sessionManager.snapshotService == nil {
		return nil, errors.New("snapshot service is not configured")
	}

	session.mu.Lock()
	clientID := session.clientId
	connection := session.workerConnection
	session.mu.Unlock()

	if connection == nil {
		return nil, snapshots.ErrConnection
	}

	ctx, cancel := context.WithTimeout(ctx, snapshotTimeout)
	defer cancel()

	return sessionManager.snapshotService.Save(ctx, clientID, connection)
}

func (sessionManager *SessionManager) ApplySnapshot(ctx context.Context, session *Session, snapshotID string) error {
	if session == nil {
		return ErrSessionMissing
	}
	if sessionManager.snapshotService == nil {
		return errors.New("snapshot service is not configured")
	}

	session.mu.Lock()
	clientID := session.clientId
	connection := session.workerConnection
	session.mu.Unlock()

	if connection == nil {
		return snapshots.ErrConnection
	}

	ctx, cancel := context.WithTimeout(ctx, restoreTimeout)
	defer cancel()

	return sessionManager.snapshotService.Apply(ctx, clientID, snapshotID, connection)
}

// Detach releases the browser connection without destroying a remote engine.
// Backends that cannot reconnect are stopped immediately.
func (sessionManager *SessionManager) Detach(session *Session) error {

	session.mu.Lock()

	connection := session.workerConnection

	if session.state != sessionAttached || connection == nil {
		session.mu.Unlock()
		return invalidSessionState
	}

	connection.Suspend()

	session.state = sessionDetached
	session.lastActivity = time.Time{}

	if session.idleTimer != nil {
		session.idleTimer.Stop()
		session.idleTimer = nil
	}

	if session.detachTimer != nil {
		session.detachTimer.Stop()
	}

	session.mu.Unlock()

	if info, err := sessionManager.DoSnapshot(context.Background(), session); err != nil {
		log.Printf("session %s detach snapshot failed: %v", session.ID, err)
	} else if info != nil {
		log.Printf("session %s detach snapshot stored as %s", session.ID, info.ID)
	}

	session.mu.Lock()
	session.detachTimer = time.AfterFunc(detachGrace, func() {
		sessionManager.expireDetached(session)
	})
	session.mu.Unlock()

	return nil
}

func (sessionManager *SessionManager) expireDetached(session *Session) {
	session.mu.Lock()
	if session.state != sessionDetached {
		session.mu.Unlock()
		return
	}
	session.state = sessionStopping
	session.mu.Unlock()
	sessionManager.Delete(session)
}

func (sessionManager *SessionManager) handleWorkerRemoved(workerDetail worker.Detail) {

	sessionManager.mu.Lock()
	sessions := maps.Values(sessionManager.sessions)
	sessionManager.mu.Unlock()

	var targetSession *Session

	for session := range sessions {
		session.mu.Lock()
		if session.workerID == workerDetail.ID {
			targetSession = session
			session.mu.Unlock()
			break
		}
		session.mu.Unlock()
	}

	if targetSession == nil {
		return
	}

	targetSession.mu.Lock()
	workerId := targetSession.workerID
	targetSession.mu.Unlock()

	if info, err := sessionManager.DoSnapshot(context.Background(), targetSession); err != nil {
		log.Printf("session %s worker-removal snapshot failed: %v", targetSession.ID, err)
	} else if info != nil {
		log.Printf("session %s worker-removal snapshot stored as %s", targetSession.ID, info.ID)
	}

	log.Printf("worker %s removed; evicting session %s", workerId, targetSession.ID)
	sessionManager.Delete(targetSession)
}

func (sessionManager *SessionManager) Delete(session *Session) {
	//session, _ := sessionManager.Get(id)
	//if session == nil {
	//	return
	//}

	session.mu.Lock()
	if session.deleted {
		session.mu.Unlock()
		return
	}
	session.deleted = true
	session.state = sessionStopping
	session.workerID = ""

	if session.initTimeout != nil {
		session.initTimeout.Stop()
		session.initTimeout = nil
	}
	if session.idleTimer != nil {
		session.idleTimer.Stop()
		session.idleTimer = nil
	}
	if session.detachTimer != nil {
		session.detachTimer.Stop()
		session.detachTimer = nil
	}
	if session.expiryTimer != nil {
		session.expiryTimer.Stop()
		session.expiryTimer = nil
	}
	if session.resumeTimer != nil {
		session.resumeTimer.Stop()
		session.resumeTimer = nil
	}

	sessionManager.mu.Lock()
	delete(sessionManager.sessions, session.ID)
	sessionManager.mu.Unlock()
	connection := session.workerConnection
	session.mu.Unlock()

	if connection != nil {
		_ = connection.EndSession(context.Background())
	}
}

func (sessionManager *SessionManager) Shutdown() {
	sessionManager.mu.Lock()
	sessions := maps.Values(sessionManager.sessions)
	sessionManager.mu.Unlock()
	for session := range sessions {
		sessionManager.Delete(session)
	}
	sessionManager.workerPool.Close()
}

func randomID() string {
	buffer := make([]byte, 4)
	if _, err := rand.Read(buffer); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buffer)
}

func randomToken() (string, error) {
	buffer := make([]byte, 32)
	if _, err := rand.Read(buffer); err != nil {
		return "", err
	}
	return hex.EncodeToString(buffer), nil
}
