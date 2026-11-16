package snapshots

import (
	"context"
	"errors"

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

	info, err := service.snapshots.Add(clientID, result.Data)
	if err != nil {
		return nil, err
	}
	return &info, nil
}

func (service *Service) List(clientID string) []Info {
	return service.snapshots.List(clientID)
}

func (service *Service) Delete(clientID, snapshotID string) bool {
	return service.snapshots.Delete(clientID, snapshotID)
}

func (service *Service) Apply(ctx context.Context, clientID, snapshotID string, connection *worker.Connection) error {
	if clientID == "" {
		return ErrEmptyClient
	}
	if snapshotID == "" {
		return ErrNotFound
	}
	if connection == nil {
		return ErrConnection
	}

	snapshot, ok := service.snapshots.GetForClient(clientID, snapshotID)
	if !ok {
		return ErrNotFound
	}

	results, err := connection.Restore(ctx, snapshot.Data)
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
