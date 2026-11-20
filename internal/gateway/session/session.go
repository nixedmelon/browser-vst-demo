package session

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net"
	"sync"
	"time"
	"vst-browser-demo/internal/gateway/snapshots"
	"vst-browser-demo/internal/gateway/worker"
)

const (
	sessionReservationTimeout  = 30 * time.Second
	sessionIdleTimeout         = 10 * time.Minute
	detachGrace                = 60 * time.Second
	maxSessionDuration         = 60 * time.Minute
	workerWaitTimeout          = 20 * time.Second
	snapshotTimeout            = 30 * time.Second
	restoreTimeout             = 3*time.Minute + 30*time.Second
	sessionMaintenanceInterval = 10 * time.Second
	sessionWarningWindow       = 5 * time.Minute
	sessionIdleWarningWindow   = time.Minute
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

	state          sessionState
	deleted        bool
	lastActivity   time.Time
	attachDeadline time.Time
	detachedAt     time.Time

	notifier        func(expiresAt time.Time)
	capWarningSent  bool
	idleWarningSent bool

	mu sync.Mutex
}

type SessionOptions struct {
	SkipSessionExpiration bool
	OnDelete              func(sessionID string)
}

type SessionManager struct {
	workerPool      *worker.Pool
	snapshotService *snapshots.Service
	options         SessionOptions
	mu              sync.Mutex
	sessions        map[string]*Session

	now     func() time.Time
	started bool
	stopped bool
	stop    chan struct{}
	done    chan struct{}
}

func NewSessionManager(pool *worker.Pool, options SessionOptions, snapshotService *snapshots.Service) *SessionManager {
	sessionManager := &SessionManager{
		snapshotService: snapshotService,
		workerPool:      pool,
		options:         options,
		sessions:        make(map[string]*Session),
		now:             time.Now,
		stop:            make(chan struct{}),
		done:            make(chan struct{}),
	}

	if pool != nil {
		pool.SetBeforeWorkerRemovalHandler(sessionManager.handleWorkerRemoved)
	}

	if options.SkipSessionExpiration {
		log.Println("Skip session expiration flag enabled")
	}

	return sessionManager
}

func (sessionManager *SessionManager) Start() {
	sessionManager.mu.Lock()
	defer sessionManager.mu.Unlock()
	if sessionManager.started || sessionManager.stopped {
		return
	}
	sessionManager.started = true
	go sessionManager.maintain(sessionManager.now, sessionManager.stop, sessionManager.done)
}

func (sessionManager *SessionManager) maintain(
	now func() time.Time,
	stop <-chan struct{},
	done chan<- struct{},
) {
	ticker := time.NewTicker(sessionMaintenanceInterval)
	defer ticker.Stop()
	defer close(done)
	for {
		select {
		case <-ticker.C:
			sessionManager.maintainOnce(now())
		case <-stop:
			return
		}
	}
}

type pendingWarning struct {
	notify  func(expiresAt time.Time)
	expires []time.Time
}

func (sessionManager *SessionManager) maintainOnce(now time.Time) {
	var expired []*Session
	var warnings []pendingWarning

	for _, session := range sessionManager.snapshotSessions() {
		session.mu.Lock()
		if session.deleted || session.state == sessionStopping {
			session.mu.Unlock()
			continue
		}
		if session.expired(now) {
			session.state = sessionStopping
			session.mu.Unlock()
			expired = append(expired, session)
			continue
		}
		if session.state == sessionAttached && session.notifier != nil {
			if expires := session.warningsLocked(now); len(expires) > 0 {
				warnings = append(warnings, pendingWarning{
					notify:  session.notifier,
					expires: expires,
				})
			}
		}
		session.mu.Unlock()
	}

	for _, warning := range warnings {
		go deliverWarnings(warning.notify, warning.expires)
	}
	for _, session := range expired {
		sessionManager.Delete(session)
	}
}

func (session *Session) expired(now time.Time) bool {
	if !session.expiresAt.IsZero() && !now.Before(session.expiresAt) {
		return true
	}
	switch session.state {
	case sessionAttaching:
		return !session.attachDeadline.IsZero() && !now.Before(session.attachDeadline)
	case sessionAttached:
		return !session.lastActivity.IsZero() && now.Sub(session.lastActivity) >= sessionIdleTimeout
	case sessionDetached:
		return !session.detachedAt.IsZero() && now.Sub(session.detachedAt) >= detachGrace
	default:
		return false
	}
}

func (session *Session) warningsLocked(now time.Time) []time.Time {
	var expires []time.Time

	if !session.expiresAt.IsZero() && !session.capWarningSent &&
		!now.Before(session.expiresAt.Add(-sessionWarningWindow)) && now.Before(session.expiresAt) {
		session.capWarningSent = true
		expires = append(expires, session.expiresAt)
	}

	if !session.lastActivity.IsZero() && !session.idleWarningSent {
		idleDeadline := session.lastActivity.Add(sessionIdleTimeout)
		if !now.Before(idleDeadline.Add(-sessionIdleWarningWindow)) && now.Before(idleDeadline) {
			session.idleWarningSent = true
			expires = append(expires, idleDeadline)
		}
	}

	if len(expires) == 2 && expires[0].Before(expires[1]) {
		expires[0], expires[1] = expires[1], expires[0]
	}
	return expires
}

func deliverWarnings(notify func(expiresAt time.Time), expires []time.Time) {
	for _, deadline := range expires {
		notify(deadline)
	}
}

func (sessionManager *SessionManager) snapshotSessions() []*Session {
	sessionManager.mu.Lock()
	defer sessionManager.mu.Unlock()
	sessions := make([]*Session, 0, len(sessionManager.sessions))
	for _, session := range sessionManager.sessions {
		sessions = append(sessions, session)
	}
	return sessions
}

func (session *Session) SetWarningNotifier(notify func(expiresAt time.Time)) {
	if notify == nil {
		return
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.deleted || session.state != sessionAttached {
		return
	}
	session.notifier = notify
	session.capWarningSent = false
	session.idleWarningSent = false
}

func (session *Session) ClearWarningNotifier() {
	session.mu.Lock()
	session.notifier = nil
	session.mu.Unlock()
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

	now := sessionManager.now()
	expiresAt := time.Time{}

	if !sessionManager.options.SkipSessionExpiration {
		expiresAt = now.Add(maxSessionDuration)
	}

	session := &Session{
		clientId:       clientId,
		ID:             id,
		Token:          token,
		workerID:       workerId,
		state:          sessionAttaching,
		expiresAt:      expiresAt,
		attachDeadline: now.Add(sessionReservationTimeout),
	}

	session.mu.Lock()
	sessionManager.mu.Lock()
	sessionManager.sessions[id] = session
	sessionManager.mu.Unlock()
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
		taken, stream, err := sessionManager.workerPool.Take(workerID, ctx)

		if err != nil {
			session.workerID = ""
			session.mu.Unlock()
			sessionManager.Delete(session)
			return nil, nil, err
		}

		session.state = sessionAttached
		session.lastActivity = sessionManager.now()
		session.attachDeadline = time.Time{}
		session.detachedAt = time.Time{}
		session.capWarningSent = false
		session.idleWarningSent = false
		session.workerConnection = taken

		session.mu.Unlock()

		return taken, stream, nil
	case sessionDetached:
		session.mu.Unlock()
		return sessionManager.resume(session)
	default:
		session.mu.Unlock()
		return nil, nil, ErrSessionStopping
	}
}

func (sessionManager *SessionManager) Touch(session *Session) {
	if session == nil {
		return
	}
	session.mu.Lock()
	if session.state == sessionAttached {
		session.lastActivity = sessionManager.now()
		session.idleWarningSent = false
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
	session.lastActivity = sessionManager.now()
	session.detachedAt = time.Time{}
	session.attachDeadline = time.Time{}
	session.capWarningSent = false
	session.idleWarningSent = false
	connection := session.workerConnection

	session.mu.Unlock()

	return connection, stream, nil
}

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

	// Load the target before preserving the current graph. Preserving can
	// evict the oldest snapshot for this client, and the target may be one of
	// them when applying a client-owned snapshot.
	data, err := sessionManager.snapshotService.Load(snapshotID)
	if err != nil {
		return err
	}

	snapshotCtx, snapshotCancel := context.WithTimeout(ctx, snapshotTimeout)
	preserved, err := sessionManager.snapshotService.SaveBeforeRestore(snapshotCtx, clientID, connection)
	snapshotCancel()
	if err != nil {
		return fmt.Errorf("snapshot current session before restore: %w", err)
	}
	if preserved != nil {
		log.Printf("session %s preserved snapshot %s before restore", session.ID, preserved.ID)
	}

	restoreCtx, restoreCancel := context.WithTimeout(ctx, restoreTimeout)
	defer restoreCancel()

	return sessionManager.snapshotService.Restore(restoreCtx, data, connection)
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
	session.detachedAt = time.Time{}
	session.notifier = nil
	session.capWarningSent = false
	session.idleWarningSent = false

	session.mu.Unlock()

	if info, err := sessionManager.DoSnapshot(context.Background(), session); err != nil {
		log.Printf("session %s detach snapshot failed: %v", session.ID, err)
	} else if info != nil {
		log.Printf("session %s detach snapshot stored as %s", session.ID, info.ID)
	}

	session.mu.Lock()
	if session.state == sessionDetached {
		session.detachedAt = sessionManager.now()
	}
	session.mu.Unlock()

	return nil
}

func (sessionManager *SessionManager) handleWorkerRemoved(workerDetail worker.Detail) {
	var targetSession *Session

	for _, session := range sessionManager.snapshotSessions() {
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

	session.mu.Lock()
	if session.deleted {
		session.mu.Unlock()
		return
	}
	session.deleted = true
	session.state = sessionStopping
	session.workerID = ""
	session.notifier = nil

	sessionManager.mu.Lock()
	delete(sessionManager.sessions, session.ID)
	sessionManager.mu.Unlock()
	connection := session.workerConnection
	session.mu.Unlock()

	if connection != nil {
		_ = connection.EndSession(context.Background())
	}
	if sessionManager.options.OnDelete != nil {
		sessionManager.options.OnDelete(session.ID)
	}
}

func (sessionManager *SessionManager) Shutdown() {
	sessionManager.mu.Lock()
	if sessionManager.stopped {
		sessionManager.mu.Unlock()
		return
	}
	sessionManager.stopped = true
	started := sessionManager.started
	stop := sessionManager.stop
	done := sessionManager.done
	sessions := make([]*Session, 0, len(sessionManager.sessions))
	for _, session := range sessionManager.sessions {
		sessions = append(sessions, session)
	}
	sessionManager.mu.Unlock()

	if started {
		close(stop)
		<-done
	}
	for _, session := range sessions {
		sessionManager.Delete(session)
	}
	if sessionManager.workerPool != nil {
		sessionManager.workerPool.Close()
	}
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
