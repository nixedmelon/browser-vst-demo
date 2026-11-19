package gateway

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
	"vst-browser-demo/internal/gateway/session"
	"vst-browser-demo/internal/gateway/snapshots"
	"vst-browser-demo/internal/gateway/worker"
	"vst-browser-demo/internal/proto"
	"vst-browser-demo/internal/tunnel"

	"github.com/gorilla/websocket"
)

type gatewayTestWorker struct {
	ws *websocket.Conn

	writeMu sync.Mutex
	stateMu sync.Mutex

	registered    chan struct{}
	registeredOne sync.Once
	started       chan string
	stopped       chan string
	snapshots     chan tunnel.Message
	restores      chan tunnel.Message
	binary        chan []byte
	closed        chan struct{}

	snapshotData []byte
	snapshotErr  string
	restoreErr   string
}

func (worker *gatewayTestWorker) setSnapshot(data []byte, errMessage string) {
	worker.stateMu.Lock()
	worker.snapshotData = append([]byte(nil), data...)
	worker.snapshotErr = errMessage
	worker.stateMu.Unlock()
}

func (worker *gatewayTestWorker) snapshotResponse() ([]byte, string) {
	worker.stateMu.Lock()
	defer worker.stateMu.Unlock()
	return append([]byte(nil), worker.snapshotData...), worker.snapshotErr
}

func (worker *gatewayTestWorker) setRestoreError(message string) {
	worker.stateMu.Lock()
	worker.restoreErr = message
	worker.stateMu.Unlock()
}

func (worker *gatewayTestWorker) restoreError() string {
	worker.stateMu.Lock()
	defer worker.stateMu.Unlock()
	return worker.restoreErr
}

func (worker *gatewayTestWorker) readLoop() {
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

		var message tunnel.Message
		if err := json.Unmarshal(payload, &message); err != nil {
			continue
		}
		switch message.Op {
		case tunnel.OpRegistered:
			worker.registeredOne.Do(func() { close(worker.registered) })
		case tunnel.OpStart:
			worker.sendJSON(tunnel.Message{Op: tunnel.OpStarted, Session: message.Session, Lease: message.Lease})
			worker.started <- message.Lease
		case tunnel.OpStop:
			worker.sendJSON(tunnel.Message{Op: tunnel.OpStopped, Session: message.Session, Lease: message.Lease})
			worker.stopped <- message.Lease
		case tunnel.OpSnapshot:
			worker.snapshots <- message
			data, snapshotErr := worker.snapshotResponse()
			worker.sendJSON(tunnel.Message{Op: tunnel.OpSnapshotDone, Lease: message.Lease, Data: data, Error: snapshotErr})
		case tunnel.OpRestore:
			worker.restores <- message
			worker.sendJSON(tunnel.Message{Op: tunnel.OpRestoreDone, Lease: message.Lease, Error: worker.restoreError()})
		case tunnel.OpEvict:
			return
		}
	}
}

func (worker *gatewayTestWorker) sendJSON(message tunnel.Message) {
	worker.writeMu.Lock()
	defer worker.writeMu.Unlock()
	_ = worker.ws.SetWriteDeadline(time.Now().Add(2 * time.Second))
	_ = worker.ws.WriteJSON(message)
}

func newGatewayTestServer(t *testing.T, workerToken string, origins []string) (*session.SessionManager, *snapshots.Manager, http.Handler, *httptest.Server, *worker.Pool, *gatewayTestWorker) {
	t.Helper()

	pool := worker.NewPool(nil, worker.PoolOptions{Token: workerToken})
	snapshotManager := snapshots.New(snapshots.DefaultLimit)
	snapshotService := snapshots.NewService(snapshotManager)
	sessionManager := session.NewSessionManager(pool, session.SessionOptions{}, snapshotService)
	handler := CreateServer(sessionManager, snapshotService, pool, ServerOptions{
		AllowedOrigins: origins,
	})
	site := httptest.NewServer(handler)
	t.Cleanup(func() {
		sessionManager.Shutdown()
		site.Close()
	})

	tunnelURL := "ws" + strings.TrimPrefix(site.URL, "http") + "/api/workers/tunnel"
	if workerToken != "" {
		tunnelURL += "?token=" + url.QueryEscape(workerToken)
	}
	socket, _, err := websocket.DefaultDialer.Dial(tunnelURL, nil)
	if err != nil {
		t.Fatalf("dial worker tunnel: %v", err)
	}
	fake := &gatewayTestWorker{
		ws:           socket,
		registered:   make(chan struct{}),
		started:      make(chan string, 8),
		stopped:      make(chan string, 8),
		snapshots:    make(chan tunnel.Message, 32),
		restores:     make(chan tunnel.Message, 32),
		binary:       make(chan []byte, 8),
		closed:       make(chan struct{}),
		snapshotData: []byte(`{"op":"snapshot","version":1,"nodes":[{"id":"n1","plugin":"surge-xt"}],"edges":[]}`),
	}
	go fake.readLoop()
	t.Cleanup(func() {
		_ = socket.Close()
	})
	fake.sendJSON(tunnel.Message{
		Op:       tunnel.OpRegister,
		Worker:   "test-worker",
		Instance: "instance-test",
		Zone:     "test-zone",
		Version:  "test-version",
		Catalog:  "catalog-1",
	})
	waitForSignal(t, fake.registered, "worker registration")

	return sessionManager, snapshotManager, handler, site, pool, fake
}

func waitForSignal(t *testing.T, signal <-chan struct{}, name string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(3 * time.Second):
		t.Fatalf("timed out waiting for %s", name)
	}
}

func waitForGatewayCondition(t *testing.T, condition func() bool) {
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

func createTestSession(t *testing.T, handler http.Handler) (id, token, clientID string, cookie *http.Cookie) {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/sessions", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("create session status = %d: %s", response.Code, response.Body)
	}
	var created struct {
		ID       string `json:"id"`
		Token    string `json:"token"`
		ClientID string `json:"client_id"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode session: %v", err)
	}
	if created.ID == "" || created.Token == "" || created.ClientID == "" {
		t.Fatalf("session response = %+v", created)
	}
	for _, candidate := range response.Result().Cookies() {
		if candidate.Name == sessionCookieName {
			cookie = candidate
			break
		}
	}
	if cookie == nil {
		t.Fatal("session cookie missing")
	}
	if cookie.Value != created.ID {
		t.Fatalf("session cookie = %q, want %q", cookie.Value, created.ID)
	}
	if !cookie.HttpOnly || cookie.Path != "/" || cookie.SameSite != http.SameSiteLaxMode || cookie.MaxAge <= 0 {
		t.Fatalf("session cookie attributes = %+v", cookie)
	}
	return created.ID, created.Token, created.ClientID, cookie
}

func attachTestBrowser(t *testing.T, site *httptest.Server, id, token string) *websocket.Conn {
	t.Helper()
	browserURL := "ws" + strings.TrimPrefix(site.URL, "http") + "/api/sessions/" + id + "/ws?token=" + url.QueryEscape(token)
	socket, _, err := websocket.DefaultDialer.Dial(browserURL, nil)
	if err != nil {
		t.Fatalf("dial browser: %v", err)
	}
	t.Cleanup(func() {
		_ = socket.Close()
	})
	return socket
}

func listTestSnapshots(t *testing.T, handler http.Handler, id, token string) []snapshots.Info {
	t.Helper()
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/sessions/"+id+"/snapshots?token="+url.QueryEscape(token), nil)
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("list snapshots status = %d: %s", response.Code, response.Body)
	}
	var listed struct {
		Snapshots []snapshots.Info `json:"snapshots"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode snapshots: %v", err)
	}
	return listed.Snapshots
}

func TestBrowserMessageReachesWorker(t *testing.T) {
	_, _, handler, site, _, fake := newGatewayTestServer(t, "", nil)
	id, token, _, _ := createTestSession(t, handler)
	browser := attachTestBrowser(t, site, id, token)

	payload := []byte(`{"op":"add_node","id":"n1","plugin":"surge-xt"}`)
	if err := browser.WriteMessage(websocket.TextMessage, payload); err != nil {
		t.Fatalf("browser write: %v", err)
	}

	select {
	case encoded := <-fake.binary:
		frame, err := proto.Read(bytes.NewReader(encoded))
		if err != nil {
			t.Fatalf("read framed worker payload: %v", err)
		}
		if frame.Type != proto.JSON {
			t.Fatalf("frame type = %v, want JSON", frame.Type)
		}
		if !bytes.Equal(frame.Payload, payload) {
			t.Fatalf("worker payload = %s, want %s", frame.Payload, payload)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not receive the browser message")
	}
}

func TestSnapshotRoutes(t *testing.T) {
	_, snapshotManager, handler, site, _, fake := newGatewayTestServer(t, "", nil)
	id, token, clientID, _ := createTestSession(t, handler)
	attachTestBrowser(t, site, id, token)
	snapshotData, _ := fake.snapshotResponse()

	if snapshots := listTestSnapshots(t, handler, id, token); len(snapshots) != 0 {
		t.Fatalf("initial snapshots = %+v, want none", snapshots)
	}

	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/sessions/"+id+"/snapshot?token="+url.QueryEscape(token), nil)
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("create snapshot status = %d: %s", response.Code, response.Body)
	}
	var created snapshots.Info
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if created.ID == "" || created.Size != len(snapshotData) {
		t.Fatalf("snapshot info = %+v", created)
	}
	expectSnapshotRequest(t, fake.snapshots)

	if snapshots := listTestSnapshots(t, handler, id, token); len(snapshots) != 1 || snapshots[0].ID != created.ID {
		t.Fatalf("snapshots = %+v, want %s", snapshots, created.ID)
	}

	response = httptest.NewRecorder()
	request = httptest.NewRequest(http.MethodPost, "/api/sessions/"+id+"/snapshots/"+created.ID+"/apply?token="+url.QueryEscape(token), nil)
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("apply snapshot status = %d: %s", response.Code, response.Body)
	}
	var applied struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &applied); err != nil {
		t.Fatalf("decode apply response: %v", err)
	}
	if applied.ID != created.ID {
		t.Fatalf("applied id = %q, want %q", applied.ID, created.ID)
	}
	expectSnapshotRequest(t, fake.snapshots)
	expectRestore(t, fake.restores, snapshotData)

	afterApply := listTestSnapshots(t, handler, id, token)
	if len(afterApply) != 2 {
		t.Fatalf("snapshots after apply = %+v, want created plus preservation", afterApply)
	}
	var preserved snapshots.Info
	for _, info := range afterApply {
		if info.ID != created.ID {
			preserved = info
		}
	}
	if preserved.ID == "" {
		t.Fatal("preservation snapshot was not stored")
	}
	preservedSnapshot, ok := snapshotManager.Get(preserved.ID)
	if !ok || string(preservedSnapshot.Data) != string(snapshotData) {
		t.Fatalf("preserved data = %q, want %q", preservedSnapshot.Data, snapshotData)
	}

	otherData := []byte(`{"op":"snapshot","version":1,"nodes":[],"edges":[]}`)
	other, err := snapshotManager.Add("other-client", otherData)
	if err != nil {
		t.Fatalf("add other snapshot: %v", err)
	}
	response = httptest.NewRecorder()
	request = httptest.NewRequest(http.MethodPost, "/api/sessions/"+id+"/snapshots/"+other.ID+"/apply?token="+url.QueryEscape(token), nil)
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("cross-client apply status = %d, want %d: %s", response.Code, http.StatusOK, response.Body)
	}
	expectSnapshotRequest(t, fake.snapshots)
	expectRestore(t, fake.restores, otherData)

	response = httptest.NewRecorder()
	request = httptest.NewRequest(http.MethodDelete, "/api/sessions/"+id+"/snapshots/"+other.ID+"?token="+url.QueryEscape(token), nil)
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("cross-client delete status = %d, want %d", response.Code, http.StatusNotFound)
	}
	if _, ok := snapshotManager.Get(other.ID); !ok {
		t.Fatal("cross-client delete removed the snapshot")
	}

	response = httptest.NewRecorder()
	request = httptest.NewRequest(http.MethodDelete, "/api/sessions/"+id+"/snapshots/"+created.ID+"?token="+url.QueryEscape(token), nil)
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent {
		t.Fatalf("delete snapshot status = %d, want %d", response.Code, http.StatusNoContent)
	}
	for _, info := range snapshotManager.List(clientID) {
		if info.ID == created.ID {
			t.Fatal("deleted snapshot is still listed")
		}
	}
	if snapshots := snapshotManager.List(clientID); len(snapshots) != 2 {
		t.Fatalf("snapshots after delete = %+v, want two preservation snapshots", snapshots)
	}
}

func expectSnapshotRequest(t *testing.T, requests <-chan tunnel.Message) {
	t.Helper()
	select {
	case message := <-requests:
		if message.Lease == "" {
			t.Fatal("snapshot request has no lease")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not receive the snapshot request")
	}
}

func expectRestore(t *testing.T, requests <-chan tunnel.Message, data []byte) {
	t.Helper()
	select {
	case message := <-requests:
		if string(message.Data) != string(data) {
			t.Fatalf("restore data = %q, want %q", message.Data, data)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("worker did not receive the restore request")
	}
}

func TestCookieSnapshotRoutes(t *testing.T) {
	_, snapshotManager, handler, site, _, fake := newGatewayTestServer(t, "", nil)
	id, token, clientID, cookie := createTestSession(t, handler)
	attachTestBrowser(t, site, id, token)
	snapshotData, _ := fake.snapshotResponse()

	authorize := func(request *http.Request) {
		request.AddCookie(cookie)
		request.Header.Set("Authorization", "Bearer "+token)
	}

	request := httptest.NewRequest(http.MethodPost, "/api/sessions/current/snapshot", nil)
	authorize(request)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("cookie create snapshot status = %d: %s", response.Code, response.Body)
	}
	var created snapshots.Info
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode snapshot: %v", err)
	}
	if created.ID == "" {
		t.Fatal("snapshot id is empty")
	}
	expectSnapshotRequest(t, fake.snapshots)

	request = httptest.NewRequest(http.MethodGet, "/api/sessions/current/snapshots", nil)
	authorize(request)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("cookie list snapshots status = %d: %s", response.Code, response.Body)
	}
	var listed struct {
		Snapshots []snapshots.Info `json:"snapshots"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &listed); err != nil {
		t.Fatalf("decode snapshots: %v", err)
	}
	if len(listed.Snapshots) != 1 || listed.Snapshots[0].ID != created.ID {
		t.Fatalf("snapshots = %+v, want %s", listed.Snapshots, created.ID)
	}

	request = httptest.NewRequest(http.MethodPost, "/api/sessions/current/snapshots/"+created.ID+"/apply", nil)
	authorize(request)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("cookie apply snapshot status = %d: %s", response.Code, response.Body)
	}
	expectSnapshotRequest(t, fake.snapshots)
	expectRestore(t, fake.restores, snapshotData)

	request = httptest.NewRequest(http.MethodDelete, "/api/sessions/current/snapshots/"+created.ID, nil)
	authorize(request)
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent {
		t.Fatalf("cookie delete snapshot status = %d: %s", response.Code, response.Body)
	}
	list := snapshotManager.List(clientID)
	if len(list) != 1 {
		t.Fatalf("snapshots after delete = %+v, want one preservation snapshot", list)
	}
	if list[0].ID == created.ID {
		t.Fatal("deleted snapshot is still listed")
	}
}

func TestSnapshotRoutesRequireSessionToken(t *testing.T) {
	_, _, handler, site, _, _ := newGatewayTestServer(t, "", nil)
	id, token, _, _ := createTestSession(t, handler)
	attachTestBrowser(t, site, id, token)

	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/sessions/"+id+"/snapshots", nil))
	if response.Code != http.StatusForbidden {
		t.Fatalf("list without token status = %d, want %d", response.Code, http.StatusForbidden)
	}

	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/sessions/"+id+"/snapshots?token=wrong", nil))
	if response.Code != http.StatusForbidden {
		t.Fatalf("list with wrong token status = %d, want %d", response.Code, http.StatusForbidden)
	}

	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/sessions/missing/snapshots?token="+url.QueryEscape(token), nil))
	if response.Code != http.StatusNotFound {
		t.Fatalf("list missing session status = %d, want %d", response.Code, http.StatusNotFound)
	}

	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/sessions/"+id+"/snapshots/missing/apply", nil))
	if response.Code != http.StatusForbidden {
		t.Fatalf("apply without token status = %d, want %d", response.Code, http.StatusForbidden)
	}

	response = httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodDelete, "/api/sessions/"+id+"/snapshots/missing", nil))
	if response.Code != http.StatusForbidden {
		t.Fatalf("delete without token status = %d, want %d", response.Code, http.StatusForbidden)
	}
}

func TestCookieSessionAttach(t *testing.T) {
	_, _, handler, site, _, _ := newGatewayTestServer(t, "", nil)
	id, token, _, cookie := createTestSession(t, handler)
	if cookie.Value != id {
		t.Fatalf("cookie value = %q, want %q", cookie.Value, id)
	}

	attachURL := "ws" + strings.TrimPrefix(site.URL, "http") + "/api/sessions/ws?token=" + url.QueryEscape(token)
	headers := http.Header{}
	headers.Set("Cookie", cookie.Name+"="+cookie.Value)
	socket, attachResponse, err := websocket.DefaultDialer.Dial(attachURL, headers)
	if err != nil {
		t.Fatalf("cookie attach: %v", err)
	}
	t.Cleanup(func() {
		_ = socket.Close()
	})
	refreshed := false
	for _, candidate := range attachResponse.Cookies() {
		if candidate.Name == sessionCookieName && candidate.Value == id {
			refreshed = true
		}
	}
	if !refreshed {
		t.Fatal("session cookie was not refreshed by the WebSocket attach")
	}

	_, response, err := websocket.DefaultDialer.Dial(attachURL, nil)
	if err == nil {
		t.Fatal("attach without cookie succeeded")
	}
	if response == nil || response.StatusCode != http.StatusNotFound {
		t.Fatalf("attach without cookie response = %v, want %d", response, http.StatusNotFound)
	}

	wrongTokenURL := "ws" + strings.TrimPrefix(site.URL, "http") + "/api/sessions/ws?token=wrong"
	_, response, err = websocket.DefaultDialer.Dial(wrongTokenURL, headers)
	if err == nil {
		t.Fatal("attach with wrong token succeeded")
	}
	if response == nil || response.StatusCode != http.StatusForbidden {
		t.Fatalf("wrong token response = %v, want %d", response, http.StatusForbidden)
	}

	missingHeaders := http.Header{}
	missingHeaders.Set("Cookie", sessionCookieName+"=missing")
	_, response, err = websocket.DefaultDialer.Dial(attachURL, missingHeaders)
	if err == nil {
		t.Fatal("attach with missing session succeeded")
	}
	if response == nil || response.StatusCode != http.StatusNotFound {
		t.Fatalf("missing session response = %v, want %d", response, http.StatusNotFound)
	}
	for _, cleared := range response.Cookies() {
		if cleared.Name == sessionCookieName && cleared.Value != "" {
			t.Fatalf("stale session cookie was not cleared: %+v", cleared)
		}
	}
}

func TestWorkerTunnelRequiresTokenAndAllowedOrigin(t *testing.T) {
	pool := worker.NewPool(nil, worker.PoolOptions{Token: "secret"})
	sessionManager := session.NewSessionManager(pool, session.SessionOptions{}, nil)
	handler := CreateServer(sessionManager, nil, pool, ServerOptions{
		AllowedOrigins: []string{"https://good.example"},
	})
	site := httptest.NewServer(handler)
	t.Cleanup(func() {
		sessionManager.Shutdown()
		site.Close()
	})
	tunnelURL := "ws" + strings.TrimPrefix(site.URL, "http") + "/api/workers/tunnel"

	_, response, err := websocket.DefaultDialer.Dial(tunnelURL, nil)
	if err == nil {
		t.Fatal("worker connected without a token")
	}
	if response == nil || response.StatusCode != http.StatusForbidden {
		t.Fatalf("missing token response = %v, want %d", response, http.StatusForbidden)
	}

	headers := http.Header{}
	headers.Set("Authorization", "Bearer secret")
	headers.Set("Origin", "https://bad.example")
	_, response, err = websocket.DefaultDialer.Dial(tunnelURL, headers)
	if err == nil {
		t.Fatal("worker connected from a disallowed origin")
	}
	if response == nil || response.StatusCode != http.StatusForbidden {
		t.Fatalf("bad origin response = %v, want %d", response, http.StatusForbidden)
	}

	headers.Set("Origin", "https://good.example")
	socket, _, err := websocket.DefaultDialer.Dial(tunnelURL, headers)
	if err != nil {
		t.Fatalf("authenticated worker dial: %v", err)
	}
	fake := &gatewayTestWorker{
		ws:         socket,
		registered: make(chan struct{}),
		started:    make(chan string, 8),
		stopped:    make(chan string, 8),
		snapshots:  make(chan tunnel.Message, 8),
		restores:   make(chan tunnel.Message, 8),
		binary:     make(chan []byte, 8),
		closed:     make(chan struct{}),
	}
	go fake.readLoop()
	t.Cleanup(func() {
		_ = socket.Close()
	})
	fake.sendJSON(tunnel.Message{Op: tunnel.OpRegister, Worker: "authenticated"})
	waitForSignal(t, fake.registered, "authenticated worker registration")
	waitForGatewayCondition(t, func() bool { return len(pool.Snapshot()) == 1 })
}

func TestWaitingSessionAcquiresReleasedWorker(t *testing.T) {
	sessionManager, _, handler, site, pool, _ := newGatewayTestServer(t, "", nil)
	firstID, firstToken, _, _ := createTestSession(t, handler)
	attachTestBrowser(t, site, firstID, firstToken)

	type createResult struct {
		code int
		body []byte
	}
	done := make(chan createResult, 1)
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodPost, "/api/sessions", nil))
		done <- createResult{code: response.Code, body: response.Body.Bytes()}
	}()
	waitForGatewayCondition(t, func() bool { return pool.PendingRequests() == 1 })

	first, err := sessionManager.Get(firstID)
	if err != nil {
		t.Fatalf("get first session: %v", err)
	}
	sessionManager.Delete(first)

	select {
	case result := <-done:
		if result.code != http.StatusOK {
			t.Fatalf("second create status = %d: %s", result.code, result.body)
		}
		var created struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(result.body, &created); err != nil {
			t.Fatalf("decode second session: %v", err)
		}
		if created.ID == "" {
			t.Fatal("second session has no id")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("waiting session did not acquire the released worker")
	}
}

func TestApplySkipsPreservationForEmptyGraph(t *testing.T) {
	_, snapshotManager, handler, site, _, fake := newGatewayTestServer(t, "", nil)
	id, token, clientID, _ := createTestSession(t, handler)
	attachTestBrowser(t, site, id, token)

	empty := []byte(`{"op":"snapshot","version":1,"nodes":[],"edges":[]}`)
	fake.setSnapshot(empty, "")
	target, err := snapshotManager.Add("other-client", empty)
	if err != nil {
		t.Fatalf("add target snapshot: %v", err)
	}

	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/sessions/"+id+"/snapshots/"+target.ID+"/apply?token="+url.QueryEscape(token), nil)
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("apply snapshot status = %d: %s", response.Code, response.Body)
	}

	expectSnapshotRequest(t, fake.snapshots)
	expectRestore(t, fake.restores, empty)
	if snapshots := snapshotManager.List(clientID); len(snapshots) != 0 {
		t.Fatalf("empty graph stored a preservation snapshot: %+v", snapshots)
	}
}

func TestApplyAbortsWhenPreservationFails(t *testing.T) {
	_, snapshotManager, handler, site, _, fake := newGatewayTestServer(t, "", nil)
	id, token, clientID, _ := createTestSession(t, handler)
	attachTestBrowser(t, site, id, token)

	data := []byte(`{"op":"snapshot","version":1,"nodes":[{"id":"n1","plugin":"surge-xt"}],"edges":[]}`)
	fake.setSnapshot(data, "snapshot failed")
	target, err := snapshotManager.Add("other-client", data)
	if err != nil {
		t.Fatalf("add target snapshot: %v", err)
	}

	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/sessions/"+id+"/snapshots/"+target.ID+"/apply?token="+url.QueryEscape(token), nil)
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusConflict {
		t.Fatalf("apply with failed preservation status = %d, want %d: %s", response.Code, http.StatusConflict, response.Body)
	}

	expectSnapshotRequest(t, fake.snapshots)
	select {
	case message := <-fake.restores:
		t.Fatalf("restore was sent despite failed preservation: %+v", message)
	default:
	}
	if snapshots := snapshotManager.List(clientID); len(snapshots) != 0 {
		t.Fatalf("failed preservation stored a snapshot: %+v", snapshots)
	}
}

func TestApplyInvalidSnapshotDoesNotPreserve(t *testing.T) {
	_, _, handler, site, _, fake := newGatewayTestServer(t, "", nil)
	id, token, _, _ := createTestSession(t, handler)
	attachTestBrowser(t, site, id, token)

	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/sessions/"+id+"/snapshots/missing/apply?token="+url.QueryEscape(token), nil)
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusNotFound {
		t.Fatalf("invalid snapshot apply status = %d, want %d", response.Code, http.StatusNotFound)
	}

	select {
	case message := <-fake.snapshots:
		t.Fatalf("invalid snapshot triggered a snapshot request: %+v", message)
	default:
	}
	select {
	case message := <-fake.restores:
		t.Fatalf("invalid snapshot triggered a restore request: %+v", message)
	default:
	}
}
