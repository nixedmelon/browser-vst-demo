package snapshots

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"sync"
	"time"
)

const DefaultLimit = 10

var (
	ErrEmptyClient = errors.New("snapshot: empty client ID")
	ErrEmptyData   = errors.New("snapshot: empty snapshot")
)

type Info struct {
	ID        string    `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	Size      int       `json:"size"`
}

type Snapshot struct {
	Info
	Data []byte `json:"data"`
}

type stored struct {
	info Info
	data []byte
}

type clientKey [32]byte

type Manager struct {
	mu       sync.Mutex
	limit    int
	byID     map[string]*stored
	byClient map[clientKey][]string
}

func New(limit int) *Manager {
	if limit <= 0 {
		limit = DefaultLimit
	}
	return &Manager{
		limit:    limit,
		byID:     make(map[string]*stored),
		byClient: make(map[clientKey][]string),
	}
}

func (manager *Manager) Add(clientID string, data []byte) (Info, error) {
	if clientID == "" {
		return Info{}, ErrEmptyClient
	}
	if len(data) == 0 {
		return Info{}, ErrEmptyData
	}

	id, err := newID()
	if err != nil {
		return Info{}, err
	}

	info := Info{
		ID:        id,
		CreatedAt: time.Now().UTC(),
		Size:      len(data),
	}
	key := hashClient(clientID)

	manager.mu.Lock()
	manager.byID[id] = &stored{
		info: info,
		data: append([]byte(nil), data...),
	}

	ids := append(manager.byClient[key], id)
	if len(ids) > manager.limit {
		oldest := ids[0]
		ids = ids[1:]
		delete(manager.byID, oldest)
	}
	manager.byClient[key] = ids
	manager.mu.Unlock()

	return info, nil
}

func (manager *Manager) Get(snapshotID string) (Snapshot, bool) {
	manager.mu.Lock()
	entry := manager.byID[snapshotID]
	if entry == nil {
		manager.mu.Unlock()
		return Snapshot{}, false
	}
	result := Snapshot{
		Info: entry.info,
		Data: append([]byte(nil), entry.data...),
	}
	manager.mu.Unlock()
	return result, true
}

func (manager *Manager) GetForClient(clientID, snapshotID string) (Snapshot, bool) {
	if clientID == "" || snapshotID == "" {
		return Snapshot{}, false
	}
	key := hashClient(clientID)

	manager.mu.Lock()
	owned := false
	for _, id := range manager.byClient[key] {
		if id == snapshotID {
			owned = true
			break
		}
	}
	if !owned {
		manager.mu.Unlock()
		return Snapshot{}, false
	}
	entry := manager.byID[snapshotID]
	if entry == nil {
		manager.mu.Unlock()
		return Snapshot{}, false
	}
	result := Snapshot{
		Info: entry.info,
		Data: append([]byte(nil), entry.data...),
	}
	manager.mu.Unlock()
	return result, true
}

func (manager *Manager) List(clientID string) []Info {
	if clientID == "" {
		return nil
	}
	key := hashClient(clientID)

	manager.mu.Lock()
	ids := manager.byClient[key]
	infos := make([]Info, 0, len(ids))
	for index := len(ids) - 1; index >= 0; index-- {
		if entry := manager.byID[ids[index]]; entry != nil {
			infos = append(infos, entry.info)
		}
	}
	manager.mu.Unlock()

	return infos
}

func (manager *Manager) Delete(clientID, snapshotID string) bool {
	if clientID == "" || snapshotID == "" {
		return false
	}
	key := hashClient(clientID)

	manager.mu.Lock()
	ids := manager.byClient[key]
	index := -1
	for position, id := range ids {
		if id == snapshotID {
			index = position
			break
		}
	}
	if index < 0 {
		manager.mu.Unlock()
		return false
	}

	ids = append(ids[:index], ids[index+1:]...)
	delete(manager.byID, snapshotID)
	if len(ids) == 0 {
		delete(manager.byClient, key)
	} else {
		manager.byClient[key] = ids
	}
	manager.mu.Unlock()

	return true
}

func hashClient(clientID string) clientKey {
	return sha256.Sum256([]byte(clientID))
}

func newID() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}
