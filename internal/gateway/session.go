package gateway

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Session struct {
	ID   string
	conn net.Conn
	cmd  *exec.Cmd
	dir  string

	taken bool
	mu    sync.Mutex
}

func (s *Session) take() (net.Conn, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.taken {
		return nil, false
	}
	s.taken = true
	return s.conn, true
}

func (s *Session) isTaken() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.taken
}

type Manager struct {
	enginePath string

	mu       sync.Mutex
	sessions map[string]*Session
}

func NewManager(enginePath string) *Manager {
	cleanupOrphans()
	return &Manager{
		enginePath: enginePath,
		sessions:   make(map[string]*Session),
	}
}

func (m *Manager) Create() (*Session, error) {
	id := randomID()
	dir, err := os.MkdirTemp("", "vst-demo-"+id+"-")
	if err != nil {
		return nil, err
	}
	sock := filepath.Join(dir, "engine.sock")

	command := exec.Command(m.enginePath, "--id", id, "--sock", sock)
	command.Stderr = os.Stderr
	if err := command.Start(); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}

	connection, err := dialRetry(sock, 10*time.Second)
	if err != nil {
		_ = command.Process.Kill()
		os.RemoveAll(dir)
		return nil, err
	}

	session := &Session{ID: id, conn: connection, cmd: command, dir: dir}
	m.mu.Lock()
	m.sessions[id] = session
	m.mu.Unlock()

	time.AfterFunc(30*time.Second, func() {
		if !session.isTaken() {
			m.Delete(id)
		}
	})
	return session, nil
}

func (m *Manager) Get(id string) (*Session, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	session, exists := m.sessions[id]
	return session, exists
}

func (m *Manager) Delete(id string) {
	m.mu.Lock()
	session, exists := m.sessions[id]
	if exists {
		delete(m.sessions, id)
	}
	m.mu.Unlock()
	if !exists {
		return
	}

	session.mu.Lock()
	connection := session.conn
	session.mu.Unlock()
	if connection != nil {
		connection.Close()
	}
	if session.cmd != nil && session.cmd.Process != nil {
		done := make(chan struct{})
		go func() {
			_, _ = session.cmd.Process.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			_ = session.cmd.Process.Kill()
			<-done
		}
	}
	cleanupSession(id)
	cleanupEngineWorkdirs(id)
	os.RemoveAll(session.dir)
}

// The engine creates its own temp workdir under a name derived from the
// session id. Remove all of them here too, because a Wine plugin workdir can
// be hundreds of megabytes and a killed engine may not get to clean it up.
func cleanupEngineWorkdirs(session string) {
	matches, err := filepath.Glob(filepath.Join(os.TempDir(), "vst-demo-"+session+"-*"))
	if err != nil {
		return
	}
	for _, path := range matches {
		_ = os.RemoveAll(path)
	}
}

func (m *Manager) Shutdown() {
	m.mu.Lock()
	ids := make([]string, 0, len(m.sessions))
	for id := range m.sessions {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	for _, id := range ids {
		m.Delete(id)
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

func cleanupSession(session string) {
	output, err := exec.Command("podman", "ps", "-aq", "--filter", "label=vst-demo.session="+session).Output()
	if err != nil {
		return
	}
	for _, id := range strings.Fields(string(output)) {
		_ = exec.Command("podman", "rm", "-f", id).Run()
	}
}

func cleanupOrphans() {
	output, err := exec.Command("podman", "ps", "-aq", "--filter", "label=vst-demo.session").Output()
	if err != nil {
		return
	}
	for _, id := range strings.Fields(string(output)) {
		_ = exec.Command("podman", "rm", "-f", id).Run()
	}
}

func randomID() string {
	buffer := make([]byte, 4)
	if _, err := rand.Read(buffer); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(buffer)
}
