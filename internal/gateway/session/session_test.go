package session

import (
	"context"
	"errors"
	"testing"
	"time"
	"vst-browser-demo/internal/gateway/snapshots"
	"vst-browser-demo/internal/gateway/worker"
)

func addTestSession(manager *SessionManager, id, token, clientID, workerID string, state sessionState) *Session {
	session := &Session{
		ID:           id,
		Token:        token,
		clientId:     clientID,
		workerID:     workerID,
		state:        state,
		expiresAt:    time.Now().Add(maxSessionDuration),
		lastActivity: time.Now(),
	}
	manager.mu.Lock()
	manager.sessions[id] = session
	manager.mu.Unlock()
	return session
}

func TestValidateSessionToken(t *testing.T) {
	manager := NewSessionManager(nil, nil)
	session := addTestSession(manager, "session-1", "secret-token", "client-1", "worker-1", sessionAttached)

	validated, err := manager.Validate("session-1", "secret-token")
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	if validated != session {
		t.Fatal("validate returned a different session")
	}
	if validated.ClientID() != "client-1" {
		t.Fatalf("client id = %q", validated.ClientID())
	}

	if _, err := manager.Validate("session-1", "wrong"); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("wrong token error = %v, want %v", err, ErrSessionInvalid)
	}
	if _, err := manager.Validate("session-1", ""); !errors.Is(err, ErrSessionInvalid) {
		t.Fatalf("empty token error = %v, want %v", err, ErrSessionInvalid)
	}
	if _, err := manager.Validate("missing", "secret-token"); !errors.Is(err, ErrSessionMissing) {
		t.Fatalf("missing session error = %v, want %v", err, ErrSessionMissing)
	}
}

func TestLimitAndTouch(t *testing.T) {
	manager := NewSessionManager(nil, nil)
	session := addTestSession(manager, "session-1", "token", "client-1", "", sessionAttached)

	expiresAt, maxDuration, ok := manager.Limit(session)
	if !ok {
		t.Fatal("limit was not reported")
	}
	if maxDuration != maxSessionDuration {
		t.Fatalf("max duration = %s, want %s", maxDuration, maxSessionDuration)
	}
	if !expiresAt.Equal(session.expiresAt) {
		t.Fatalf("expires at = %s, want %s", expiresAt, session.expiresAt)
	}

	session.mu.Lock()
	session.lastActivity = time.Time{}
	session.mu.Unlock()
	before := time.Now()
	manager.Touch(session)
	session.mu.Lock()
	activity := session.lastActivity
	session.mu.Unlock()
	if activity.Before(before) {
		t.Fatalf("last activity = %s, want at or after %s", activity, before)
	}

	manager.Touch(nil)
	if _, _, ok := manager.Limit(nil); ok {
		t.Fatal("limit reported for a nil session")
	}

	session.mu.Lock()
	session.expiresAt = time.Time{}
	session.mu.Unlock()
	if _, _, ok := manager.Limit(session); ok {
		t.Fatal("limit reported for a session without a cap")
	}
}

func TestDeleteRemovesSession(t *testing.T) {
	manager := NewSessionManager(nil, nil)
	session := addTestSession(manager, "session-1", "token", "client-1", "worker-1", sessionAttached)
	session.initTimeout = time.AfterFunc(time.Hour, func() {})
	session.idleTimer = time.AfterFunc(time.Hour, func() {})
	session.detachTimer = time.AfterFunc(time.Hour, func() {})
	session.expiryTimer = time.AfterFunc(time.Hour, func() {})
	session.resumeTimer = time.AfterFunc(time.Hour, func() {})

	manager.Delete(session)

	if _, err := manager.Get("session-1"); !errors.Is(err, ErrSessionMissing) {
		t.Fatalf("get after delete error = %v, want %v", err, ErrSessionMissing)
	}
	session.mu.Lock()
	deleted := session.deleted
	state := session.state
	workerID := session.workerID
	timers := []*time.Timer{
		session.initTimeout,
		session.idleTimer,
		session.detachTimer,
		session.expiryTimer,
		session.resumeTimer,
	}
	session.mu.Unlock()
	if !deleted {
		t.Fatal("session was not marked deleted")
	}
	if state != sessionStopping {
		t.Fatalf("state = %q, want %q", state, sessionStopping)
	}
	if workerID != "" {
		t.Fatalf("worker id = %q, want empty", workerID)
	}
	for _, timer := range timers {
		if timer != nil {
			t.Fatal("session timer was not cleared")
		}
	}
}

func TestExpireDetachedDeletesSession(t *testing.T) {
	manager := NewSessionManager(nil, nil)
	session := addTestSession(manager, "session-1", "token", "client-1", "", sessionDetached)

	manager.expireDetached(session)

	if _, err := manager.Get("session-1"); !errors.Is(err, ErrSessionMissing) {
		t.Fatalf("get after expiry error = %v, want %v", err, ErrSessionMissing)
	}
}

func TestWorkerRemovalEvictsMatchingSession(t *testing.T) {
	manager := NewSessionManager(nil, nil)
	matching := addTestSession(manager, "session-1", "token", "client-1", "worker-1", sessionAttached)
	other := addTestSession(manager, "session-2", "token", "client-2", "worker-2", sessionAttached)

	manager.handleWorkerRemoved(worker.Detail{ID: "worker-1"})

	if _, err := manager.Get(matching.ID); !errors.Is(err, ErrSessionMissing) {
		t.Fatalf("matching session error = %v, want %v", err, ErrSessionMissing)
	}
	if _, err := manager.Get(other.ID); err != nil {
		t.Fatalf("other session was evicted: %v", err)
	}
}

func TestSnapshotOperationsRequireConnection(t *testing.T) {
	service := snapshots.NewService(snapshots.New(1))
	manager := NewSessionManager(nil, service)
	session := addTestSession(manager, "session-1", "token", "client-1", "", sessionAttached)

	if _, err := manager.DoSnapshot(context.Background(), session); !errors.Is(err, snapshots.ErrConnection) {
		t.Fatalf("snapshot error = %v, want %v", err, snapshots.ErrConnection)
	}
	if err := manager.ApplySnapshot(context.Background(), session, "snapshot-1"); !errors.Is(err, snapshots.ErrConnection) {
		t.Fatalf("apply error = %v, want %v", err, snapshots.ErrConnection)
	}
	if _, err := manager.DoSnapshot(context.Background(), nil); !errors.Is(err, ErrSessionMissing) {
		t.Fatalf("nil snapshot error = %v, want %v", err, ErrSessionMissing)
	}
	if err := manager.ApplySnapshot(context.Background(), nil, "snapshot-1"); !errors.Is(err, ErrSessionMissing) {
		t.Fatalf("nil apply error = %v, want %v", err, ErrSessionMissing)
	}
}

func TestDetachRejectsInvalidState(t *testing.T) {
	manager := NewSessionManager(nil, nil)
	detached := addTestSession(manager, "session-1", "token", "client-1", "", sessionDetached)
	if err := manager.Detach(detached); err != invalidSessionState {
		t.Fatalf("detached detach error = %v, want %v", err, invalidSessionState)
	}

	attached := addTestSession(manager, "session-2", "token", "client-2", "", sessionAttached)
	if err := manager.Detach(attached); err != invalidSessionState {
		t.Fatalf("connectionless detach error = %v, want %v", err, invalidSessionState)
	}
}
