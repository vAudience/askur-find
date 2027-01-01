// SPDX-License-Identifier: AGPL-3.0-only

// Package index keeps what has been parsed, keyed by file content, so that all
// work trees of a repository share it and only changed files are read again.
// It lives in the user's cache directory, readable by the user only, never
// inside the searched tree.
package index

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io/fs"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	_ "modernc.org/sqlite" // pure-Go driver

	"github.com/itsatony/go-cuserr"
	"github.com/vAudience/askur-find/code/parse"
	"github.com/vAudience/askur-find/code/repo"
	"github.com/vAudience/askur-find/internal/names"
)

// EnvCacheDir overrides where indexes are kept.
const EnvCacheDir = names.CacheDirEnv

// ErrCodeIndex marks every failure of the code index.
const ErrCodeIndex = "ASKUR_FIND_CODE_INDEX"

const (
	errMsgIndex  = "code index operation failed"
	metaDetail   = "detail"
	dbName       = "code-v4.db"
	dbPattern    = "code-v*.db*" // of every version, with the files beside them
	lockName     = "writer.lock"
	pragmas      = "?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=secure_delete(1)&_txlock=immediate"
	dirMode      = 0o700
	fileMode     = 0o600
	lockPoll     = 50 * time.Millisecond
	lockPatience = 2 * time.Minute
	parseBatch   = 250 // files parsed between two saves
	maxWorkers   = 4
	pageLifetime = 7 * 24 * time.Hour
)

const schema = `
CREATE TABLE IF NOT EXISTS files (
  root TEXT, path TEXT, hash TEXT, lang TEXT, skip TEXT,
  size INTEGER, mtime INTEGER, ctime INTEGER, inode INTEGER, seen INTEGER,
  PRIMARY KEY (root, path));
CREATE INDEX IF NOT EXISTS files_hash ON files(hash);
-- data holds the file's symbols in one value: a listing of the whole tree then
-- reads one row per file, not one per symbol.
CREATE TABLE IF NOT EXISTS blobs (hash TEXT, lang TEXT, status TEXT, parsers TEXT, data BLOB, PRIMARY KEY (hash, lang));
CREATE TABLE IF NOT EXISTS symbols (
  id INTEGER PRIMARY KEY, hash TEXT, lang TEXT, kind TEXT, name TEXT, lname TEXT, recv TEXT,
  signature TEXT, doc TEXT, docstart INTEGER, start INTEGER, end INTEGER);
CREATE INDEX IF NOT EXISTS symbols_blob ON symbols(hash, lang);
CREATE INDEX IF NOT EXISTS symbols_name ON symbols(lname);
CREATE VIRTUAL TABLE IF NOT EXISTS symbols_fts USING fts5(name, parts, doc, signature);
CREATE TABLE IF NOT EXISTS handles (
  handle TEXT PRIMARY KEY, root TEXT, path TEXT, hash TEXT, start INTEGER, end INTEGER,
  name TEXT, recv TEXT, span TEXT, made INTEGER);
CREATE INDEX IF NOT EXISTS handles_place ON handles(root, path);
CREATE TABLE IF NOT EXISTS pages (id TEXT PRIMARY KEY, root TEXT, payload BLOB, made INTEGER);
-- Without it a deleted row's words stay in the full-text index until a merge.
INSERT INTO symbols_fts(symbols_fts, rank) SELECT 'secure-delete', 1
  WHERE NOT EXISTS (SELECT 1 FROM symbols_fts_config WHERE k = 'secure-delete' AND v = 1);
`

// Index is the open index of one repository, seen from one root.
type Index struct {
	db   *sql.DB
	dir  string
	root string
}

func wrap(err error, detail string) error {
	return cuserr.WrapWithCustomError(err, cuserr.ErrorCategoryInternal, ErrCodeIndex, errMsgIndex).
		WithMetadata(metaDetail, detail+": "+err.Error())
}

// Open opens (and creates) the index for r.
func Open(ctx context.Context, r *repo.Repo) (*Index, error) {
	dir, err := cacheDir(r)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, dbName)
	ix := &Index{dir: dir, root: r.Root}
	// Schema creation is a write: one process at a time.
	unlock, err := ix.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	removeOthers(dir)
	if ix.db, err = openDB(ctx, path); Damaged(err) {
		remove(path)
		ix.db, err = openDB(ctx, path)
	}
	if err != nil {
		return nil, wrap(err, "open "+path)
	}
	return ix, nil
}

// Damaged says whether err means the index file is broken. It is a cache: the
// answer is to throw it away and build it again.
func Damaged(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	for _, sign := range []string{"not a database", "disk image is malformed", "corruption found",
		"disk I/O error (522)", // a read past the end of a truncated or damaged file
		errPacked.Error()} {
		if strings.Contains(msg, sign) {
			return true
		}
	}
	return false
}

func remove(path string) {
	for _, side := range []string{"", "-wal", "-shm"} {
		_ = os.Remove(path + side)
	}
}

// removeOthers removes the indexes other versions left: nobody would take a file
// out of them that is kept out from now on.
func removeOthers(dir string) {
	files, _ := filepath.Glob(filepath.Join(globEscape.Replace(dir), dbPattern)) // the pattern is well formed
	for _, f := range files {
		if !strings.HasPrefix(filepath.Base(f), dbName) {
			_ = os.Remove(f)
		}
	}
}

var globEscape = strings.NewReplacer(`\`, `\\`, `*`, `\*`, `?`, `\?`, `[`, `\[`)

// Discard closes a damaged index and removes it; the next Open starts anew.
func (ix *Index) Discard(ctx context.Context) error {
	unlock, err := ix.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	_ = ix.db.Close()
	remove(filepath.Join(ix.dir, dbName))
	return nil
}

func openDB(ctx context.Context, path string) (*sql.DB, error) {
	// Create the file first: SQLite gives its sidecar files the same mode.
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, fileMode)
	if err != nil {
		return nil, err
	}
	_ = f.Close()
	// Escaped: a "?" or "#" in the directory is part of the name.
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: path}).String()+pragmas)
	if err != nil {
		return nil, err
	}
	// Writing the schema reads the file: a damaged one is noticed here.
	if _, err := db.ExecContext(ctx, schema); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// cacheDir makes the directory of this repository's index and makes sure it is
// the caller's own and outside what is searched.
func cacheDir(r *repo.Repo) (string, error) {
	base, err := names.CacheDir()
	if err == nil {
		base, err = filepath.Abs(base)
	}
	if err != nil {
		return "", wrap(err, "cache directory")
	}
	// Where the directory really is, before anything is created there.
	real, rest := base, ""
	for {
		resolved, err := filepath.EvalSymlinks(real)
		if err == nil {
			real = filepath.Join(resolved, rest)
			break
		}
		if !errors.Is(err, fs.ErrNotExist) || filepath.Dir(real) == real {
			return "", wrap(err, "cache directory")
		}
		real, rest = filepath.Dir(real), filepath.Join(filepath.Base(real), rest)
	}
	if inside(r.Root, real) {
		return "", wrap(errors.New("it is inside the searched directory"), "set "+EnvCacheDir+" elsewhere")
	}
	sum := sha256.Sum256([]byte(r.ID))
	dir := filepath.Join(real, hex.EncodeToString(sum[:8]))
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return "", wrap(err, "create")
	}
	// In a shared place somebody else may have put a link or a directory here.
	info, err := os.Lstat(dir)
	if err != nil {
		return "", wrap(err, "check")
	}
	if st, ok := info.Sys().(*syscall.Stat_t); !info.IsDir() || !ok || int(st.Uid) != os.Getuid() {
		return "", wrap(errors.New("not a directory of your own"), dir)
	}
	if err := os.Chmod(dir, dirMode); err != nil {
		return "", wrap(err, "restrict")
	}
	return dir, nil
}

// Close closes the database.
func (ix *Index) Close() error { return ix.db.Close() }

// lock takes the writer lock of this repository's index.
func (ix *Index) lock(ctx context.Context) (func(), error) {
	f, err := os.OpenFile(filepath.Join(ix.dir, lockName), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, fileMode)
	if err != nil {
		return nil, wrap(err, "lock file")
	}
	ctx, cancel := context.WithTimeout(ctx, lockPatience)
	defer cancel()
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() { _ = f.Close() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			_ = f.Close()
			return nil, wrap(err, "lock")
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, wrap(ctx.Err(), "another process is indexing")
		case <-time.After(lockPoll):
		}
	}
}

func (ix *Index) cache(ctx context.Context) (map[string]repo.Cached, error) {
	rows, err := ix.db.QueryContext(ctx, `SELECT path, hash, skip, size, mtime, ctime, inode, seen FROM files WHERE root = ?`, ix.root)
	if err != nil {
		return nil, wrap(err, "read cache")
	}
	defer func() { _ = rows.Close() }()
	out := map[string]repo.Cached{}
	for rows.Next() {
		var p string
		var c repo.Cached
		var inode int64
		if err := rows.Scan(&p, &c.Hash, &c.Skip, &c.Stat.Size, &c.Stat.MtimeNs, &c.Stat.CtimeNs, &inode, &c.SeenNs); err != nil {
			return nil, wrap(err, "read cache")
		}
		c.Stat.Inode = uint64(inode) // #nosec G115 -- round trip of the same bits.
		out[p] = c
	}
	return out, rows.Err()
}

type blobKey struct{ hash, lang string }

type parsed struct {
	key     blobKey
	status  string
	symbols []parse.Symbol
}

// Refresh scans the tree and brings the index up to date with it. Only files
// whose content is not yet known are parsed.
func (ix *Index) Refresh(ctx context.Context, r *repo.Repo) (*repo.State, error) {
	unlock, err := ix.lock(ctx)
	if err != nil {
		return nil, err
	}
	defer unlock()
	cache, err := ix.cache(ctx)
	if err != nil {
		return nil, err
	}
	started := time.Now().UnixNano()
	state, err := r.Scan(ctx, cache)
	if err != nil {
		return nil, err
	}
	known, err := ix.knownBlobs(ctx)
	if err != nil {
		return nil, err
	}
	var todo []repo.File
	present := map[string]bool{}
	changed := map[string]repo.File{}
	for _, f := range state.Files {
		present[f.Path] = true
		c, ok := cache[f.Path]
		// The last case settles a "racy" entry so it is not hashed for ever.
		if !ok || c.Hash != f.Hash || c.Skip != f.Skip || c.Stat != f.Stat ||
			(c.SeenNs-f.Stat.MtimeNs <= int64(repo.RacyWindow) && started-f.Stat.MtimeNs > int64(repo.RacyWindow)) {
			changed[f.Path] = f
		}
		k := blobKey{f.Hash, parse.Grammar(f.Path, f.Lang)}
		if f.Skip == "" && f.Lang != "" && !known[k] {
			known[k] = true
			todo = append(todo, f)
		}
	}
	var gone []string
	for p := range cache {
		if !present[p] {
			gone = append(gone, p)
		}
	}
	if len(changed)+len(gone)+len(todo) == 0 {
		return state, nil
	}
	// Saved in batches, so that an interrupted first pass is not lost.
	for batch := range slices.Chunk(todo, parseBatch) {
		results, err := parseAll(ctx, r, batch)
		if err != nil {
			return nil, err
		}
		for _, f := range batch {
			changed[f.Path] = f
		}
		if err := ix.store(ctx, results, batch, nil, started, false); err != nil {
			return nil, err
		}
		for _, f := range batch {
			delete(changed, f.Path)
		}
	}
	// Cleaning up looks at the whole index, so it is done once, at the end.
	return state, ix.store(ctx, nil, slices.Collect(maps.Values(changed)), gone, started, true)
}

func (ix *Index) knownBlobs(ctx context.Context) (map[blobKey]bool, error) {
	rows, err := ix.db.QueryContext(ctx, `SELECT hash, lang FROM blobs WHERE parsers = ?`, parse.Parsers)
	if err != nil {
		return nil, wrap(err, "read blobs")
	}
	defer func() { _ = rows.Close() }()
	out := map[blobKey]bool{}
	for rows.Next() {
		var k blobKey
		if err := rows.Scan(&k.hash, &k.lang); err != nil {
			return nil, wrap(err, "read blobs")
		}
		out[k] = true
	}
	return out, rows.Err()
}

func parseAll(ctx context.Context, r *repo.Repo, files []repo.File) ([]parsed, error) {
	out := make([]parsed, len(files))
	var wg sync.WaitGroup
	next := make(chan int)
	for range min(maxWorkers, runtime.GOMAXPROCS(0)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				f := files[i]
				src, err := r.Read(f.Path)
				// Changed or gone since the scan: leave it for the next run.
				if err != nil || r.HashBytes(src) != f.Hash {
					continue
				}
				grammar := parse.Grammar(f.Path, f.Lang)
				symbols, status := parse.File(grammar, src)
				if status == parse.StatusBusy {
					continue // left for the next run
				}
				out[i] = parsed{blobKey{f.Hash, grammar}, status, symbols}
			}
		}()
	}
	for i := range files {
		if ctx.Err() != nil {
			break
		}
		next <- i
	}
	close(next)
	wg.Wait()
	return out, ctx.Err()
}

func (ix *Index) store(ctx context.Context, results []parsed, changed []repo.File, gone []string, seen int64, last bool) error {
	tx, err := ix.db.BeginTx(ctx, nil)
	if err != nil {
		return wrap(err, "begin")
	}
	defer func() { _ = tx.Rollback() }()
	exec := func(query string, args ...any) {
		if err == nil {
			_, err = tx.ExecContext(ctx, query, args...)
		}
	}
	for _, p := range results {
		if p.key.hash == "" {
			continue
		}
		exec(`DELETE FROM symbols_fts WHERE rowid IN (SELECT id FROM symbols WHERE hash = ? AND lang = ?)`, p.key.hash, p.key.lang)
		exec(`DELETE FROM symbols WHERE hash = ? AND lang = ?`, p.key.hash, p.key.lang)
		exec(`INSERT OR REPLACE INTO blobs VALUES (?, ?, ?, ?, ?)`, p.key.hash, p.key.lang, p.status, parse.Parsers, encodeSymbols(p.symbols))
		for _, s := range p.symbols {
			if err != nil {
				break
			}
			var res sql.Result
			res, err = tx.ExecContext(ctx, `INSERT INTO symbols (hash, lang, kind, name, lname, recv, signature, doc, docstart, start, end)
				VALUES (?,?,?,?,?,?,?,?,?,?,?)`, p.key.hash, p.key.lang, s.Kind, s.Name, strings.ToLower(s.Name), s.Recv,
				s.Signature, s.Doc, s.DocStart, s.Start, s.End)
			if err == nil {
				var id int64
				id, err = res.LastInsertId()
				exec(`INSERT INTO symbols_fts (rowid, name, parts, doc, signature) VALUES (?,?,?,?,?)`,
					id, s.Name, strings.Join(Words(s.Recv+" "+s.Name), " "), s.Doc, strings.Join(Words(s.Signature), " "))
			}
		}
	}
	for _, f := range changed {
		exec(`INSERT OR REPLACE INTO files VALUES (?,?,?,?,?,?,?,?,?,?)`, ix.root, f.Path, f.Hash, parse.Grammar(f.Path, f.Lang), f.Skip,
			f.Stat.Size, f.Stat.MtimeNs, f.Stat.CtimeNs, int64(f.Stat.Inode), seen) // #nosec G115 -- same bits.
	}
	withheld := slices.Clone(gone)
	for _, f := range changed {
		if f.Skip != "" {
			withheld = append(withheld, f.Path)
		}
	}
	for _, p := range gone {
		exec(`DELETE FROM files WHERE root = ? AND path = ?`, ix.root, p)
	}
	if err == nil && len(withheld) > 0 {
		err = ix.forget(ctx, tx, withheld)
	}
	// Content no work tree holds any more, and old result pages.
	if last {
		const orphan = `NOT EXISTS (SELECT 1 FROM files f WHERE f.hash = x.hash AND f.lang = x.lang AND f.skip = '')`
		exec(`DELETE FROM symbols_fts WHERE rowid IN (SELECT x.id FROM symbols x WHERE ` + orphan + `)`)
		exec(`DELETE FROM symbols AS x WHERE ` + orphan)
		exec(`DELETE FROM blobs AS x WHERE ` + orphan)
	}
	old := time.Now().Add(-pageLifetime).UnixNano()
	exec(`DELETE FROM pages WHERE made < ?`, old)
	exec(`DELETE FROM handles WHERE made < ?`, old)
	if err == nil {
		err = tx.Commit()
	}
	if err == nil && len(withheld) > 0 {
		// The log beside the database still holds what was deleted. While somebody
		// reads it stays, and goes when the last one closes the index.
		_, err = ix.db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	}
	if err != nil {
		return wrap(err, "write")
	}
	return nil
}

// forget deletes what is remembered of these paths of ix.root: places in them and
// kept answers, which may quote them. An index can know the same files from a
// directory further up or down too, and from a work tree that is gone.
func (ix *Index) forget(ctx context.Context, tx *sql.Tx, paths []string) error {
	rows, err := tx.QueryContext(ctx, `SELECT root FROM files UNION SELECT root FROM handles UNION SELECT root FROM pages`)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	var roots []string
	for rows.Next() {
		var root string
		if err := rows.Scan(&root); err != nil {
			return err
		}
		roots = append(roots, root)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	exec := func(query string, args ...any) {
		if err == nil {
			_, err = tx.ExecContext(ctx, query, args...)
		}
	}
	for _, root := range roots {
		if _, statErr := os.Lstat(root); errors.Is(statErr, fs.ErrNotExist) {
			for _, table := range []string{"files", "handles", "pages"} {
				exec(`DELETE FROM `+table+` WHERE root = ?`, root)
			}
			continue
		}
		if !inside(ix.root, root) && !inside(root, ix.root) {
			continue
		}
		exec(`DELETE FROM pages WHERE root = ?`, root)
		for _, p := range paths {
			rel, relErr := filepath.Rel(root, filepath.Join(ix.root, p))
			if relErr != nil {
				continue
			}
			// A place in a file that was deleted stays, for the answer that it is gone.
			if _, statErr := os.Lstat(filepath.Join(root, rel)); !errors.Is(statErr, fs.ErrNotExist) {
				exec(`DELETE FROM handles WHERE root = ? AND path = ?`, root, filepath.ToSlash(rel))
			}
			if root != ix.root {
				exec(`DELETE FROM files WHERE root = ? AND path = ?`, root, filepath.ToSlash(rel))
			}
		}
	}
	return err
}

// inside says whether path is dir or lies below it.
func inside(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
