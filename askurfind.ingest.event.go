// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/itsatony/go-cuserr"
)

// Incremental ingest of append-only JSONL event logs.
//
// Per file (= segment, id = basename without .jsonl) the index keeps the byte
// offset it has consumed — always at a line boundary — and the sha256 of
// EXACTLY the bytes before it. Each run re-hashes that prefix (one sequential
// read) and refuses the file with ASKUR_FIND_SEGMENT_PREFIX_CHANGED if it no longer
// matches or the file got shorter: an append-only log whose indexed part
// changed is an integrity event, never something to re-index silently. A
// rebuild is explicit (DeleteEventSegments, then ingest again from byte 0).
//
// Past the prefix, only COMPLETE lines (ending in '\n') are consumed; an
// unterminated tail is left for the next run (the writer may be mid-append).
// Lines are committed in windows: each window's documents, issues and the
// advanced offset+hash land in one transaction, so the stored offset never
// disagrees with the stored rows.

// Event ingest tuning.
const (
	defaultEventMaxLineBytes = 1 << 20  // per line, without its newline
	eventWindowLines         = 256      // complete lines per committed window
	eventReadBufBytes        = 64 << 10 // bufio buffer
	eventNeutralSignal       = 0.5      // confidence/importance: rerank-neutral (centered boost)
	lineFeed                 = '\n'

	fmtDetailShorter   = "file is %d bytes, shorter than its indexed prefix of %d bytes"
	fmtDetailHash      = "sha256 of the first %d bytes no longer matches the indexed prefix"
	fmtDetailMovedFrom = "segment already indexed from %s, which still exists"
	errDetailEmptySeg  = "empty segment id (file name is only the .jsonl suffix)"
)

// emptySHA256 is the prefix hash of a never-read file (offset 0).
var emptySHA256 = hexSHA256(nil)

// errNotEventFile guards IngestEventFile against non-.jsonl paths.
var errNotEventFile = errors.New("not a " + EventFileSuffix + " file")

// WithEvents arms event ingest on this ingester (folder sync then also walks
// *.jsonl). onUnknownField is the collection's validation.on_unknown_field.
func (ing *Ingester) WithEvents(cfg EventsConfig, onUnknownField string) *Ingester {
	if cfg.MaxLineBytes == 0 {
		cfg.MaxLineBytes = defaultEventMaxLineBytes
	}
	if cfg.Schema == 0 {
		cfg.Schema = EventSchemaVersion
	}
	cfg.Enabled = true
	ing.eventsCfg = cfg
	ing.onUnknownField = onUnknownField
	return ing
}

// segmentIDOf is the segment id of an event file: its basename without .jsonl.
func segmentIDOf(path string) string {
	return strings.TrimSuffix(filepath.Base(path), EventFileSuffix)
}

// isRefusal reports whether err is a per-file refusal (the folder sync records
// it and continues; IngestEventFile returns it).
func isRefusal(err error) bool {
	return cuserr.IsErrorCode(err, errCodeSegmentPrefixChanged) || cuserr.IsErrorCode(err, errCodeSegmentConflict)
}

// refusalOf converts a refusal error into its report entry.
func refusalOf(err error, path string) SegmentRefusal {
	r := SegmentRefusal{Path: path, Segment: segmentIDOf(path), Detail: err.Error()}
	var ce *cuserr.CustomError
	if errors.As(err, &ce) {
		r.Code = ce.Code
		if d, ok := ce.GetMetadata(metaKeyDetail); ok {
			r.Detail = d
		}
	}
	return r
}

// eventRun carries one file's ingest state across windows.
type eventRun struct {
	ing     *Ingester
	rep     *EventIngestReport
	path    string // as the caller gave it (reports, error messages)
	relPath string // canonical, collection-relative, slash-separated (stored)
	segment string
	subpath string
	mtime   int64
	hasher  hash.Hash
	pos     int64
	lineNo  int
	seenIDs map[string]int // id → line, this run (covers the uncommitted window)
	win     *eventWindow
	// repoint: the segment is known under another (vanished) path — commit
	// the new path even when no new line arrived.
	repoint bool
}

// ingestEventFile runs the incremental algorithm on one file. Refusals come
// back as ASKUR_FIND_SEGMENT_PREFIX_CHANGED / ASKUR_FIND_SEGMENT_CONFLICT errors with the
// index untouched; a strict-mode bad line comes back as
// ASKUR_FIND_EVENT_LINE_MALFORMED after committing everything before it.
func (ing *Ingester) ingestEventFile(ctx context.Context, folder, path string, rep *EventIngestReport) error {
	rep.Files++
	segment := segmentIDOf(path)
	if segment == "" {
		return newSegmentConflictError(path, segment, errDetailEmptySeg)
	}
	absFolder, rel, err := canonicalEventRel(folder, path)
	if err != nil {
		return wrapFolderInvalidError(errFileOutsideCollection, path)
	}
	state, known, err := ing.store.eventFileState(ctx, segment)
	if err != nil {
		return err
	}
	if known {
		// Same segment id at another canonical path: a MOVE (old path gone —
		// the prefix check below still guards the content) or a CONFLICT
		// (both exist and are different files).
		if storedRel := canonicalStoredRel(absFolder, state.Path); storedRel != rel {
			old := filepath.Join(absFolder, filepath.FromSlash(storedRel))
			if oldInfo, statErr := os.Stat(old); statErr == nil {
				if newInfo, err := os.Stat(path); err != nil || !os.SameFile(oldInfo, newInfo) {
					return newSegmentConflictError(path, segment, fmt.Sprintf(fmtDetailMovedFrom, storedRel))
				}
			}
		}
	}
	f, err := openRegular(path)
	if err != nil {
		return wrapEventFileError(err, path)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return wrapEventFileError(err, path)
	}

	run := &eventRun{
		ing: ing, rep: rep, path: path, relPath: rel, segment: segment, subpath: relSubpath(rel),
		mtime: info.ModTime().Unix(), hasher: sha256.New(), seenIDs: map[string]int{},
	}
	prevSHA := emptySHA256
	if known {
		if err := run.verifyPrefix(f, info.Size(), state); err != nil {
			return err
		}
		prevSHA = state.PrefixSHA256
		run.pos, run.lineNo = state.ByteOffset, state.Lines
		run.repoint = state.Path != rel // moved, or a non-canonical stored path to rewrite
	}
	run.win = run.newWindow(run.pos, prevSHA)
	return run.consume(ctx, bufio.NewReaderSize(f, eventReadBufBytes))
}

// canonicalEventRel resolves an event file to its canonical path relative to
// the collection folder: both made absolute, the folder and the file's
// directory symlink-evaluated, the result cleaned and slash-separated. So
// "dir/./seg.jsonl", a cwd-relative CLI path, an absolute library path and a
// path through a symlinked folder all name ONE segment file. Returns the
// canonical folder too. Errors when the file is outside the folder.
func canonicalEventRel(folder, path string) (absFolder, rel string, err error) {
	absFolder = canonicalDir(folder)
	absPath, err := filepath.Abs(path)
	if err != nil {
		return "", "", err
	}
	resolved := filepath.Join(canonicalDir(filepath.Dir(absPath)), filepath.Base(absPath))
	r, err := filepath.Rel(absFolder, resolved)
	if err != nil {
		return "", "", err
	}
	if r == parentDirPrefix || strings.HasPrefix(r, parentDirPrefix+string(filepath.Separator)) {
		return "", "", errFileOutsideCollection
	}
	return absFolder, filepath.ToSlash(r), nil
}

// canonicalDir is the absolute, symlink-evaluated form of dir (absolute only
// when evaluation fails, e.g. the directory vanished).
func canonicalDir(dir string) string {
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = filepath.Clean(dir)
	}
	if eval, err := filepath.EvalSymlinks(abs); err == nil {
		return eval
	}
	return abs
}

// canonicalStoredRel normalizes a stored segment path: canonical relative paths
// pass through; any other form is resolved the same way and rewritten on the
// next commit.
func canonicalStoredRel(absFolder, stored string) string {
	if !filepath.IsAbs(stored) {
		clean := filepath.Clean(filepath.FromSlash(stored))
		if !strings.HasPrefix(clean, parentDirPrefix) {
			if _, err := os.Stat(filepath.Join(absFolder, clean)); err == nil {
				return filepath.ToSlash(clean)
			}
		}
	}
	if _, rel, err := canonicalEventRel(absFolder, stored); err == nil {
		return rel
	}
	return filepath.ToSlash(filepath.Clean(stored))
}

// relSubpath is the folder-relative directory of a canonical relative path
// ("" at the collection root).
func relSubpath(rel string) string {
	if dir := filepath.ToSlash(filepath.Dir(filepath.FromSlash(rel))); dir != "." {
		return dir
	}
	return ""
}

// verifyPrefix re-hashes the indexed prefix and refuses on any mismatch.
func (r *eventRun) verifyPrefix(f *os.File, size int64, st EventSegmentState) error {
	if size < st.ByteOffset {
		return newSegmentPrefixChangedError(r.path, r.segment, fmt.Sprintf(fmtDetailShorter, size, st.ByteOffset))
	}
	if _, err := io.CopyN(r.hasher, f, st.ByteOffset); err != nil {
		if errors.Is(err, io.EOF) {
			return newSegmentPrefixChangedError(r.path, r.segment, fmt.Sprintf(fmtDetailShorter, size, st.ByteOffset))
		}
		return wrapEventFileError(err, r.path)
	}
	if hex.EncodeToString(r.hasher.Sum(nil)) != st.PrefixSHA256 {
		return newSegmentPrefixChangedError(r.path, r.segment, fmt.Sprintf(fmtDetailHash, st.ByteOffset))
	}
	return nil
}

func (r *eventRun) newWindow(prevOffset int64, prevSHA string) *eventWindow {
	return &eventWindow{
		segment: r.segment, path: r.relPath, mtime: r.mtime,
		prevOffset: prevOffset, prevSHA256: prevSHA, offset: prevOffset, prefixSHA256: prevSHA,
		lines: r.lineNo,
	}
}

// consume reads complete lines past the prefix, committing every
// eventWindowLines lines and once at the end.
func (r *eventRun) consume(ctx context.Context, rd *bufio.Reader) error {
	startPos := r.pos
	maxBytes := r.ing.eventsCfg.MaxLineBytes
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		snap, err := snapshotHash(r.hasher)
		if err != nil {
			return wrapEventFileError(err, r.path)
		}
		ln, err := readEventLine(rd, r.hasher, maxBytes)
		if err != nil {
			return wrapEventFileError(err, r.path)
		}
		if !ln.complete {
			if ln.n > 0 {
				r.rep.PartialTails++
				if err := restoreHash(r.hasher, snap); err != nil {
					return wrapEventFileError(err, r.path)
				}
			}
			break
		}
		lineStart := r.pos
		r.pos += ln.n
		r.lineNo++
		iss, err := r.classify(ctx, ln, lineStart)
		if err != nil {
			return err
		}
		if iss != nil && r.ing.eventsCfg.Strict {
			// Strict: commit everything BEFORE the bad line, never past it —
			// the line keeps blocking the file until it is fixed or rebuilt.
			r.pos, r.lineNo = lineStart, r.lineNo-1
			if err := restoreHash(r.hasher, snap); err != nil {
				return wrapEventFileError(err, r.path)
			}
			r.rep.Issues = append(r.rep.Issues, *iss)
			if err := r.commit(ctx); err != nil {
				return err
			}
			return newEventLineError(*iss)
		}
		r.win.offset, r.win.lines = r.pos, r.lineNo
		if len(r.win.docs)+len(r.win.issues) >= eventWindowLines {
			if err := r.commit(ctx); err != nil {
				return err
			}
		}
	}
	if r.pos == startPos {
		r.rep.Unchanged++
		if !r.repoint {
			return nil
		}
	}
	return r.commit(ctx)
}

// classify turns one complete line into a document, a blank, or an issue
// (added to the window and the report). It returns the line's error-severity
// issue (nil otherwise) so strict mode can stop on it.
func (r *eventRun) classify(ctx context.Context, ln eventLine, lineStart int64) (*EventLineIssue, error) {
	newIssue := func(id, field, detail, sev string) EventLineIssue {
		return EventLineIssue{Path: r.path, Segment: r.segment, Line: r.lineNo, ByteOffset: lineStart,
			EventID: id, Field: field, Detail: detail, Severity: sev}
	}
	if ln.oversized {
		iss := newIssue("", evFieldLine, evDetailOversized, EventIssueError)
		return r.reject(iss), nil
	}
	if len(strings.TrimSpace(string(ln.content))) == 0 {
		r.rep.BlankLines++
		return nil, nil
	}
	p := parseEventLine(ln.content, r.ing.onUnknownField, r.ing.eventsCfg.Schema)
	if p.ev == nil {
		return r.reject(newIssue(p.eventID, p.issueField, p.issueDetail, EventIssueError)), nil
	}
	if detail, err := r.duplicateDetail(ctx, p.ev.ID); err != nil {
		return nil, err
	} else if detail != "" {
		return r.reject(newIssue(p.ev.ID, evFieldID, detail, EventIssueError)), nil
	}
	if p.warn != "" {
		w := newIssue(p.ev.ID, evFieldJSON, p.warn, EventIssueWarn)
		r.win.issues = append(r.win.issues, w)
		r.rep.Warnings = append(r.rep.Warnings, w)
	}
	r.seenIDs[p.ev.ID] = r.lineNo
	r.win.docs = append(r.win.docs, r.buildDoc(p.ev, ln.content, lineStart))
	return nil, nil
}

// reject records an error-severity issue in the window and the report.
func (r *eventRun) reject(iss EventLineIssue) *EventLineIssue {
	if !r.ing.eventsCfg.Strict {
		r.win.issues = append(r.win.issues, iss)
		r.win.errorIssues++
		r.rep.Issues = append(r.rep.Issues, iss)
	}
	return &iss
}

// duplicateDetail returns a non-empty detail when id is already taken — in
// this run or anywhere in the index (an append-only log never repeats an id).
func (r *eventRun) duplicateDetail(ctx context.Context, id string) (string, error) {
	if line, ok := r.seenIDs[id]; ok {
		return fmt.Sprintf(evDetailDuplicateRun, line), nil
	}
	kind, seg, line, ok, err := r.ing.store.eventIDOwner(ctx, id)
	if err != nil || !ok {
		return "", err
	}
	if kind == DocKindEvent {
		return fmt.Sprintf(evDetailDuplicate, seg, line), nil
	}
	return fmt.Sprintf(evDetailIDTaken, kind), nil
}

// buildDoc chunks one event: empty text → ONE metadata-only chunk (filterable,
// listable, never embedded or FTS-indexed); otherwise the bounded splitter
// (normally one chunk; long text splits, every piece keeping the event id).
func (r *eventRun) buildDoc(ev *eventLineJSON, raw []byte, lineStart int64) eventDoc {
	meta := toEventMeta(ev)
	meta.Segment, meta.Line, meta.ByteOffset, meta.LineSHA256 = r.segment, r.lineNo, lineStart, hexSHA256(raw)
	cfg := r.ing.chunkCfg
	pieces := splitBounded(ev.Content.Text, cfg.MaxChunkChars, cfg.OverlapChars)
	if len(pieces) == 0 {
		meta.MetadataOnly = true
		pieces = []string{""}
	}
	fm := MemoFrontmatter{
		ID: meta.ID, CreatedAt: meta.TS, IngestedAt: time.Now().UTC(), Status: MemoStatusActive,
		Confidence: eventNeutralSignal, Importance: eventNeutralSignal,
	}
	chunks := make([]Chunk, len(pieces))
	for i, p := range pieces {
		chunks[i] = Chunk{
			ID: NewChunkID(), MemoID: meta.ID, Seq: i, Text: p, ContentHash: contentHash(p),
			Frontmatter: fm, Subpath: r.subpath, DocKind: DocKindEvent,
		}
	}
	return eventDoc{meta: meta, chunks: chunks}
}

// commit embeds the window's text chunks (outage → pending, exactly like
// memos) and writes the window atomically, then opens the next one.
func (r *eventRun) commit(ctx context.Context) error {
	w := r.win
	w.offset, w.lines = r.pos, r.lineNo
	w.prefixSHA256 = hex.EncodeToString(r.hasher.Sum(nil))
	if w.offset == w.prevOffset && !r.repoint {
		return nil // nothing consumed (strict stop on the window's first line)
	}
	r.repoint = false
	var chunks []Chunk
	var texts []string
	metaOnly := 0
	for i := range w.docs {
		if w.docs[i].meta.MetadataOnly {
			metaOnly++
			continue
		}
		for _, c := range w.docs[i].chunks {
			chunks = append(chunks, c)
			texts = append(texts, c.Text)
		}
	}
	w.vectors = map[string][]float32{}
	pending := 0
	if r.ing.embed != nil && len(chunks) > 0 {
		var err error
		if w.vectors, pending, err = r.ing.embedChunks(ctx, chunks, texts); err != nil {
			return err
		}
	}
	if err := r.ing.store.commitEventWindow(ctx, w, r.ing.embedCfg.Model, r.ing.embedCfg.Dimensions); err != nil {
		return err
	}
	r.rep.Ingested += len(w.docs)
	r.rep.MetadataOnly += metaOnly
	r.rep.PendingEmbeds += pending
	for i := range w.docs {
		r.rep.ChunkCount += len(w.docs[i].chunks)
	}
	r.win = r.newWindow(w.offset, w.prefixSHA256)
	return nil
}

// eventLine is one line read off the file.
type eventLine struct {
	content   []byte // without the trailing newline; nil when oversized
	n         int64  // bytes consumed including the newline
	oversized bool
	complete  bool // false: EOF before '\n' (partial tail)
}

// readEventLine reads one line, feeding EVERY byte into the prefix hasher
// (the caller restores a snapshot for an incomplete tail). Content beyond
// maxBytes is not buffered — an oversized line costs O(1) memory.
func readEventLine(rd *bufio.Reader, h hash.Hash, maxBytes int) (eventLine, error) {
	var ln eventLine
	var buf []byte
	for {
		frag, err := rd.ReadSlice(lineFeed)
		ln.n += int64(len(frag))
		_, _ = h.Write(frag)
		if !ln.oversized {
			if len(buf)+len(frag) > maxBytes+1 { // +1: the newline is not content
				ln.oversized, buf = true, nil
			} else {
				buf = append(buf, frag...)
			}
		}
		switch {
		case err == nil:
			ln.complete = true
			if !ln.oversized {
				ln.content = buf[:len(buf)-1]
			}
			return ln, nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF):
			return ln, nil
		default:
			return ln, err
		}
	}
}

// snapshotHash / restoreHash checkpoint the running prefix hash (sha256
// state is a few hundred bytes) so an unterminated tail or a strict stop
// never leaks into the stored prefix hash.
func snapshotHash(h hash.Hash) ([]byte, error) {
	m, ok := h.(encoding.BinaryMarshaler)
	if !ok {
		return nil, errHashNotSnapshottable
	}
	return m.MarshalBinary()
}

func restoreHash(h hash.Hash, snap []byte) error {
	u, ok := h.(encoding.BinaryUnmarshaler)
	if !ok {
		return errHashNotSnapshottable
	}
	return u.UnmarshalBinary(snap)
}

var errHashNotSnapshottable = errors.New("prefix hash state cannot be checkpointed")

func hexSHA256(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
