package gateway

import (
	"bytes"
	"context"
	"crypto/subtle"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"vst-browser-demo/internal/gateway/admission"
	"vst-browser-demo/internal/gateway/session"
	"vst-browser-demo/internal/gateway/snapshots"
	"vst-browser-demo/internal/gateway/worker"

	"vst-browser-demo/internal/proto"

	"github.com/gorilla/websocket"
	"github.com/labstack/echo/v5"
)

const (
	socketWriteTimeout  = 15 * time.Second
	sessionWarningOp    = "session_warning"
	sessionCookieName   = "vst_session"
	sessionCookieMaxAge = 60 * 60
)

type sessionWarningMessage struct {
	Op        string    `json:"op"`
	ExpiresAt time.Time `json:"expires_at"`
}

type ServerOptions struct {
	AllowedOrigins []string
	Admission      *admission.Limiter
	TrustedProxies []string
}

type ServerContext struct {
	sessionManager  *session.SessionManager
	snapshotService *snapshots.Service
	workerPool      *worker.Pool
	admission       *admission.Limiter
	upgrader        websocket.Upgrader
}

func CreateServer(sessionManager *session.SessionManager, snapshotService *snapshots.Service, workerPool *worker.Pool, serverOptions ServerOptions) *echo.Echo {
	e := echo.New()

	trustOptions := make([]echo.TrustOption, 0, len(serverOptions.TrustedProxies))
	for _, trusted := range serverOptions.TrustedProxies {
		_, network, err := net.ParseCIDR(trusted)
		if err != nil {
			continue
		}
		trustOptions = append(trustOptions, echo.TrustIPRange(network))
	}
	e.IPExtractor = echo.ExtractIPFromXFFHeader(trustOptions...)

	router := &ServerContext{
		sessionManager:  sessionManager,
		snapshotService: snapshotService,
		workerPool:      workerPool,
		admission:       serverOptions.Admission,
		upgrader: websocket.Upgrader{
			CheckOrigin: func(r *http.Request) bool {
				return originAllowed(r, serverOptions.AllowedOrigins)
			},
		},
	}

	e.POST("/api/sessions", router.initSession)
	e.POST("/api/sessions/:id/snapshot", router.doSnapshot)
	e.GET("/api/sessions/:id/snapshots", router.listSnapshots)
	e.POST("/api/sessions/:id/snapshots/:snapshot/apply", router.applySnapshot)
	e.DELETE("/api/sessions/:id/snapshots/:snapshot", router.deleteSnapshot)
	e.GET("/api/sessions/ws", router.startSession)
	e.GET("/api/sessions/:id/ws", router.startSession)

	if workerPool != nil {
		e.GET("/api/workers/tunnel", router.workerTunnel)
	}

	return e
}

func (serverContext *ServerContext) initSession(c *echo.Context) error {
	var slot *admission.Slot
	if serverContext.admission != nil {
		var retryAfter time.Duration
		var err error
		slot, retryAfter, err = serverContext.admission.Admit(c.RealIP())
		if err != nil {
			status := http.StatusTooManyRequests
			message := "Too many sessions from this address. Try again shortly."
			if errors.Is(err, admission.ErrCapacity) {
				status = http.StatusServiceUnavailable
				message = "The service is at capacity. Try again shortly."
			}
			seconds := int((retryAfter + time.Second - 1) / time.Second)
			if seconds <= 0 {
				seconds = 30
			}
			c.Response().Header().Set("Retry-After", strconv.Itoa(seconds))
			return c.JSON(status, map[string]string{"error": message})
		}
	}

	session, err := serverContext.sessionManager.CreateReservation(c.Request().Context())

	if err != nil {
		if slot != nil {
			serverContext.admission.ReleaseSlot(slot)
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return c.JSON(http.StatusServiceUnavailable, map[string]string{
				"error": "No worker available",
			})
		}
		return c.NoContent(http.StatusInternalServerError)
	}
	if slot != nil {
		serverContext.admission.Bind(session.ID, slot)
	}

	setSessionCookie(c, session.ID)
	return c.JSON(http.StatusOK, map[string]string{
		"id":        session.ID,
		"token":     session.Token,
		"client_id": session.ClientID(),
		"ws":        "/api/sessions/" + session.ID + "/ws",
	})
}

func newSessionCookie(c *echo.Context, id string) *http.Cookie {
	return &http.Cookie{
		Name:     sessionCookieName,
		Value:    id,
		Path:     "/",
		MaxAge:   sessionCookieMaxAge,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secureRequest(c),
	}
}

func setSessionCookie(c *echo.Context, id string) {
	c.SetCookie(newSessionCookie(c, id))
}

func clearSessionCookie(c *echo.Context) {
	c.SetCookie(&http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Now().Add(-time.Hour),
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
		Secure:   secureRequest(c),
	})
}

func secureRequest(c *echo.Context) bool {
	return c.Request().TLS != nil || strings.EqualFold(c.Request().Header.Get("X-Forwarded-Proto"), "https")
}

func (serverContext *ServerContext) workerTunnel(c *echo.Context) error {
	if serverContext.workerPool.Token() != "" {
		token := requestToken(c.Request())
		if token == "" || subtle.ConstantTimeCompare([]byte(token), []byte(serverContext.workerPool.Token())) != 1 {
			return c.NoContent(http.StatusForbidden)
		}
	}
	ws, err := serverContext.upgrader.Upgrade(c.Response(), c.Request(), nil)
	if err != nil {
		// The upgrader has already written its HTTP error.
		return nil
	}

	_ = worker.NewConnection(serverContext.workerPool, ws)

	return nil
}

func (serverContext *ServerContext) startSession(c *echo.Context) error {
	id := c.Param("id")
	fromCookie := id == ""
	if fromCookie {
		cookie, err := c.Cookie(sessionCookieName)
		if err != nil || cookie.Value == "" {
			return c.NoContent(http.StatusNotFound)
		}
		id = cookie.Value
	}

	sess, err := serverContext.sessionManager.Validate(id, requestToken(c.Request()))
	if err != nil {
		if errors.Is(err, session.ErrSessionMissing) {
			if fromCookie {
				clearSessionCookie(c)
			}
			return c.NoContent(http.StatusNotFound)
		}
		return c.NoContent(http.StatusForbidden)
	}
	cookie := newSessionCookie(c, sess.ID)
	c.SetCookie(cookie)

	connection, stream, err := serverContext.sessionManager.ConsumeReservation(c.Request().Context(), sess)
	if err != nil {
		switch {
		case errors.Is(err, session.ErrSessionMissing):
			return c.NoContent(http.StatusNotFound)
		case errors.Is(err, session.ErrSessionInUse), errors.Is(err, session.ErrSessionStopping):
			return c.NoContent(http.StatusConflict)
		default:
			return c.NoContent(http.StatusServiceUnavailable)
		}
	}
	headers := http.Header{}
	headers.Add("Set-Cookie", cookie.String())
	socket, err := serverContext.upgrader.Upgrade(c.Response(), c.Request(), headers)
	if err != nil {
		_ = stream.Close()
		_ = serverContext.sessionManager.Detach(sess)
		// The upgrader has already written its HTTP error.
		return nil
	}
	serverContext.pump(socket, connection, stream, sess)
	return nil
}

// resolveSession validates an explicit session ID and bearer token. Callers
// must be registered with an :id route parameter.
func (serverContext *ServerContext) resolveSession(c *echo.Context) (*session.Session, error) {
	return serverContext.sessionManager.Validate(c.Param("id"), requestToken(c.Request()))
}

func (serverContext *ServerContext) doSnapshot(c *echo.Context) error {
	sess, err := serverContext.resolveSession(c)
	if err != nil {
		if errors.Is(err, session.ErrSessionMissing) {
			return c.NoContent(http.StatusNotFound)
		}
		return c.NoContent(http.StatusForbidden)
	}

	info, err := serverContext.sessionManager.DoSnapshot(c.Request().Context(), sess)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			return c.NoContent(http.StatusGatewayTimeout)
		}
		return c.NoContent(http.StatusInternalServerError)
	}
	return c.JSON(http.StatusCreated, info)
}

func (serverContext *ServerContext) listSnapshots(c *echo.Context) error {
	sess, err := serverContext.resolveSession(c)
	if err != nil {
		if errors.Is(err, session.ErrSessionMissing) {
			return c.NoContent(http.StatusNotFound)
		}
		return c.NoContent(http.StatusForbidden)
	}
	if serverContext.snapshotService == nil {
		return c.NoContent(http.StatusInternalServerError)
	}
	return c.JSON(http.StatusOK, map[string]any{
		"snapshots": serverContext.snapshotService.List(sess.ClientID()),
	})
}

func (serverContext *ServerContext) applySnapshot(c *echo.Context) error {
	sess, err := serverContext.resolveSession(c)
	if err != nil {
		if errors.Is(err, session.ErrSessionMissing) {
			return c.NoContent(http.StatusNotFound)
		}
		return c.NoContent(http.StatusForbidden)
	}

	snapshotID := c.Param("snapshot")
	if err := serverContext.sessionManager.ApplySnapshot(c.Request().Context(), sess, snapshotID); err != nil {
		switch {
		case errors.Is(err, snapshots.ErrNotFound):
			return c.NoContent(http.StatusNotFound)
		case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
			return c.NoContent(http.StatusGatewayTimeout)
		default:
			return c.JSON(http.StatusConflict, map[string]string{
				"error": err.Error(),
			})
		}
	}
	return c.JSON(http.StatusOK, map[string]string{
		"id": snapshotID,
	})
}

func (serverContext *ServerContext) deleteSnapshot(c *echo.Context) error {
	sess, err := serverContext.resolveSession(c)
	if err != nil {
		if errors.Is(err, session.ErrSessionMissing) {
			return c.NoContent(http.StatusNotFound)
		}
		return c.NoContent(http.StatusForbidden)
	}
	if serverContext.snapshotService == nil {
		return c.NoContent(http.StatusInternalServerError)
	}
	if !serverContext.snapshotService.Delete(sess.ClientID(), c.Param("snapshot")) {
		return c.NoContent(http.StatusNotFound)
	}
	return c.NoContent(http.StatusNoContent)
}

func (serverContext *ServerContext) pump(socket *websocket.Conn, connection *worker.Connection, stream net.Conn, sess *session.Session) {
	browserDone := make(chan struct{}, 1)
	workerDone := make(chan struct{}, 1)
	writeMu := &sync.Mutex{}

	sess.SetWarningNotifier(func(expiresAt time.Time) {
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = socket.SetWriteDeadline(time.Now().Add(socketWriteTimeout))
		_ = socket.WriteJSON(sessionWarningMessage{
			Op:        sessionWarningOp,
			ExpiresAt: expiresAt.UTC(),
		})
	})
	defer sess.ClearWarningNotifier()

	go serverContext.pumpBrowser(socket, connection, sess, browserDone, workerDone)
	go serverContext.pumpEngine(socket, stream, browserDone, workerDone, writeMu)

	select {
	case <-browserDone:
		_ = socket.Close()
		_ = serverContext.sessionManager.Detach(sess)
	case <-workerDone:
		writeMu.Lock()
		_ = socket.SetWriteDeadline(time.Now().Add(socketWriteTimeout))
		_ = socket.WriteJSON(map[string]string{
			"op":      "error",
			"message": "worker connection lost",
		})
		writeMu.Unlock()
		_ = socket.Close()
		serverContext.sessionManager.Delete(sess)
	}
}

func (serverContext *ServerContext) pumpBrowser(
	socket *websocket.Conn,
	connection *worker.Connection,
	sess *session.Session,
	browserDone chan<- struct{},
	workerDone chan<- struct{},
) {
	for {
		_, payload, err := socket.ReadMessage()
		if err != nil {
			browserDone <- struct{}{}
			return
		}
		serverContext.sessionManager.Touch(sess)
		var frame bytes.Buffer
		if err := proto.Write(&frame, proto.JSON, payload); err != nil {
			workerDone <- struct{}{}
			return
		}
		if err := connection.SendBinary(frame.Bytes()); err != nil {
			workerDone <- struct{}{}
			return
		}
	}
}

func (serverContext *ServerContext) pumpEngine(
	socket *websocket.Conn,
	stream net.Conn,
	browserDone chan<- struct{},
	workerDone chan<- struct{},
	writeMu *sync.Mutex,
) {
	for {
		frame, err := proto.Read(stream)
		if err != nil {
			workerDone <- struct{}{}
			return
		}

		writeMu.Lock()
		_ = socket.SetWriteDeadline(time.Now().Add(socketWriteTimeout))
		switch frame.Type {
		case proto.JSON:
			err = socket.WriteMessage(websocket.TextMessage, frame.Payload)
		case proto.PCM:
			payload := make([]byte, 1+len(frame.Payload))
			payload[0] = 1
			copy(payload[1:], frame.Payload)
			err = socket.WriteMessage(websocket.BinaryMessage, payload)
		case proto.JPEG:
			payload := make([]byte, 1+len(frame.Payload))
			payload[0] = 2
			copy(payload[1:], frame.Payload)
			err = socket.WriteMessage(websocket.BinaryMessage, payload)
		}
		writeMu.Unlock()
		if err != nil {
			browserDone <- struct{}{}
			return
		}
	}
}

func requestToken(r *http.Request) string {
	if token := r.URL.Query().Get("token"); token != "" {
		return token
	}
	authorization := r.Header.Get("Authorization")
	if after, ok := strings.CutPrefix(authorization, "Bearer "); ok {
		return strings.TrimSpace(after)
	}
	return ""
}

func originAllowed(r *http.Request, allowed []string) bool {
	origin := r.Header.Get("Origin")
	if origin == "" || len(allowed) == 0 {
		return true
	}
	parsed, err := url.Parse(origin)
	if err != nil {
		return false
	}
	for _, candidate := range allowed {
		candidate = strings.TrimSpace(strings.TrimSuffix(candidate, "/"))
		if candidate == "*" {
			return true
		}
		if candidate == origin || candidate == parsed.Host {
			return true
		}
	}
	return false
}
