package cache

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/attmonk/attmonk-plugin-dispatcharr/internal/model"
)

func TestFileSnapshotStorageRoundTripsCatalogSnapshot(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "catalog-snapshot.json")
	storage := NewFileSnapshotStorage(path)
	snapshot := Snapshot{
		ConfigKey: "config:123",
		Catalog: model.CatalogState{
			Source:   model.LiveTVSource(model.SourceModeDirectLogin),
			Channels: []model.Channel{{ID: "channel:1", Name: "News"}},
			Programs: []model.Program{{ID: "program:1", ChannelID: "channel:1", Title: "Morning News"}},
			Health:   model.SyncHealth{LastSuccessUnix: 100},
		},
		Health: model.SyncHealth{LastSuccessUnix: 100},
	}

	if _, err := storage.Save(snapshot); err != nil {
		t.Fatalf("save snapshot: %v", err)
	}
	loaded, ok, err := storage.Load()
	if err != nil {
		t.Fatalf("load snapshot: %v", err)
	}
	if !ok {
		t.Fatal("expected saved snapshot to load")
	}
	if loaded.ConfigKey != snapshot.ConfigKey {
		t.Fatalf("expected config key %q, got %q", snapshot.ConfigKey, loaded.ConfigKey)
	}
	if len(loaded.Catalog.Channels) != 1 || loaded.Catalog.Channels[0].ID != "channel:1" {
		t.Fatalf("unexpected loaded channels: %+v", loaded.Catalog.Channels)
	}
	programs, err := loaded.ProgramQuery(context.Background(), nil, math.MinInt64, math.MaxInt64)
	if err != nil || len(programs) != 1 || programs[0].ID != "program:1" {
		t.Fatalf("unexpected loaded programs: %+v", loaded.Catalog.Programs)
	}
	info, err := os.Stat(storage.Path())
	if err != nil {
		t.Fatalf("stat snapshot: %v", err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("expected private snapshot permissions 0600, got %04o", got)
	}
}

func TestFileSnapshotStorageSkipsEmptySnapshots(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "catalog-snapshot.json")
	storage := NewFileSnapshotStorage(path)
	if _, err := storage.Save(Snapshot{}); err != nil {
		t.Fatalf("save empty snapshot: %v", err)
	}
	_, ok, err := storage.Load()
	if err != nil {
		t.Fatalf("load empty snapshot: %v", err)
	}
	if ok {
		t.Fatal("expected empty snapshot not to be persisted")
	}
}

func TestFileSnapshotStorageKeepsProgramGuideFlags(t *testing.T) {
	t.Parallel()

	storage := NewFileSnapshotStorage(filepath.Join(t.TempDir(), "catalog-snapshot.json"))
	snapshot := Snapshot{
		ConfigKey: "config:flags",
		Catalog: model.CatalogState{
			Source:   model.LiveTVSource(model.SourceModeDirectLogin),
			Channels: []model.Channel{{ID: "channel:1", Name: "News"}},
			Programs: []model.Program{
				{ID: "program:1", ChannelID: "channel:1", Title: "Flagged", StartUnix: 100, EndUnix: 200, IsNew: true, IsRepeat: true, IsPremiere: true, IsFlaggedLive: true},
				{ID: "program:2", ChannelID: "channel:1", Title: "Plain", StartUnix: 200, EndUnix: 300},
			},
		},
	}
	if _, err := storage.Save(snapshot); err != nil {
		t.Fatalf("save snapshot: %v", err)
	}
	loaded, ok, err := storage.Load()
	if err != nil || !ok {
		t.Fatalf("load snapshot: ok=%v err=%v", ok, err)
	}
	programs, err := loaded.ProgramQuery(context.Background(), nil, math.MinInt64, math.MaxInt64)
	if err != nil || len(programs) != 2 {
		t.Fatalf("query programs: %+v %v", programs, err)
	}
	byID := map[string]model.Program{}
	for _, program := range programs {
		byID[program.ID] = program
	}
	if flagged := byID["program:1"]; !flagged.IsNew || !flagged.IsRepeat || !flagged.IsPremiere || !flagged.IsFlaggedLive {
		t.Fatalf("flags lost in the store: %+v", flagged)
	}
	if plain := byID["program:2"]; plain.IsNew || plain.IsRepeat || plain.IsPremiere || plain.IsFlaggedLive {
		t.Fatalf("unexpected flags on a plain programme: %+v", plain)
	}
}
