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
	now := time.Now()
	session := &Session{
		ID:        id,
		Token:     token,
		clientId:  clientID,
		workerID:  workerID,
		state:     state,
		expiresAt: now.Add(maxSessionDuration),
	}
	switch state {
	case sessionAttached:
		session.lastActivity = now
	case sessionAttaching:
		session.attachDeadline = now.Add(sessionReservationTimeout)
	case sessionDetached:
		session.detachedAt = now
	}
	manager.mu.Lock()
	manager.sessions[id] = session
	manager.mu.Unlock()
	return session
}

func addMaintenanceSession(manager *SessionManager, id string, state sessionState) *Session {
	session := &Session{
		ID:       id,
		Token:    "token",
		clientId: "client-" + id,
		state:    state,
	}
	manager.mu.Lock()
	manager.sessions[id] = session
	manager.mu.Unlock()
	return session
}

func readWarnings(t *testing.T, warnings <-chan time.Time, count int) []time.Time {
	t.Helper()
	got := make([]time.Time, 0, count)
	for len(got) < count {
		select {
		case expiresAt := <-warnings:
			got = append(got, expiresAt)
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for warning %d of %d", len(got)+1, count)
		}
	}
	return got
}

func assertNoWarning(t *testing.T, warnings <-chan time.Time) {
	t.Helper()
	select {
	case expiresAt := <-warnings:
		t.Fatalf("unexpected warning for %s", expiresAt)
	default:
	}
}

func TestValidateSessionToken(t *testing.T) {
	manager := NewSessionManager(nil, SessionOptions{}, nil)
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

func TestTouchRefreshesActivity(t *testing.T) {
	manager := NewSessionManager(nil, SessionOptions{}, nil)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	manager.now = func() time.Time { return now }
	session := addTestSession(manager, "session-1", "token", "client-1", "", sessionAttached)
	session.mu.Lock()
	session.lastActivity = time.Time{}
	session.idleWarningSent = true
	session.mu.Unlock()

	manager.Touch(session)

	session.mu.Lock()
	activity := session.lastActivity
	warned := session.idleWarningSent
	session.mu.Unlock()
	if !activity.Equal(now) {
		t.Fatalf("last activity = %s, want %s", activity, now)
	}
	if warned {
		t.Fatal("touch did not reset the idle warning")
	}

	manager.Touch(nil)
}

func TestDeleteRemovesSession(t *testing.T) {
	manager := NewSessionManager(nil, SessionOptions{}, nil)
	session := addTestSession(manager, "session-1", "token", "client-1", "worker-1", sessionAttached)
	session.SetWarningNotifier(func(time.Time) {})

	manager.Delete(session)

	if _, err := manager.Get("session-1"); !errors.Is(err, ErrSessionMissing) {
		t.Fatalf("get after delete error = %v, want %v", err, ErrSessionMissing)
	}
	session.mu.Lock()
	deleted := session.deleted
	state := session.state
	workerID := session.workerID
	notifier := session.notifier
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
	if notifier != nil {
		t.Fatal("session notifier was not cleared")
	}
}

func TestDeleteCallsOnDeleteOnce(t *testing.T) {
	deleted := make([]string, 0, 1)
	manager := NewSessionManager(nil, SessionOptions{
		OnDelete: func(sessionID string) {
			deleted = append(deleted, sessionID)
		},
	}, nil)
	session := addTestSession(manager, "session-1", "token", "client-1", "", sessionAttached)

	manager.Delete(session)
	manager.Delete(session)

	if len(deleted) != 1 || deleted[0] != "session-1" {
		t.Fatalf("deleted IDs = %v, want [session-1]", deleted)
	}
}

func TestMaintainOnceExpiry(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	cases := []struct {
		name        string
		state       sessionState
		setup       func(*Session)
		wantDeleted bool
	}{
		{
			name:  "attaching before deadline",
			state: sessionAttaching,
			setup: func(session *Session) { session.attachDeadline = base.Add(time.Second) },
		},
		{
			name:        "attaching at deadline",
			state:       sessionAttaching,
			setup:       func(session *Session) { session.attachDeadline = base },
			wantDeleted: true,
		},
		{
			name:  "attached fresh",
			state: sessionAttached,
			setup: func(session *Session) { session.lastActivity = base },
		},
		{
			name:        "attached at idle timeout",
			state:       sessionAttached,
			setup:       func(session *Session) { session.lastActivity = base.Add(-sessionIdleTimeout) },
			wantDeleted: true,
		},
		{
			name:  "detached snapshot in flight",
			state: sessionDetached,
			setup: func(session *Session) { session.detachedAt = time.Time{} },
		},
		{
			name:  "detached within grace",
			state: sessionDetached,
			setup: func(session *Session) {
				session.detachedAt = base.Add(-detachGrace + time.Second)
			},
		},
		{
			name:  "detached at grace",
			state: sessionDetached,
			setup: func(session *Session) {
				session.detachedAt = base.Add(-detachGrace)
			},
			wantDeleted: true,
		},
		{
			name:  "cap while attached",
			state: sessionAttached,
			setup: func(session *Session) {
				session.lastActivity = base
				session.expiresAt = base
			},
			wantDeleted: true,
		},
		{
			name:  "cap while attaching",
			state: sessionAttaching,
			setup: func(session *Session) {
				session.attachDeadline = base.Add(time.Minute)
				session.expiresAt = base.Add(-time.Second)
			},
			wantDeleted: true,
		},
		{
			name:  "cap while detached",
			state: sessionDetached,
			setup: func(session *Session) {
				session.detachedAt = base.Add(-time.Second)
				session.expiresAt = base
			},
			wantDeleted: true,
		},
		{
			name:  "deleted ignored",
			state: sessionAttached,
			setup: func(session *Session) {
				session.deleted = true
				session.lastActivity = base.Add(-time.Hour)
			},
		},
		{
			name:  "stopping ignored",
			state: sessionStopping,
			setup: func(session *Session) { session.lastActivity = base.Add(-time.Hour) },
		},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			manager := NewSessionManager(nil, SessionOptions{}, nil)
			session := addMaintenanceSession(manager, "session-1", testCase.state)
			session.expiresAt = time.Time{}
			testCase.setup(session)

			manager.maintainOnce(base)

			_, err := manager.Get("session-1")
			deleted := errors.Is(err, ErrSessionMissing)
			if deleted != testCase.wantDeleted {
				t.Fatalf("deleted = %v, want %v", deleted, testCase.wantDeleted)
			}
		})
	}
}

func TestMaintainOnceCapWarning(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	manager := NewSessionManager(nil, SessionOptions{}, nil)
	manager.now = func() time.Time { return base }
	session := addMaintenanceSession(manager, "session-1", sessionAttached)
	capDeadline := base.Add(4 * time.Minute)
	session.expiresAt = capDeadline
	session.lastActivity = base
	warnings := make(chan time.Time, 4)
	session.SetWarningNotifier(func(expiresAt time.Time) { warnings <- expiresAt })

	manager.maintainOnce(base)
	if got := readWarnings(t, warnings, 1); !got[0].Equal(capDeadline) {
		t.Fatalf("cap warning = %s, want %s", got[0], capDeadline)
	}

	manager.maintainOnce(base)
	assertNoWarning(t, warnings)

	manager.Touch(session)
	manager.maintainOnce(base)
	assertNoWarning(t, warnings)

	session.SetWarningNotifier(func(expiresAt time.Time) { warnings <- expiresAt })
	manager.maintainOnce(base)
	if got := readWarnings(t, warnings, 1); !got[0].Equal(capDeadline) {
		t.Fatalf("cap warning after reattach = %s, want %s", got[0], capDeadline)
	}
}

func TestMaintainOnceIdleWarning(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	manager := NewSessionManager(nil, SessionOptions{}, nil)
	manager.now = func() time.Time { return base }
	session := addMaintenanceSession(manager, "session-1", sessionAttached)
	session.lastActivity = base.Add(-(sessionIdleTimeout - 30*time.Second))
	warnings := make(chan time.Time, 4)
	session.SetWarningNotifier(func(expiresAt time.Time) { warnings <- expiresAt })

	manager.maintainOnce(base)
	if got := readWarnings(t, warnings, 1); !got[0].Equal(base.Add(30 * time.Second)) {
		t.Fatalf("idle warning = %s, want %s", got[0], base.Add(30*time.Second))
	}
	manager.maintainOnce(base)
	assertNoWarning(t, warnings)

	later := base.Add(10 * time.Second)
	manager.now = func() time.Time { return later }
	manager.Touch(session)
	manager.maintainOnce(later)
	assertNoWarning(t, warnings)

	due := later.Add(sessionIdleTimeout - 30*time.Second)
	manager.maintainOnce(due)
	if got := readWarnings(t, warnings, 1); !got[0].Equal(later.Add(sessionIdleTimeout)) {
		t.Fatalf("idle warning after touch = %s, want %s", got[0], later.Add(sessionIdleTimeout))
	}
}

func TestMaintainOnceWarningOrdering(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	manager := NewSessionManager(nil, SessionOptions{}, nil)
	capDeadline := base.Add(30 * time.Second)
	idleDeadline := base.Add(50 * time.Second)
	session := addMaintenanceSession(manager, "session-1", sessionAttached)
	session.expiresAt = capDeadline
	session.lastActivity = base.Add(-(sessionIdleTimeout - 50*time.Second))
	warnings := make(chan time.Time, 4)
	session.SetWarningNotifier(func(expiresAt time.Time) { warnings <- expiresAt })

	manager.maintainOnce(base)

	got := readWarnings(t, warnings, 2)
	if !got[0].Equal(idleDeadline) || !got[1].Equal(capDeadline) {
		t.Fatalf("warning order = %v, want [%s %s] (nearest last)", got, idleDeadline, capDeadline)
	}
}

func TestMaintainOnceWarningNeedsNotifier(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	manager := NewSessionManager(nil, SessionOptions{}, nil)
	session := addMaintenanceSession(manager, "session-1", sessionAttached)
	capDeadline := base.Add(time.Minute)
	session.expiresAt = capDeadline
	session.lastActivity = base

	manager.maintainOnce(base)
	session.mu.Lock()
	sent := session.capWarningSent
	session.mu.Unlock()
	if sent {
		t.Fatal("warning was marked sent without a notifier")
	}

	warnings := make(chan time.Time, 2)
	session.SetWarningNotifier(func(expiresAt time.Time) { warnings <- expiresAt })
	manager.maintainOnce(base)
	if got := readWarnings(t, warnings, 1); !got[0].Equal(capDeadline) {
		t.Fatalf("cap warning = %s, want %s", got[0], capDeadline)
	}
}

func TestSkipSessionExpirationStillIdles(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	manager := NewSessionManager(nil, SessionOptions{SkipSessionExpiration: true}, nil)
	session := addMaintenanceSession(manager, "session-1", sessionAttached)
	session.lastActivity = base
	warnings := make(chan time.Time, 2)
	session.SetWarningNotifier(func(expiresAt time.Time) { warnings <- expiresAt })

	manager.maintainOnce(base)
	assertNoWarning(t, warnings)
	if _, err := manager.Get("session-1"); err != nil {
		t.Fatalf("fresh uncapped session was deleted: %v", err)
	}

	session.mu.Lock()
	session.lastActivity = base.Add(-sessionIdleTimeout)
	session.mu.Unlock()
	manager.maintainOnce(base)
	if _, err := manager.Get("session-1"); !errors.Is(err, ErrSessionMissing) {
		t.Fatalf("idle uncapped session error = %v, want %v", err, ErrSessionMissing)
	}
}

func TestDetachClearsNotifierAndStartsGrace(t *testing.T) {
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	manager := NewSessionManager(nil, SessionOptions{}, nil)
	manager.now = func() time.Time { return base }
	session := addTestSession(manager, "session-1", "token", "client-1", "", sessionAttached)
	session.workerConnection = &worker.Connection{}
	session.SetWarningNotifier(func(time.Time) {})
	session.capWarningSent = true
	session.idleWarningSent = true

	if err := manager.Detach(session); err != nil {
		t.Fatalf("detach: %v", err)
	}

	session.mu.Lock()
	state := session.state
	activity := session.lastActivity
	detachedAt := session.detachedAt
	notifier := session.notifier
	capWarned := session.capWarningSent
	idleWarned := session.idleWarningSent
	session.mu.Unlock()
	if state != sessionDetached {
		t.Fatalf("state = %q, want %q", state, sessionDetached)
	}
	if !activity.IsZero() {
		t.Fatalf("last activity = %s, want zero", activity)
	}
	if !detachedAt.Equal(base) {
		t.Fatalf("detached at = %s, want %s", detachedAt, base)
	}
	if notifier != nil {
		t.Fatal("detach did not clear the notifier")
	}
	if capWarned || idleWarned {
		t.Fatalf("warning flags = %v/%v, want false/false", capWarned, idleWarned)
	}

	manager.maintainOnce(base.Add(detachGrace - time.Second))
	if _, err := manager.Get("session-1"); err != nil {
		t.Fatalf("session expired before grace: %v", err)
	}
	manager.maintainOnce(base.Add(detachGrace))
	if _, err := manager.Get("session-1"); !errors.Is(err, ErrSessionMissing) {
		t.Fatalf("session error at grace = %v, want %v", err, ErrSessionMissing)
	}
}

func TestShutdownStopsMaintenance(t *testing.T) {
	manager := NewSessionManager(nil, SessionOptions{}, nil)
	manager.Start()
	manager.Shutdown()
	manager.Shutdown()
}

func TestWorkerRemovalEvictsMatchingSession(t *testing.T) {
	manager := NewSessionManager(nil, SessionOptions{}, nil)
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
	manager := NewSessionManager(nil, SessionOptions{}, service)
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
	manager := NewSessionManager(nil, SessionOptions{}, nil)
	detached := addTestSession(manager, "session-1", "token", "client-1", "", sessionDetached)
	if err := manager.Detach(detached); err != invalidSessionState {
		t.Fatalf("detached detach error = %v, want %v", err, invalidSessionState)
	}

	attached := addTestSession(manager, "session-2", "token", "client-2", "", sessionAttached)
	if err := manager.Detach(attached); err != invalidSessionState {
		t.Fatalf("connectionless detach error = %v, want %v", err, invalidSessionState)
	}
}
