package snapshots

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"vst-browser-demo/internal/gateway/worker"
)

var ErrConnection = errors.New("snapshot: no worker connection")
var ErrResult = errors.New("snapshot: no result channel")
var ErrNotFound = errors.New("snapshot: not found")

type Service struct {
	snapshots *Manager
}

func NewService(snapshots *Manager) *Service {
	return &Service{
		snapshots: snapshots,
	}
}

func (service *Service) Save(ctx context.Context, clientID string, connection *worker.Connection) (*Info, error) {
	if clientID == "" {
		return nil, ErrEmptyClient
	}

	data, err := service.capture(ctx, connection)
	if err != nil {
		return nil, err
	}

	info, err := service.snapshots.Add(clientID, data)
	if err != nil {
		return nil, err
	}
	return &info, nil
}

// SaveBeforeRestore captures the current graph only when it has nodes. It is
// used to preserve a user's work before a snapshot replaces the graph.
func (service *Service) SaveBeforeRestore(ctx context.Context, clientID string, connection *worker.Connection) (*Info, error) {
	if clientID == "" {
		return nil, ErrEmptyClient
	}

	data, err := service.capture(ctx, connection)
	if err != nil {
		return nil, err
	}

	hasNodes, err := snapshotHasNodes(data)
	if err != nil {
		return nil, err
	}
	if !hasNodes {
		return nil, nil
	}

	info, err := service.snapshots.Add(clientID, data)
	if err != nil {
		return nil, err
	}
	return &info, nil
}

func (service *Service) Load(snapshotID string) ([]byte, error) {
	if snapshotID == "" {
		return nil, ErrNotFound
	}

	snapshot, ok := service.snapshots.Get(snapshotID)
	if !ok {
		return nil, ErrNotFound
	}
	return snapshot.Data, nil
}

func (service *Service) Restore(ctx context.Context, data []byte, connection *worker.Connection) error {
	if len(data) == 0 {
		return ErrEmptyData
	}
	if connection == nil {
		return ErrConnection
	}

	results, err := connection.Restore(ctx, data)
	if err != nil {
		return err
	}
	if results == nil {
		return ErrResult
	}

	var result worker.SnapshotResult
	select {
	case result = <-results:
	case <-ctx.Done():
		return ctx.Err()
	}
	return result.Err
}

func (service *Service) List(clientID string) []Info {
	return service.snapshots.List(clientID)
}

func (service *Service) Delete(clientID, snapshotID string) bool {
	return service.snapshots.Delete(clientID, snapshotID)
}

func (service *Service) capture(ctx context.Context, connection *worker.Connection) ([]byte, error) {
	if connection == nil {
		return nil, ErrConnection
	}

	results, err := connection.Snapshot(ctx)
	if err != nil {
		return nil, err
	}
	if results == nil {
		return nil, ErrResult
	}

	var result worker.SnapshotResult
	select {
	case result = <-results:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if result.Err != nil {
		return nil, result.Err
	}
	return result.Data, nil
}

func snapshotHasNodes(data []byte) (bool, error) {
	var message struct {
		Nodes []json.RawMessage `json:"nodes"`
	}
	if err := json.Unmarshal(data, &message); err != nil {
		return false, fmt.Errorf("snapshot: invalid graph: %w", err)
	}
	return len(message.Nodes) > 0, nil
}
