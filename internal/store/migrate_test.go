package store

import (
	"testing"
	"testing/fstest"
)

func TestLoadEmbeddedMigrations_OrderAndChecksum(t *testing.T) {
	fsys := fstest.MapFS{
		"migrations/00002_add_col.sql": {Data: []byte("ALTER TABLE foo ADD COLUMN bar TEXT;")},
		"migrations/00001_init.sql":    {Data: []byte("CREATE TABLE foo (id TEXT);")},
		"migrations/README.md":         {Data: []byte("ignored")},
	}
	migs, err := loadEmbeddedMigrations(fsys)
	if err != nil {
		t.Fatalf("loadEmbeddedMigrations failed: %v", err)
	}
	if len(migs) != 2 {
		t.Fatalf("expected 2 sql migrations, got %d", len(migs))
	}
	if migs[0].version != "00001_init.sql" || migs[1].version != "00002_add_col.sql" {
		t.Fatalf("unexpected order: %+v", migs)
	}
	if len(migs[0].checksum) != 64 || migs[0].checksum == migs[1].checksum {
		t.Fatalf("unexpected checksums: %q %q", migs[0].checksum, migs[1].checksum)
	}

	realMigs, err := loadEmbeddedMigrations(migrationFiles)
	if err != nil || len(realMigs) == 0 || realMigs[0].version != "00001_init.sql" {
		t.Fatalf("expected real embedded migrations starting with 00001_init.sql, got %d err=%v", len(realMigs), err)
	}
}
