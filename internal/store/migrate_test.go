package store

import (
	"slices"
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

// The standalone Q&A agent is retired. A migrated database keeps neither its table nor the
// index that guarded its handoff events.
func TestMigrate_RetiredQATableIsGone(t *testing.T) {
	st := openTestPostgres(t)
	var table, index *string
	if err := st.pool.QueryRow(t.Context(),
		`SELECT to_regclass('qa_records')::text, to_regclass('idx_ticket_events_qa_handoff')::text`).Scan(&table, &index); err != nil {
		t.Fatal(err)
	}
	if table != nil || index != nil {
		t.Fatalf("retired Q&A objects still exist after migration: table=%v index=%v", table, index)
	}
}

// A migrated database records exactly the embedded files, so a restart has nothing left to run.
func TestMigrate_AppliedVersionsMatchEmbeddedMigrations(t *testing.T) {
	st := openTestPostgres(t)
	migs, err := loadEmbeddedMigrations(migrationFiles)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := st.pool.Query(t.Context(), `SELECT version, checksum FROM schema_migrations ORDER BY version`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var applied []string
	for rows.Next() {
		var version, checksum string
		if err := rows.Scan(&version, &checksum); err != nil {
			t.Fatal(err)
		}
		applied = append(applied, version)
		if len(applied) > len(migs) || migs[len(applied)-1].checksum != checksum {
			t.Fatalf("recorded checksum of %s does not match the embedded file", version)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := make([]string, 0, len(migs))
	for _, m := range migs {
		want = append(want, m.version)
	}
	if !slices.Equal(applied, want) {
		t.Fatalf("applied migrations = %v, want %v", applied, want)
	}
}
