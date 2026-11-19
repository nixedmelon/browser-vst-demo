package snapshots

import (
	"errors"
	"testing"
)

func TestAddListGetAndEvict(t *testing.T) {
	manager := New(2)

	first, err := manager.Add("client-a", []byte("one"))
	if err != nil {
		t.Fatalf("add first: %v", err)
	}
	second, err := manager.Add("client-a", []byte("two"))
	if err != nil {
		t.Fatalf("add second: %v", err)
	}
	third, err := manager.Add("client-a", []byte("three"))
	if err != nil {
		t.Fatalf("add third: %v", err)
	}

	if _, ok := manager.Get(first.ID); ok {
		t.Fatal("oldest snapshot was not evicted")
	}

	list := manager.List("client-a")
	if len(list) != 2 {
		t.Fatalf("list length = %d, want 2", len(list))
	}
	if list[0].ID != third.ID || list[1].ID != second.ID {
		t.Fatalf("list order = %v, want newest first", []string{list[0].ID, list[1].ID})
	}

	got, ok := manager.Get(second.ID)
	if !ok {
		t.Fatal("second snapshot missing")
	}
	if string(got.Data) != "two" {
		t.Fatalf("snapshot data = %q, want %q", got.Data, "two")
	}
	if got.Size != len("two") {
		t.Fatalf("snapshot size = %d, want %d", got.Size, len("two"))
	}
}

func TestClientIsolationAndDelete(t *testing.T) {
	manager := New(10)

	first, err := manager.Add("client-a", []byte("a"))
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if _, err := manager.Add("client-b", []byte("b")); err != nil {
		t.Fatalf("add: %v", err)
	}

	if list := manager.List("client-b"); len(list) != 1 {
		t.Fatalf("client-b list length = %d, want 1", len(list))
	}
	if manager.Delete("client-b", first.ID) {
		t.Fatal("client-b deleted client-a's snapshot")
	}
	if !manager.Delete("client-a", first.ID) {
		t.Fatal("client-a could not delete own snapshot")
	}
	if _, ok := manager.Get(first.ID); ok {
		t.Fatal("deleted snapshot still retrievable")
	}
}

func TestGetForClient(t *testing.T) {
	manager := New(10)

	first, err := manager.Add("client-a", []byte("a"))
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if _, err := manager.Add("client-b", []byte("b")); err != nil {
		t.Fatalf("add: %v", err)
	}

	if _, ok := manager.GetForClient("client-b", first.ID); ok {
		t.Fatal("client-b read client-a's snapshot")
	}
	got, ok := manager.GetForClient("client-a", first.ID)
	if !ok {
		t.Fatal("client-a could not read its snapshot")
	}
	if string(got.Data) != "a" {
		t.Fatalf("snapshot data = %q, want %q", got.Data, "a")
	}
	if _, ok := manager.GetForClient("", first.ID); ok {
		t.Fatal("empty client read a snapshot")
	}
	if _, ok := manager.GetForClient("client-a", ""); ok {
		t.Fatal("empty snapshot id was found")
	}
}

func TestCopiesData(t *testing.T) {
	manager := New(10)
	payload := []byte("original")

	info, err := manager.Add("client", payload)
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	payload[0] = 'X'

	got, ok := manager.Get(info.ID)
	if !ok {
		t.Fatal("snapshot missing")
	}
	if string(got.Data) != "original" {
		t.Fatalf("stored data = %q, want %q", got.Data, "original")
	}

	got.Data[0] = 'Y'
	again, _ := manager.Get(info.ID)
	if string(again.Data) != "original" {
		t.Fatalf("returned data aliases storage: %q", again.Data)
	}
}

func TestEmptyInputs(t *testing.T) {
	manager := New(1)

	if _, err := manager.Add("", []byte("data")); err != ErrEmptyClient {
		t.Fatalf("empty client error = %v", err)
	}
	if _, err := manager.Add("client", nil); err != ErrEmptyData {
		t.Fatalf("empty data error = %v", err)
	}
	if manager.List("") != nil {
		t.Fatal("empty client list is not nil")
	}
	if manager.Delete("", "id") {
		t.Fatal("empty delete succeeded")
	}
}

func TestServiceLoadUsesGlobalID(t *testing.T) {
	manager := New(10)
	service := NewService(manager)

	data := []byte(`{"op":"snapshot","version":1,"nodes":[],"edges":[]}`)
	info, err := manager.Add("client-a", data)
	if err != nil {
		t.Fatalf("add: %v", err)
	}

	loaded, err := service.Load(info.ID)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if string(loaded) != string(data) {
		t.Fatalf("loaded data = %q, want %q", loaded, data)
	}

	if _, err := service.Load("missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing load error = %v, want %v", err, ErrNotFound)
	}
}

func TestSnapshotHasNodes(t *testing.T) {
	for _, test := range []struct {
		name string
		data string
		want bool
	}{
		{name: "empty", data: `{"nodes":[],"edges":[]}`, want: false},
		{name: "nodes", data: `{"nodes":[{"id":"n1","plugin":"surge-xt"}],"edges":[]}`, want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := snapshotHasNodes([]byte(test.data))
			if err != nil {
				t.Fatalf("snapshotHasNodes: %v", err)
			}
			if got != test.want {
				t.Fatalf("snapshotHasNodes = %v, want %v", got, test.want)
			}
		})
	}

	if _, err := snapshotHasNodes([]byte("not json")); err == nil {
		t.Fatal("invalid snapshot data did not return an error")
	}
}
