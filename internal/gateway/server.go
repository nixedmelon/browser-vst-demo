package gateway

import (
	"embed"
	"encoding/json"
	"io/fs"
	"net"
	"net/http"
	"strings"

	"github.com/gorilla/websocket"

	"vst-browser-demo/internal/proto"
)

type Server struct {
	manager  *Manager
	dist     fs.FS
	upgrader websocket.Upgrader
}

func NewServer(manager *Manager, dist embed.FS) http.Handler {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err)
	}
	server := &Server{
		manager: manager,
		dist:    sub,
		upgrader: websocket.Upgrader{
			CheckOrigin: func(*http.Request) bool { return true },
		},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/sessions", server.createSession)
	mux.HandleFunc("DELETE /api/sessions/{id}", server.deleteSession)
	mux.HandleFunc("GET /api/sessions/{id}/ws", server.sessionSocket)
	mux.Handle("/", server.staticHandler())
	return mux
}

func (s *Server) createSession(w http.ResponseWriter, r *http.Request) {
	session, err := s.manager.Create()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]string{
		"id": session.ID,
		"ws": "/api/sessions/" + session.ID + "/ws",
	})
}

func (s *Server) deleteSession(w http.ResponseWriter, r *http.Request) {
	s.manager.Delete(r.PathValue("id"))
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) sessionSocket(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	session, exists := s.manager.Get(id)
	if !exists {
		http.NotFound(w, r)
		return
	}
	connection, ok := session.take()
	if !ok {
		http.Error(w, "session already in use", http.StatusConflict)
		return
	}

	socket, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		connection.Close()
		return
	}
	s.pump(socket, connection, id)
}

func (s *Server) pump(socket *websocket.Conn, connection net.Conn, id string) {
	errors := make(chan error, 2)
	go func() { errors <- pumpBrowser(socket, connection) }()
	go func() { errors <- pumpEngine(socket, connection) }()
	<-errors

	socket.Close()
	connection.Close()
	s.manager.Delete(id)
}

func pumpBrowser(socket *websocket.Conn, connection net.Conn) error {
	for {
		_, payload, err := socket.ReadMessage()
		if err != nil {
			return err
		}
		if err := proto.Write(connection, proto.JSON, payload); err != nil {
			return err
		}
	}
}

func pumpEngine(socket *websocket.Conn, connection net.Conn) error {
	for {
		frame, err := proto.Read(connection)
		if err != nil {
			return err
		}
		switch frame.Type {
		case proto.JSON:
			if err := socket.WriteMessage(websocket.TextMessage, frame.Payload); err != nil {
				return err
			}
		case proto.PCM:
			payload := make([]byte, 1+len(frame.Payload))
			payload[0] = 1
			copy(payload[1:], frame.Payload)
			if err := socket.WriteMessage(websocket.BinaryMessage, payload); err != nil {
				return err
			}
		case proto.JPEG:
			payload := make([]byte, 1+len(frame.Payload))
			payload[0] = 2
			copy(payload[1:], frame.Payload)
			if err := socket.WriteMessage(websocket.BinaryMessage, payload); err != nil {
				return err
			}
		}
	}
}

func (s *Server) staticHandler() http.Handler {
	files := http.FileServer(http.FS(s.dist))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := strings.TrimPrefix(r.URL.Path, "/")
		if path == "" {
			path = "index.html"
		}
		if _, err := fs.Stat(s.dist, path); err != nil {
			r.URL.Path = "/"
		}
		files.ServeHTTP(w, r)
	})
}
