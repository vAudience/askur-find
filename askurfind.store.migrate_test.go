// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

// An index of an unknown schema version is dropped and rebuilt; NeedsReindex
// reports it.

import (
	"context"
	"database/sql"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// pragmaJournalModeRead reads back the persistent journal mode (test-only).
const pragmaJournalModeRead = `PRAGMA journal_mode`

// unversionedDDL stands for an index without a version: a memos table at
// user_version 0.
const unversionedDDL = `
CREATE TABLE memos (
  memo_id TEXT PRIMARY KEY, path TEXT NOT NULL, mtime INTEGER NOT NULL,
  memo_hash TEXT NOT NULL, supersedes TEXT NOT NULL, tags TEXT NOT NULL
);
INSERT INTO memos VALUES ('mem_legacy', '/x/legacy.memo.md', 1, 'h', '[]', '[]');
`

// writeRawIndexDB makes an index.db with the given DDL and user_version,
// without OpenStore, which would stamp its own.
func writeRawIndexDB(t *testing.T, folder, ddl string, userVersion int) {
	t.Helper()
	db, err := sql.Open(sqliteDriver, "file:"+folder+"/"+indexDBFilename+dsnSuffix)
	require.NoError(t, err)
	if ddl != "" {
		_, err = db.Exec(ddl)
		require.NoError(t, err)
	}
	if userVersion != 0 {
		_, err = db.Exec(pragmaUserVersionSetPrefix + strconv.Itoa(userVersion))
		require.NoError(t, err)
	}
	require.NoError(t, db.Close())
}

func readUserVersion(t *testing.T, s *Store) int {
	t.Helper()
	var v int
	require.NoError(t, s.db.QueryRow(pragmaUserVersionRead).Scan(&v))
	return v
}

func TestOpenStore_SchemaVersioning(t *testing.T) {
	tests := []struct {
		name         string
		prepare      func(t *testing.T, folder string)
		wantReindex  bool
		wantLegacyGC bool // the fabricated legacy row must be gone
	}{
		{
			name:    "a new index is stamped",
			prepare: func(t *testing.T, folder string) {},
		},
		{
			name:         "tables without a version are rebuilt",
			prepare:      func(t *testing.T, folder string) { writeRawIndexDB(t, folder, unversionedDDL, 0) },
			wantReindex:  true,
			wantLegacyGC: true,
		},
		{
			name:        "a lower version is rebuilt",
			prepare:     func(t *testing.T, folder string) { writeRawIndexDB(t, folder, unversionedDDL, schemaUserVersion-1) },
			wantReindex: true,
		},
		{
			name:        "a higher version is rebuilt",
			prepare:     func(t *testing.T, folder string) { writeRawIndexDB(t, folder, unversionedDDL, schemaUserVersion+1) },
			wantReindex: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			folder := t.TempDir()
			tt.prepare(t, folder)
			s, err := OpenStore(folder, testDim)
			require.NoError(t, err)
			t.Cleanup(func() { _ = s.Close() })

			assert.Equal(t, tt.wantReindex, s.NeedsReindex())
			assert.Equal(t, schemaUserVersion, readUserVersion(t, s))
			known, err := s.KnownMemos(context.Background())
			require.NoError(t, err)
			assert.Empty(t, known, "a rebuilt/fresh index starts empty")
		})
	}
}

func TestOpenStore_ReopenKeepsData(t *testing.T) {
	folder := t.TempDir()
	s, err := OpenStore(folder, testDim)
	require.NoError(t, err)
	assert.False(t, s.NeedsReindex())
	ingestFixture(t, s, newFakeEmbedder(testDim), baseFM("mem_keep"), "survives a clean reopen")
	require.NoError(t, s.Close())

	s2, err := OpenStore(folder, testDim)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s2.Close() })
	assert.False(t, s2.NeedsReindex(), "matching user_version must not rebuild")
	known, err := s2.KnownMemos(context.Background())
	require.NoError(t, err)
	assert.Len(t, known, 1, "opening again keeps the index")
}

func TestOpenStore_WALJournalMode(t *testing.T) {
	s, err := OpenStore(t.TempDir(), testDim)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.Close() })
	var mode string
	require.NoError(t, s.db.QueryRow(pragmaJournalModeRead).Scan(&mode))
	assert.Equal(t, "wal", mode, "the index runs in WAL mode")
}

func TestCollection_NeedsReindex_ReconcileRepopulates(t *testing.T) {
	dir := setupCollectionFolder(t)
	// An index without a version, before the collection is first opened.
	writeRawIndexDB(t, dir, unversionedDDL, 0)

	c := openTestCollection(t, dir)
	assert.True(t, c.NeedsReindex(), "it is dropped and flagged")
	chunks, err := c.List(context.Background(), ListRequest{})
	require.NoError(t, err)
	assert.Empty(t, chunks, "rebuilt index is empty until reconcile")

	report, err := c.Reconcile(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 2, report.Ingested, "reconcile repopulates from the memo files")
	assert.Zero(t, report.PendingEmbeds)

	chunks, err = c.List(context.Background(), ListRequest{})
	require.NoError(t, err)
	assert.NotEmpty(t, chunks)
}
