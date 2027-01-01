// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

// JSONL event ingest: golden ingest, incremental append, refusal of a changed
// prefix, segment lifecycle, filters, lexical-only mode, provenance on hits,
// reporting of malformed lines.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itsatony/go-cuserr"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/vAudience/askur-find/askurfindtest"
)

var updateGolden = flag.Bool("update", false, "rewrite golden files")

const (
	eventFixture          = "testdata/events/2026-10-26.jsonl"
	eventFixtureGolden    = "testdata/events/2026-10-26.golden.json"
	eventMalformedFixture = "testdata/events_malformed/2026-10-27.jsonl"
	eventFixtureSegment   = "2026-10-26"
	eventFixtureLines     = 9 // 8 events + 1 blank line
	eventFixtureEvents    = 8
)

// eventsTestConfig: events enabled, hybrid default, tiny dims for the fake.
const eventsTestConfig = `version: 1
collection: {name: "ev", short_code: "ev"}
embedding: {provider: "external", model: "m", dimensions: 16}
chunking: {strategy: "markdown_heading", heading_levels: 3, max_chunk_chars: 2000, min_chunk_chars: 40, overlap_chars: 0}
retrieval: {default_mode: "hybrid", top_k: 20}
events: {enabled: true}
validation: {on_unknown_field: "warn", on_malformed: "error"}
`

// lexicalOnlyConfig: NO embedder at all.
const lexicalOnlyConfig = `version: 1
collection: {name: "lex", short_code: "lex"}
embedding: {provider: "none"}
chunking: {strategy: "markdown_heading", heading_levels: 3, max_chunk_chars: 2000, min_chunk_chars: 40, overlap_chars: 0}
retrieval: {default_mode: "lexical", top_k: 20}
events: {enabled: true}
validation: {on_unknown_field: "warn", on_malformed: "error"}
`

func eventsFolder(t *testing.T, cfg string) string {
	t.Helper()
	dir := t.TempDir()
	writeConfig(t, dir, cfg)
	return dir
}

func copyFixture(t *testing.T, src, dir, name string) string {
	t.Helper()
	raw, err := os.ReadFile(src)
	require.NoError(t, err)
	dst := filepath.Join(dir, name)
	require.NoError(t, os.MkdirAll(filepath.Dir(dst), dirPerm))
	require.NoError(t, os.WriteFile(dst, raw, filePerm))
	return dst
}

func openEvents(t *testing.T, dir string, embed EmbeddingProvider) *Collection {
	t.Helper()
	c, err := OpenWithEmbedder(dir, embed)
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func eventsOnly() Filter { return Filter{DocKinds: []DocKind{DocKindEvent}} }

func listEventIDs(t *testing.T, c *Collection, f Filter) []string {
	t.Helper()
	chunks, err := c.List(context.Background(), ListRequest{Filter: f, Limit: -1, SortBy: SortByCreatedAt})
	require.NoError(t, err)
	seen := map[string]bool{}
	var ids []string
	for _, ch := range chunks {
		if !seen[ch.MemoID] {
			seen[ch.MemoID] = true
			ids = append(ids, ch.MemoID)
		}
	}
	return ids
}

func boolPtr(v bool) *bool { return &v }

func fileSHA(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func appendFile(t *testing.T, path, s string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, filePerm)
	require.NoError(t, err)
	_, err = f.WriteString(s)
	require.NoError(t, err)
	require.NoError(t, f.Close())
}

// eventLineJSONText builds a valid line.
func eventLineJSONText(id, ts, tier, text string) string {
	return `{"schema":1,"id":"` + id + `","ts":"` + ts + `","kind":"in","role":"user","source":"telegram:1/` + id +
		`","trust_tier":"` + tier + `","taint":{"untrusted_in":false,"sensitive_in":false},"content":{"text":"` + text + `"},"meta":{}}` + "\n"
}

// ---- golden ingest ----

// goldenEvent is the stable per-event projection compared against the golden
// file (chunk ids are random nanoIDs and ingested_at is wall-clock, so they
// are excluded).
type goldenEvent struct {
	ID           string     `json:"id"`
	TS           string     `json:"ts"`
	Line         int        `json:"line"`
	ByteOffset   int64      `json:"byte_offset"`
	LineSHA256   string     `json:"line_sha256"`
	Segment      string     `json:"segment"`
	Kind         EventKind  `json:"kind"`
	Role         EventRole  `json:"role"`
	Source       string     `json:"source"`
	Channel      string     `json:"channel"`
	SenderRef    string     `json:"sender_ref,omitempty"`
	TrustTier    TrustTier  `json:"trust_tier"`
	Taint        EventTaint `json:"taint"`
	ThreadID     string     `json:"thread_id,omitempty"`
	SessionID    string     `json:"session_id,omitempty"`
	ParentID     string     `json:"parent_id,omitempty"`
	Because      []string   `json:"because,omitempty"`
	Supersedes   string     `json:"supersedes,omitempty"`
	MetadataOnly bool       `json:"metadata_only,omitempty"`
	Chunks       int        `json:"chunks"`
	Text         string     `json:"text"`
	EmbedPending bool       `json:"embed_pending"`
}

func TestEventIngest_Golden(t *testing.T) {
	dir := eventsFolder(t, eventsTestConfig)
	path := copyFixture(t, eventFixture, dir, eventFixtureSegment+EventFileSuffix)
	c := openEvents(t, dir, askurfindtest.NewFakeEmbedder(testDim))
	ctx := context.Background()

	rep, err := c.Ingest(ctx)
	require.NoError(t, err)
	require.NotNil(t, rep.Events)
	assert.Equal(t, 1, rep.Events.Files)
	assert.Equal(t, eventFixtureEvents, rep.Events.Ingested)
	assert.Equal(t, eventFixtureEvents, rep.Events.ChunkCount, "one event = one chunk")
	assert.Equal(t, 1, rep.Events.MetadataOnly)
	assert.Equal(t, 1, rep.Events.BlankLines)
	assert.Zero(t, rep.Events.PendingEmbeds)
	assert.Empty(t, rep.Events.Issues)
	assert.Empty(t, rep.Events.Refused)
	assert.False(t, rep.HasIssues())

	// Incremental state: whole file consumed, prefix hash = sha256(file).
	states, err := c.EventSegments(ctx)
	require.NoError(t, err)
	require.Len(t, states, 1)
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, eventFixtureSegment, states[0].Segment)
	assert.Equal(t, info.Size(), states[0].ByteOffset)
	assert.Equal(t, fileSHA(t, path), states[0].PrefixSHA256)
	assert.Equal(t, eventFixtureLines, states[0].Lines)
	assert.Equal(t, eventFixtureEvents, states[0].Events)

	// Projection vs golden.
	chunks, err := c.List(ctx, ListRequest{Filter: eventsOnly(), Limit: -1, SortBy: SortByCreatedAt})
	require.NoError(t, err)
	byID := map[string]*goldenEvent{}
	var order []string
	for _, ch := range chunks {
		require.Equal(t, DocKindEvent, ch.DocKind)
		require.NotNil(t, ch.Event, "every event chunk carries provenance")
		g, ok := byID[ch.MemoID]
		if !ok {
			m := ch.Event
			g = &goldenEvent{
				ID: m.ID, TS: m.TS.Format(time.RFC3339Nano), Line: m.Line, ByteOffset: m.ByteOffset,
				LineSHA256: m.LineSHA256, Segment: m.Segment, Kind: m.Kind, Role: m.Role, Source: m.Source,
				Channel: m.Channel, SenderRef: m.SenderRef, TrustTier: m.TrustTier, Taint: m.Taint,
				ThreadID: m.ThreadID, SessionID: m.SessionID, ParentID: m.ParentID, Because: m.Because,
				Supersedes: m.Supersedes, MetadataOnly: m.MetadataOnly, Text: ch.Text, EmbedPending: ch.EmbedPending,
			}
			byID[ch.MemoID] = g
			order = append(order, ch.MemoID)
		}
		g.Chunks++
	}
	got := make([]goldenEvent, 0, len(order))
	for _, id := range order {
		got = append(got, *byID[id])
	}
	sort.Slice(got, func(i, j int) bool { return got[i].Line < got[j].Line })
	gotJSON, err := json.MarshalIndent(got, "", "  ")
	require.NoError(t, err)
	gotJSON = append(gotJSON, '\n')
	if *updateGolden {
		require.NoError(t, os.WriteFile(eventFixtureGolden, gotJSON, filePerm))
	}
	want, err := os.ReadFile(eventFixtureGolden)
	require.NoError(t, err)
	assert.Equal(t, string(want), string(gotJSON))

	// Byte offsets are exact: each event's offset points at its line.
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	for _, g := range got {
		lineEnd := strings.IndexByte(string(raw[g.ByteOffset:]), '\n')
		require.Positive(t, lineEnd)
		line := raw[g.ByteOffset : g.ByteOffset+int64(lineEnd)]
		assert.Equal(t, hexSHA256(line), g.LineSHA256, g.ID)
	}

	// Idempotent: a second ingest touches nothing.
	rep, err = c.Ingest(ctx)
	require.NoError(t, err)
	assert.Zero(t, rep.Events.Ingested)
	assert.Equal(t, 1, rep.Events.Unchanged)

	// Memo-default queries never see events (DocKinds empty = memos).
	memoView, err := c.List(ctx, ListRequest{Limit: -1})
	require.NoError(t, err)
	assert.Empty(t, memoView)
}

// ---- incremental append ----

func TestEventIngest_IncrementalAppend(t *testing.T) {
	dir := eventsFolder(t, eventsTestConfig)
	c := openEvents(t, dir, askurfindtest.NewFakeEmbedder(testDim))
	ctx := context.Background()
	path := filepath.Join(dir, "live"+EventFileSuffix)

	require.NoError(t, os.WriteFile(path, []byte(
		eventLineJSONText("evt_a1", "2026-10-26T10:00:00Z", "owner", "alpha one")+
			eventLineJSONText("evt_a2", "2026-10-26T10:00:01Z", "owner", "alpha two")), filePerm))
	rep, err := c.IngestEventFile(ctx, path)
	require.NoError(t, err)
	assert.Equal(t, 2, rep.Events.Ingested)

	// Append one complete line and a PARTIAL one (writer mid-append).
	partial := eventLineJSONText("evt_a4", "2026-10-26T10:00:03Z", "owner", "alpha four")
	appendFile(t, path, eventLineJSONText("evt_a3", "2026-10-26T10:00:02Z", "owner", "alpha three")+partial[:40])
	rep, err = c.IngestEventFile(ctx, path)
	require.NoError(t, err)
	assert.Equal(t, 1, rep.Events.Ingested, "only the NEW complete line is indexed")
	assert.Equal(t, 1, rep.Events.PartialTails, "the unterminated tail waits for the next run")

	st := segmentState(t, c, "live")
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, info.Size()-40, st.ByteOffset, "offset stops at the last complete line")
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, hexSHA256(raw[:st.ByteOffset]), st.PrefixSHA256, "hash covers EXACTLY the consumed prefix")

	// Nothing new: unchanged, no duplicates.
	rep, err = c.IngestEventFile(ctx, path)
	require.NoError(t, err)
	assert.Zero(t, rep.Events.Ingested)
	assert.Equal(t, 1, rep.Events.Unchanged)

	// Writer finishes the line.
	appendFile(t, path, partial[40:])
	rep, err = c.IngestEventFile(ctx, path)
	require.NoError(t, err)
	assert.Equal(t, 1, rep.Events.Ingested)
	assert.Empty(t, rep.Events.Issues, "no duplicate-id issue: earlier lines are never re-read")

	assert.Equal(t, []string{"evt_a1", "evt_a2", "evt_a3", "evt_a4"}, listEventIDs(t, c, eventsOnly()))
	st = segmentState(t, c, "live")
	assert.Equal(t, 4, st.Lines)
	assert.Equal(t, fileSHA(t, path), st.PrefixSHA256)
}

// TestEventIngest_WindowedCommit pushes more lines than one window so the
// multi-window path (state advanced per window) is exercised.
func TestEventIngest_WindowedCommit(t *testing.T) {
	dir := eventsFolder(t, eventsTestConfig)
	c := openEvents(t, dir, askurfindtest.NewFakeEmbedder(testDim))
	path := filepath.Join(dir, "big"+EventFileSuffix)
	var b strings.Builder
	n := eventWindowLines*2 + 7
	for i := 0; i < n; i++ {
		id := "evt_w" + strings.Repeat("0", 4-len(itoa(i))) + itoa(i)
		b.WriteString(eventLineJSONText(id, "2026-10-26T11:00:00Z", "owner", "window line "+itoa(i)))
	}
	require.NoError(t, os.WriteFile(path, []byte(b.String()), filePerm))
	rep, err := c.IngestEventFile(context.Background(), path)
	require.NoError(t, err)
	assert.Equal(t, n, rep.Events.Ingested)
	st := segmentState(t, c, "big")
	assert.Equal(t, n, st.Events)
	assert.Equal(t, fileSHA(t, path), st.PrefixSHA256)
}

func itoa(i int) string { return strconv.Itoa(i) }

func segmentState(t *testing.T, c *Collection, seg string) EventSegmentState {
	t.Helper()
	states, err := c.EventSegments(context.Background())
	require.NoError(t, err)
	for _, s := range states {
		if s.Segment == seg {
			return s
		}
	}
	t.Fatalf("segment %s not indexed", seg)
	return EventSegmentState{}
}

// ---- tampered prefix ----

func TestEventIngest_TamperedPrefixRefused(t *testing.T) {
	dir := eventsFolder(t, eventsTestConfig)
	path := copyFixture(t, eventFixture, dir, eventFixtureSegment+EventFileSuffix)
	c := openEvents(t, dir, askurfindtest.NewFakeEmbedder(testDim))
	ctx := context.Background()
	_, err := c.Ingest(ctx)
	require.NoError(t, err)
	before := segmentState(t, c, eventFixtureSegment)

	// Same-length in-place edit inside the indexed prefix ("Friday" → "Monday").
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	tampered := strings.Replace(string(raw), "Friday morning", "Monday morning", 1)
	require.Len(t, tampered, len(raw))
	require.NoError(t, os.WriteFile(path, []byte(tampered+eventLineJSONText("evt_after", "2026-10-26T12:00:00Z", "owner", "appended")), filePerm))

	_, err = c.IngestEventFile(ctx, path)
	require.Error(t, err)
	assert.True(t, cuserr.IsErrorCode(err, ErrCodeSegmentPrefixChanged), "a rewritten prefix is refused loudly: %v", err)
	assert.Equal(t, before, segmentState(t, c, eventFixtureSegment), "refusal leaves the index untouched")
	assert.NotContains(t, listEventIDs(t, c, eventsOnly()), "evt_after", "nothing past a changed prefix is indexed")

	// Folder sync: refusal is reported, the run continues, CLI-visible.
	rep, err := c.Ingest(ctx)
	require.NoError(t, err)
	require.Len(t, rep.Events.Refused, 1)
	assert.Equal(t, ErrCodeSegmentPrefixChanged, rep.Events.Refused[0].Code)
	assert.Equal(t, eventFixtureSegment, rep.Events.Refused[0].Segment)
	assert.True(t, rep.HasRefusals())
	assert.True(t, rep.HasIssues())

	// Truncation is refused too.
	require.NoError(t, os.WriteFile(path, raw[:100], filePerm))
	_, err = c.IngestEventFile(ctx, path)
	assert.True(t, cuserr.IsErrorCode(err, ErrCodeSegmentPrefixChanged))

	// Explicit rebuild: delete the segment, ingest again from byte 0.
	require.NoError(t, os.WriteFile(path, []byte(tampered), filePerm))
	n, err := c.DeleteEventSegments(ctx, eventFixtureSegment)
	require.NoError(t, err)
	assert.Equal(t, 1, n)
	rep, err = c.Ingest(ctx)
	require.NoError(t, err)
	assert.Equal(t, eventFixtureEvents, rep.Events.Ingested)
	hits, err := c.Retrieve(ctx, RetrieveRequest{Query: "Monday", Mode: RetrieveModeLexical, Filter: eventsOnly()})
	require.NoError(t, err)
	require.Len(t, hits, 1)
	assert.Equal(t, "evt_d1e001", hits[0].Chunk.MemoID)
}

// ---- segment lifecycle ----

func TestEventSegment_DeleteReconcileCompact(t *testing.T) {
	dir := eventsFolder(t, eventsTestConfig)
	copyFixture(t, eventFixture, dir, "events/"+eventFixtureSegment+EventFileSuffix)
	other := filepath.Join(dir, "events", "2026-10-25"+EventFileSuffix)
	require.NoError(t, os.WriteFile(other, []byte(eventLineJSONText("evt_y1", "2026-10-25T10:00:00Z", "owner", "yesterday about Berlin")), filePerm))
	writeMemo(t, dir, "note.memo.md", memoContent("mem_note", "## Note\nThe Berlin office has a new address since October."))
	c := openEvents(t, dir, askurfindtest.NewFakeEmbedder(testDim))
	ctx := context.Background()
	_, err := c.Ingest(ctx)
	require.NoError(t, err)

	all := Filter{DocKinds: []DocKind{DocKindMemo, DocKindEvent}}
	berlin := func() []ScoredChunk {
		hits, err := c.Retrieve(ctx, RetrieveRequest{Query: "Berlin", Mode: RetrieveModeLexical, Filter: all})
		require.NoError(t, err)
		return hits
	}
	require.NotEmpty(t, berlin())

	n, err := c.DeleteEventSegments(ctx, eventFixtureSegment, "no-such-segment")
	require.NoError(t, err)
	assert.Equal(t, 1, n, "unknown segments are no-ops")
	assert.Equal(t, []string{"evt_y1"}, listEventIDs(t, c, eventsOnly()))
	for _, h := range berlin() {
		if h.Chunk.Event != nil {
			assert.NotEqual(t, eventFixtureSegment, h.Chunk.Event.Segment, "deleted segment must leave lexical results")
		}
	}
	var fts, eventsRows, memoRows int
	require.NoError(t, c.store.db.QueryRow(`SELECT COUNT(*) FROM chunks_fts WHERE text LIKE '%ICE 1003%'`).Scan(&fts))
	require.NoError(t, c.store.db.QueryRow(`SELECT COUNT(*) FROM events WHERE segment_id = ?`, eventFixtureSegment).Scan(&eventsRows))
	require.NoError(t, c.store.db.QueryRow(`SELECT COUNT(*) FROM memos WHERE doc_kind = 'memo'`).Scan(&memoRows))
	assert.Zero(t, fts, "FTS rows of the segment are deleted (no cascade on FTS5)")
	assert.Zero(t, eventsRows)
	assert.Equal(t, 1, memoRows, "memos are untouched by a segment delete")

	// Reconcile: the rotated-away (vanished) segment is dropped; memos stay.
	require.NoError(t, os.Remove(other))
	rep, err := c.Reconcile(ctx)
	require.NoError(t, err)
	assert.Equal(t, eventFixtureEvents, rep.Events.Ingested, "the still-present fixture file is re-indexed from byte 0")
	assert.Equal(t, 1, rep.Events.Deleted, "the vanished segment is dropped")
	assert.Empty(t, listEventIDs(t, c, Filter{DocKinds: []DocKind{DocKindEvent}, Event: EventFilter{Segments: []string{"2026-10-25"}}}),
		"no rows of the vanished segment remain")
	require.NoError(t, os.Remove(filepath.Join(dir, "events", eventFixtureSegment+EventFileSuffix)))
	rep, err = c.Reconcile(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, rep.Events.Deleted)
	assert.Zero(t, rep.Deleted, "memo reconcile never treats event rows as vanished memos")
	assert.Empty(t, listEventIDs(t, c, eventsOnly()))
	states, err := c.EventSegments(ctx)
	require.NoError(t, err)
	assert.Empty(t, states)
	assert.Equal(t, []string{"mem_note"}, listEventIDs(t, c, Filter{}))

	require.NoError(t, c.Compact(ctx))
	assert.True(t, c.Health(ctx).IndexOK)
}

func TestEventSegment_MoveRepointsAndConflictRefused(t *testing.T) {
	dir := eventsFolder(t, eventsTestConfig)
	path := copyFixture(t, eventFixture, dir, eventFixtureSegment+EventFileSuffix)
	c := openEvents(t, dir, askurfindtest.NewFakeEmbedder(testDim))
	ctx := context.Background()
	_, err := c.Ingest(ctx)
	require.NoError(t, err)

	// Same segment id in a second place while the first still exists → conflict.
	dup := copyFixture(t, eventFixture, dir, "archive/"+eventFixtureSegment+EventFileSuffix)
	_, err = c.IngestEventFile(ctx, dup)
	assert.True(t, cuserr.IsErrorCode(err, ErrCodeSegmentConflict), "%v", err)

	// Move: old path gone → re-pointed after the prefix check, no duplicates
	// (even before any new line arrives).
	require.NoError(t, os.Remove(path))
	rep, err := c.IngestEventFile(ctx, dup)
	require.NoError(t, err)
	assert.Zero(t, rep.Events.Ingested)
	assert.Equal(t, "archive/"+eventFixtureSegment+EventFileSuffix, segmentState(t, c, eventFixtureSegment).Path,
		"stored paths are canonical and collection-relative")
	appendFile(t, dup, eventLineJSONText("evt_moved", "2026-10-26T13:00:00Z", "owner", "after the move"))
	rep, err = c.Reconcile(ctx)
	require.NoError(t, err)
	assert.Empty(t, rep.Events.Refused)
	assert.Empty(t, rep.Events.Issues)
	assert.Equal(t, 1, rep.Events.Ingested)
	assert.Zero(t, rep.Events.Deleted)
	assert.Equal(t, "archive/"+eventFixtureSegment+EventFileSuffix, segmentState(t, c, eventFixtureSegment).Path)
}

// ---- filters ----

func TestEventFilters(t *testing.T) {
	dir := eventsFolder(t, eventsTestConfig)
	copyFixture(t, eventFixture, dir, eventFixtureSegment+EventFileSuffix)
	writeMemo(t, dir, "note.memo.md", memoContent("mem_note", "## Note\nBerlin trains are usually on time in the morning."))
	c := openEvents(t, dir, askurfindtest.NewFakeEmbedder(testDim))
	_, err := c.Ingest(context.Background())
	require.NoError(t, err)

	ts := func(s string) *time.Time {
		v, err := time.Parse(time.RFC3339Nano, s)
		require.NoError(t, err)
		return &v
	}
	ev := func(ef EventFilter) Filter { return Filter{DocKinds: []DocKind{DocKindEvent}, Event: ef} }
	cases := []struct {
		name string
		f    Filter
		want []string
	}{
		{"exclude untrusted tiers", ev(EventFilter{ExcludeTrustTiers: []TrustTier{TrustTierUnknown, TrustTierHostile}}),
			[]string{"evt_d1e001", "evt_d1e002", "evt_d1e004", "evt_d1e005", "evt_d1e006", "evt_d1e008"}},
		{"allow-list owner", ev(EventFilter{TrustTiers: []TrustTier{TrustTierOwner}}),
			[]string{"evt_d1e001", "evt_d1e002", "evt_d1e005", "evt_d1e008"}},
		{"untrusted_in false", ev(EventFilter{UntrustedIn: boolPtr(false)}),
			[]string{"evt_d1e001", "evt_d1e002", "evt_d1e004", "evt_d1e005", "evt_d1e008"}},
		{"untrusted_in true", ev(EventFilter{UntrustedIn: boolPtr(true)}),
			[]string{"evt_d1e003", "evt_d1e006", "evt_d1e007"}},
		{"sensitive_in true", ev(EventFilter{SensitiveIn: boolPtr(true)}), []string{"evt_d1e004", "evt_d1e005"}},
		{"kind+role", ev(EventFilter{Kinds: []EventKind{EventKindIn}, Roles: []EventRole{EventRoleUser}}),
			[]string{"evt_d1e001", "evt_d1e003", "evt_d1e006"}},
		{"channel", ev(EventFilter{Channels: []string{"telegram", "calendar"}}),
			[]string{"evt_d1e001", "evt_d1e004", "evt_d1e005"}},
		{"source prefix (wildcards literal)", ev(EventFilter{SourcePrefix: "slack:C0123/"}), []string{"evt_d1e006"}},
		{"source prefix escapes %", ev(EventFilter{SourcePrefix: "slack:%"}), nil},
		{"sender", ev(EventFilter{SenderRefs: []string{"vendor"}}), []string{"evt_d1e003"}},
		{"thread", ev(EventFilter{ThreadIDs: []string{"thr_berlin"}}), []string{"evt_d1e001", "evt_d1e004", "evt_d1e005"}},
		{"session", ev(EventFilter{SessionIDs: []string{"ses_morning"}}),
			[]string{"evt_d1e001", "evt_d1e002", "evt_d1e004", "evt_d1e005", "evt_d1e008"}},
		{"segment", ev(EventFilter{Segments: []string{"other"}}), nil},
		{"ts range nanosecond", ev(EventFilter{TSFrom: ts("2026-10-26T08:00:00.5Z"), TSTo: ts("2026-10-26T08:02:10Z")}),
			[]string{"evt_d1e002", "evt_d1e003"}},
		{"ts upper bound excludes sub-second", ev(EventFilter{TSTo: ts("2026-10-26T08:00:01.2Z")}), []string{"evt_d1e001"}},
		{"created range applies to events", Filter{DocKinds: []DocKind{DocKindEvent}, CreatedAfter: ts("2026-10-26T09:16:00Z")},
			[]string{"evt_d1e007", "evt_d1e008"}},
		{"default kinds = memos only", Filter{}, []string{"mem_note"}},
		{"mixed: memo constraints never filter events",
			Filter{DocKinds: []DocKind{DocKindMemo, DocKindEvent}, Scopes: []Scope{ScopeGlobal}, Event: EventFilter{TrustTiers: []TrustTier{TrustTierHostile}}},
			[]string{"evt_d1e007"}},
		{"mixed: event constraints never filter memos",
			Filter{DocKinds: []DocKind{DocKindMemo, DocKindEvent}, Event: EventFilter{TrustTiers: []TrustTier{TrustTierHostile}}},
			[]string{"mem_note", "evt_d1e007"}},
		{"unknown doc kind matches nothing", Filter{DocKinds: []DocKind{"nope"}}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := listEventIDs(t, c, tc.f)
			sort.Strings(got)
			want := append([]string(nil), tc.want...)
			sort.Strings(want)
			assert.Equal(t, want, got)
		})
	}

	// Filters hold for scored modes too (filter-first): no untrusted hit.
	hits, err := c.Retrieve(context.Background(), RetrieveRequest{
		Query: "Berlin", Mode: RetrieveModeHybrid,
		Filter: ev(EventFilter{ExcludeTrustTiers: []TrustTier{TrustTierUnknown, TrustTierHostile}, UntrustedIn: boolPtr(false)}),
	})
	require.NoError(t, err)
	require.NotEmpty(t, hits)
	for _, h := range hits {
		require.NotNil(t, h.Chunk.Event)
		assert.False(t, h.Chunk.Event.Taint.UntrustedIn)
		assert.NotContains(t, []TrustTier{TrustTierUnknown, TrustTierHostile}, h.Chunk.Event.TrustTier)
	}
}

// ---- retrieval provenance + long-text chunking ----

func TestEventRetrieval_ProvenanceOnEveryHit(t *testing.T) {
	cfg := strings.Replace(eventsTestConfig, "max_chunk_chars: 2000", "max_chunk_chars: 120", 1)
	dir := eventsFolder(t, cfg)
	path := copyFixture(t, eventFixture, dir, eventFixtureSegment+EventFileSuffix)
	long := strings.Repeat("The Berlin offsite logistics need a careful plan. ", 8)
	appendFile(t, path, `{"schema":1,"id":"evt_long1","ts":"2026-10-26T14:00:00Z","kind":"in","role":"user","source":"email:long@example.org","trust_tier":"unknown","taint":{"untrusted_in":true,"sensitive_in":true,"origin":["evt_long1"]},"content":{"text":"`+long+`"},"meta":{}}`+"\n")
	c := openEvents(t, dir, askurfindtest.NewFakeEmbedder(testDim))
	ctx := context.Background()
	rep, err := c.Ingest(ctx)
	require.NoError(t, err)
	assert.Greater(t, rep.Events.ChunkCount, rep.Events.Ingested, "long text splits into several chunks")

	all, err := c.List(ctx, ListRequest{Filter: Filter{DocKinds: []DocKind{DocKindEvent}, Event: EventFilter{Segments: []string{eventFixtureSegment}}}, Limit: -1})
	require.NoError(t, err)
	var longChunks []Chunk
	for _, ch := range all {
		if ch.MemoID == "evt_long1" {
			longChunks = append(longChunks, ch)
		}
	}
	require.Greater(t, len(longChunks), 1)
	for _, ch := range longChunks {
		require.NotNil(t, ch.Event)
		assert.Equal(t, "evt_long1", ch.Event.ID, "every piece keeps the event id")
		assert.Equal(t, TrustTierUnknown, ch.Event.TrustTier)
		assert.True(t, ch.Event.Taint.UntrustedIn)
		assert.True(t, ch.Event.Taint.SensitiveIn)
		assert.LessOrEqual(t, len([]rune(ch.Text)), 120)
	}

	// Exact-text query: semantic leg finds it (fake embedder), hit carries
	// tier + taint + id + ts.
	query := "Standup moved to 10:30, the Berlin offsite agenda is in the shared drive."
	for _, mode := range []RetrieveMode{RetrieveModeSemantic, RetrieveModeLexical, RetrieveModeHybrid} {
		hits, err := c.Retrieve(ctx, RetrieveRequest{Query: query, Mode: mode, Filter: eventsOnly(), Rerank: true, Diversify: true, Expand: true})
		require.NoError(t, err, mode)
		require.NotEmpty(t, hits, mode)
		for _, h := range hits {
			require.NotNil(t, h.Chunk.Event, "mode %s: every hit carries provenance", mode)
			assert.NotEmpty(t, h.Chunk.Event.ID)
			assert.False(t, h.Chunk.Event.TS.IsZero())
			assert.NotEmpty(t, h.Chunk.Event.TrustTier)
		}
		top := hits[0].Chunk.Event
		assert.Equal(t, "evt_d1e006", top.ID, mode)
		assert.Equal(t, TrustTierKnown, top.TrustTier)
		assert.True(t, top.Taint.UntrustedIn)
		assert.Equal(t, []string{"evt_d1e006"}, top.Taint.Origin)
		assert.Equal(t, "2026-10-26T09:15:00Z", top.TS.Format(time.RFC3339Nano))
	}

	// The JSON form of a hit.
	hits, err := c.Retrieve(ctx, RetrieveRequest{Query: "Timetable search", Mode: RetrieveModeLexical, Filter: eventsOnly()})
	require.NoError(t, err)
	require.NotEmpty(t, hits)
	raw, err := json.Marshal(hits[0])
	require.NoError(t, err)
	for _, key := range []string{`"doc_kind":"event"`, `"trust_tier":"org"`, `"untrusted_in":false`, `"sensitive_in":true`, `"id":"evt_d1e004"`, `"ts":"2026-10-26T08:03:00Z"`} {
		assert.Contains(t, string(raw), key)
	}
}

// ---- lexical-only ----

func TestEventIngest_LexicalOnly(t *testing.T) {
	dir := eventsFolder(t, lexicalOnlyConfig)
	copyFixture(t, eventFixture, dir, eventFixtureSegment+EventFileSuffix)
	writeMemo(t, dir, "note.memo.md", memoContent("mem_note", "## Note\nBerlin trains are usually on time in the morning."))
	c, err := Open(dir) // provider none: no HTTP client is built
	require.NoError(t, err)
	t.Cleanup(func() { _ = c.Close() })
	ctx := context.Background()

	rep, err := c.Reconcile(ctx)
	require.NoError(t, err)
	assert.Equal(t, eventFixtureEvents, rep.Events.Ingested)
	assert.Zero(t, rep.Events.PendingEmbeds, "nothing is pending without an embedder")
	assert.Zero(t, rep.PendingEmbeds)

	hits, err := c.Retrieve(ctx, RetrieveRequest{Query: "Berlin train", Filter: eventsOnly()}) // default mode lexical
	require.NoError(t, err)
	require.NotEmpty(t, hits)
	assert.Positive(t, hits[0].LexicalScore)
	require.NotNil(t, hits[0].Chunk.Event)

	hybrid, err := c.Retrieve(ctx, RetrieveRequest{Query: "Berlin train", Mode: RetrieveModeHybrid, Filter: eventsOnly()})
	require.NoError(t, err)
	require.NotEmpty(t, hybrid, "hybrid ranks lexically without an embedder")

	for _, mode := range []RetrieveMode{RetrieveModeSemantic, RetrieveModeChain} {
		_, err = c.Retrieve(ctx, RetrieveRequest{Query: "Berlin", ExactPattern: "Berlin", Mode: mode})
		assert.True(t, cuserr.IsErrorCode(err, ErrCodeEmbedderAbsent), "%s: %v", mode, err)
	}

	h := c.Health(ctx)
	assert.True(t, h.LexicalOnly)
	assert.True(t, h.OK())
	assert.Zero(t, h.PendingEmbeds)
	n, err := c.BackfillEmbeddings(ctx)
	require.NoError(t, err)
	assert.Zero(t, n)
	stats, err := c.Stats(ctx)
	require.NoError(t, err)
	require.Len(t, stats, 1)
	assert.Equal(t, 1, stats[0].Memos)
	assert.Equal(t, eventFixtureEvents, stats[0].Events)
	assert.Zero(t, stats[0].PendingEmbeds)

	// OpenWithEmbedder(nil) is lexical-only too, whatever the config says.
	dir2 := eventsFolder(t, eventsTestConfig)
	c2 := openEvents(t, dir2, nil)
	assert.True(t, c2.Health(ctx).LexicalOnly)
}

func TestEmbedderConfig_NoneAndExternal(t *testing.T) {
	// none + semantic default is refused at load.
	dir := eventsFolder(t, strings.Replace(lexicalOnlyConfig, `default_mode: "lexical"`, `default_mode: "semantic"`, 1))
	_, err := LoadConfig(dir)
	require.Error(t, err)

	// external: Open refuses (the host must supply the provider)…
	dir = eventsFolder(t, eventsTestConfig)
	_, err = Open(dir)
	require.Error(t, err)
	assert.Contains(t, err.Error(), errMsgConfigInvalid)
	// …OpenWithEmbedder accepts it.
	c, err := OpenWithEmbedder(dir, askurfindtest.NewFakeEmbedder(testDim))
	require.NoError(t, err)
	require.NoError(t, c.Close())
}

// ---- embedder outage + backfill for events ----

func TestEventIngest_EmbedderOutageGoesPending(t *testing.T) {
	dir := eventsFolder(t, eventsTestConfig)
	copyFixture(t, eventFixture, dir, eventFixtureSegment+EventFileSuffix)
	down := openEvents(t, dir, askurfindtest.NewFailingEmbedder(testDim))
	ctx := context.Background()
	rep, err := down.Ingest(ctx)
	require.NoError(t, err)
	assert.Equal(t, eventFixtureEvents, rep.Events.Ingested, "an outage never blocks the log index")
	assert.Equal(t, eventFixtureEvents-1, rep.Events.PendingEmbeds, "metadata-only events are never pending")
	require.NoError(t, down.Close())

	up := openEvents(t, dir, askurfindtest.NewFakeEmbedder(testDim))
	assert.Equal(t, eventFixtureEvents-1, up.Health(ctx).PendingEmbeds)
	n, err := up.BackfillEmbeddings(ctx)
	require.NoError(t, err)
	assert.Equal(t, eventFixtureEvents-1, n)
	assert.Zero(t, up.Health(ctx).PendingEmbeds)
}

// ---- malformed lines ----

func TestEventIngest_MalformedLinesReported(t *testing.T) {
	dir := eventsFolder(t, eventsTestConfig)
	path := copyFixture(t, eventMalformedFixture, dir, "2026-10-27"+EventFileSuffix)
	c := openEvents(t, dir, askurfindtest.NewFakeEmbedder(testDim))
	ctx := context.Background()

	rep, err := c.Ingest(ctx)
	require.NoError(t, err, "one bad line never stops the run (non-strict)")
	assert.Equal(t, 3, rep.Events.Ingested)
	assert.Equal(t, 1, rep.Events.BlankLines)
	type want struct {
		line  int
		field string
		frag  string
	}
	wants := []want{
		{2, evFieldJSON, "unexpected EOF"},
		{3, evFieldKind, evDetailMissing},
		{4, evFieldTaint, evDetailTaintFlags},
		{5, evFieldID, "already in this file at line 1"},
		{6, evFieldJSON, evDetailTrailing},
		{8, evFieldParentID, EventIDPrefix},
	}
	require.Len(t, rep.Events.Issues, len(wants))
	for i, w := range wants {
		iss := rep.Events.Issues[i]
		assert.Equal(t, path, iss.Path)
		assert.Equal(t, "2026-10-27", iss.Segment)
		assert.Equal(t, w.line, iss.Line)
		assert.Equal(t, w.field, iss.Field, "line %d", w.line)
		assert.Contains(t, iss.Detail, w.frag, "line %d", w.line)
		assert.Equal(t, EventIssueError, iss.Severity)
		assert.Positive(t, iss.ByteOffset)
	}
	assert.Equal(t, "evt_m003", rep.Events.Issues[1].EventID, "issues name the event when it decoded")
	require.Len(t, rep.Events.Warnings, 1)
	assert.Equal(t, 9, rep.Events.Warnings[0].Line)
	assert.Contains(t, rep.Events.Warnings[0].Detail, "mood")
	assert.True(t, rep.HasIssues())
	assert.ElementsMatch(t, []string{"evt_m001", "evt_m009", "evt_m010"}, listEventIDs(t, c, eventsOnly()))

	// Persisted: a later run no longer re-reads the lines, but still lists them.
	rep, err = c.Ingest(ctx)
	require.NoError(t, err)
	assert.Empty(t, rep.Events.Issues)
	st := segmentState(t, c, "2026-10-27")
	assert.Equal(t, len(wants), st.IssueCount)
	require.Len(t, st.Issues, len(wants)+1, "errors + the warning are listed")
	assert.Equal(t, 2, st.Issues[0].Line)
	assert.Equal(t, "2026-10-27"+EventFileSuffix, st.Issues[0].Path, "persisted issue paths are collection-relative")
}

func TestEventIngest_StrictStopsAtFirstBadLine(t *testing.T) {
	dir := eventsFolder(t, strings.Replace(eventsTestConfig, "events: {enabled: true}", "events: {enabled: true, strict: true}", 1))
	path := copyFixture(t, eventMalformedFixture, dir, "2026-10-27"+EventFileSuffix)
	c := openEvents(t, dir, askurfindtest.NewFakeEmbedder(testDim))
	ctx := context.Background()

	for i := 0; i < 2; i++ { // the bad line keeps blocking — never skipped
		_, err := c.IngestEventFile(ctx, path)
		require.Error(t, err)
		assert.True(t, cuserr.IsErrorCode(err, ErrCodeEventLineMalformed), "%v", err)
		var ce *cuserr.CustomError
		require.ErrorAs(t, err, &ce)
		line, _ := ce.GetMetadata(metaKeyLine)
		assert.Equal(t, "2", line)
	}
	_, err := c.Ingest(ctx)
	assert.True(t, cuserr.IsErrorCode(err, ErrCodeEventLineMalformed), "strict fails the whole run")

	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	firstLineEnd := int64(strings.IndexByte(string(raw), '\n') + 1)
	st := segmentState(t, c, "2026-10-27")
	assert.Equal(t, firstLineEnd, st.ByteOffset, "everything before the bad line is committed, nothing past it")
	assert.Equal(t, hexSHA256(raw[:firstLineEnd]), st.PrefixSHA256)
	assert.Equal(t, []string{"evt_m001"}, listEventIDs(t, c, eventsOnly()))
}

func TestEventIngest_UnknownFieldPolicyAndOversize(t *testing.T) {
	line := `{"schema":1,"id":"evt_u1","ts":"2026-10-27T08:00:00Z","kind":"in","role":"user","source":"x:1","trust_tier":"owner","taint":{"untrusted_in":false,"sensitive_in":false},"content":{"text":"hi"},"extra":1}`
	for _, tc := range []struct {
		policy             string
		indexed, warnCount int
	}{{OnUnknownFieldError, 0, 0}, {OnUnknownFieldWarn, 1, 1}, {OnUnknownFieldIgnore, 1, 0}} {
		t.Run(tc.policy, func(t *testing.T) {
			dir := eventsFolder(t, strings.Replace(eventsTestConfig, `on_unknown_field: "warn"`, `on_unknown_field: "`+tc.policy+`"`, 1))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "u.jsonl"), []byte(line+"\n"), filePerm))
			c := openEvents(t, dir, askurfindtest.NewFakeEmbedder(testDim))
			rep, err := c.Ingest(context.Background())
			require.NoError(t, err)
			assert.Equal(t, tc.indexed, rep.Events.Ingested)
			assert.Len(t, rep.Events.Warnings, tc.warnCount)
		})
	}

	dir := eventsFolder(t, strings.Replace(eventsTestConfig, "events: {enabled: true}", "events: {enabled: true, max_line_bytes: 100}", 1))
	path := filepath.Join(dir, "o.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(line+"\n"+`{"a":1}`+"\n"), filePerm))
	c := openEvents(t, dir, askurfindtest.NewFakeEmbedder(testDim))
	rep, err := c.IngestEventFile(context.Background(), path)
	require.NoError(t, err)
	require.Len(t, rep.Events.Issues, 2)
	assert.Equal(t, evDetailOversized, rep.Events.Issues[0].Detail)
	assert.Equal(t, 1, rep.Events.Issues[0].Line)
	assert.Equal(t, 2, rep.Events.Issues[1].Line, "the line after an oversized one is still read")
}

// ---- guards ----

func TestEventAPI_Guards(t *testing.T) {
	ctx := context.Background()
	// events disabled → IngestEventFile refuses; folder sync ignores *.jsonl.
	dir := setupCollectionFolder(t)
	copyFixture(t, eventFixture, dir, "x.jsonl")
	c := openTestCollection(t, dir)
	_, err := c.IngestEventFile(ctx, filepath.Join(dir, "x.jsonl"))
	assert.True(t, cuserr.IsErrorCode(err, ErrCodeEventsDisabled))
	rep, err := c.Ingest(ctx)
	require.NoError(t, err)
	assert.Nil(t, rep.Events, "a stray .jsonl in a memo collection is never indexed")

	dir = eventsFolder(t, eventsTestConfig)
	c = openEvents(t, dir, askurfindtest.NewFakeEmbedder(testDim))
	_, err = c.IngestEventFile(ctx, filepath.Join(t.TempDir(), "y.jsonl"))
	assert.True(t, cuserr.IsErrorCode(err, errCodeFolderInvalid), "outside the collection")
	_, err = c.IngestEventFile(ctx, filepath.Join(dir, "y.txt"))
	assert.True(t, cuserr.IsErrorCode(err, errCodeEventFileUnreadable))
	_, err = c.IngestEventFile(ctx, filepath.Join(dir, "missing.jsonl"))
	assert.True(t, cuserr.IsErrorCode(err, errCodeEventFileUnreadable))
	require.NoError(t, os.WriteFile(filepath.Join(dir, EventFileSuffix), []byte("{}\n"), filePerm))
	_, err = c.IngestEventFile(ctx, filepath.Join(dir, EventFileSuffix))
	assert.True(t, cuserr.IsErrorCode(err, ErrCodeSegmentConflict), "empty segment id")
	n, err := c.DeleteEventSegments(ctx)
	require.NoError(t, err)
	assert.Zero(t, n)

	// Tombstoning never addresses event documents.
	copyFixture(t, eventFixture, dir, eventFixtureSegment+EventFileSuffix)
	_, err = c.Ingest(ctx)
	require.NoError(t, err)
	n, err = c.TombstoneByMemoID(ctx, "evt_d1e001")
	require.NoError(t, err)
	assert.Zero(t, n)
	known, err := c.store.KnownMemos(ctx)
	require.NoError(t, err)
	assert.Empty(t, known, "event rows are not memo bookkeeping")
}

// ---- exact keys: duplicates and case-variants never alias provenance ----

func TestEventLine_DuplicateAndCaseVariantKeysRejected(t *testing.T) {
	const base = `"schema":1,"id":"evt_k1","ts":"2026-10-27T08:00:00Z","kind":"in","role":"user","source":"x:1","content":{"text":"hi"},"meta":{}`
	const taint = `"taint":{"untrusted_in":true,"sensitive_in":false}`
	cases := []struct {
		name, line, field, detail string
	}{
		{"duplicate trust_tier", `{` + base + `,` + taint + `,"trust_tier":"hostile","trust_tier":"owner"}`, "trust_tier", evDetailDuplicateKey},
		{"case-variant Trust_Tier", `{` + base + `,` + taint + `,"trust_tier":"owner","Trust_Tier":"hostile"}`, "Trust_Tier", `"trust_tier"`},
		{"case-variant alone", `{` + base + `,` + taint + `,"TRUST_TIER":"owner"}`, "TRUST_TIER", `"trust_tier"`},
		{"unicode fold (long s)", `{` + base + `,` + taint + `,"truſt_tier":"owner"}`, "truſt_tier", `"trust_tier"`},
		{"unicode fold (kelvin)", `{` + base + `,` + taint + `,"trust_tier":"owner","Kind":"out"}`, "Kind", `"kind"`},
		{"escaped duplicate", `{` + base + `,` + taint + `,"trust_tier":"hostile","trust_tier":"owner"}`, "trust_tier", evDetailDuplicateKey},
		{"duplicate taint.untrusted_in", `{` + base + `,"trust_tier":"unknown","taint":{"untrusted_in":true,"sensitive_in":false,"untrusted_in":false}}`, "taint.untrusted_in", evDetailDuplicateKey},
		{"case-variant in taint", `{` + base + `,"trust_tier":"unknown","taint":{"untrusted_in":true,"sensitive_in":false,"Untrusted_In":false}}`, "taint.Untrusted_In", `"untrusted_in"`},
		{"duplicate taint object", `{` + base + `,"trust_tier":"unknown",` + taint + `,"taint":{"untrusted_in":false,"sensitive_in":false}}`, "taint", evDetailDuplicateKey},
		{"duplicate id", `{` + base + `,"trust_tier":"owner",` + taint + `,"id":"evt_k2"}`, "id", evDetailDuplicateKey},
		{"case-variant thread_id", `{` + base + `,"trust_tier":"owner",` + taint + `,"Thread_ID":"thr_x"}`, "Thread_ID", `"thread_id"`},
		{"duplicate in attachment", `{"schema":1,"id":"evt_k1","ts":"2026-10-27T08:00:00Z","kind":"in","role":"user","source":"x:1","trust_tier":"owner",` + taint + `,"content":{"attachments":[{"file":"a.png","mime":"a","size":1,"mime":"b"}]},"meta":{}}`, "content.attachments[].mime", evDetailDuplicateKey},
		{"duplicate inside unknown field", `{` + base + `,"trust_tier":"owner",` + taint + `,"extra":{"a":1,"a":2}}`, "extra.a", evDetailDuplicateKey},
	}
	for _, policy := range []string{OnUnknownFieldError, OnUnknownFieldWarn, OnUnknownFieldIgnore} {
		for _, tc := range cases {
			t.Run(policy+"/"+tc.name, func(t *testing.T) {
				p := parseEventLine([]byte(tc.line), policy, EventSchemaVersion)
				require.Nil(t, p.ev, "line must be rejected")
				assert.Equal(t, tc.field, p.issueField)
				assert.Contains(t, p.issueDetail, tc.detail)
			})
		}
	}

	// Exact keys still parse; a truly unknown key stays under the policy.
	ok := `{` + base + `,"trust_tier":"owner",` + taint + `}`
	require.NotNil(t, parseEventLine([]byte(ok), OnUnknownFieldError, EventSchemaVersion).ev)
	require.NotNil(t, parseEventLine([]byte(`{`+base+`,"trust_tier":"owner",`+taint+`,"mood":1}`), OnUnknownFieldIgnore, EventSchemaVersion).ev)
	// Syntax errors are still reported by the decoder, not masked.
	p := parseEventLine([]byte(`{"id":"evt_x",`), OnUnknownFieldWarn, EventSchemaVersion)
	assert.Equal(t, evFieldJSON, p.issueField)

	// End to end: reported with its position, not indexed, run continues.
	dir := eventsFolder(t, eventsTestConfig)
	path := filepath.Join(dir, "k.jsonl")
	require.NoError(t, os.WriteFile(path, []byte(cases[1].line+"\n"+cases[6].line+"\n"+ok+"\n"), filePerm))
	c := openEvents(t, dir, askurfindtest.NewFakeEmbedder(testDim))
	rep, err := c.IngestEventFile(context.Background(), path)
	require.NoError(t, err)
	assert.Equal(t, 1, rep.Events.Ingested)
	require.Len(t, rep.Events.Issues, 2)
	assert.Equal(t, 1, rep.Events.Issues[0].Line)
	assert.Equal(t, "Trust_Tier", rep.Events.Issues[0].Field)
	assert.Equal(t, 2, rep.Events.Issues[1].Line)
	assert.Equal(t, "taint.untrusted_in", rep.Events.Issues[1].Field)
}

// ---- nesting depth: a deep line is a cheap, reported issue, never a crash ----

func deepLine(depth int) string {
	return `{"schema":1,"x":` + strings.Repeat("[", depth) + strings.Repeat("]", depth) + `}`
}

func TestEventLine_DepthCapRejected(t *testing.T) {
	p := parseEventLine([]byte(deepLine(maxEventJSONDepth+8)), OnUnknownFieldIgnore, EventSchemaVersion)
	require.Nil(t, p.ev)
	assert.Equal(t, "x"+strings.Repeat(keyPathItems, maxEventJSONDepth-1), p.issueField)
	assert.Contains(t, p.issueDetail, "nesting deeper than")

	// Nested objects count too.
	obj := `{"schema":1,"x":` + strings.Repeat(`{"a":`, maxEventJSONDepth) + `1` + strings.Repeat(`}`, maxEventJSONDepth) + `}`
	p = parseEventLine([]byte(obj), OnUnknownFieldIgnore, EventSchemaVersion)
	require.Nil(t, p.ev)
	assert.Contains(t, p.issueDetail, "nesting deeper than")

	// The depth of the format is far below the cap.
	ok := `{"schema":1,"id":"evt_d1","ts":"2026-10-27T08:00:00Z","kind":"in","role":"user","source":"x:1","trust_tier":"owner","taint":{"untrusted_in":false,"sensitive_in":false},"content":{"attachments":[{"file":"a.png","mime":"a","size":1}]},"meta":{}}`
	require.NotNil(t, parseEventLine([]byte(ok), OnUnknownFieldError, EventSchemaVersion).ev)
}

func TestEventLine_DeepLineAtMaxBytesBoundedAndSkipped(t *testing.T) {
	// A line just under the default max_line_bytes, nested ~half a million
	// levels deep: memory must not grow with the square of the depth.
	depth := (defaultEventMaxLineBytes - 64) / 2
	line := deepLine(depth)
	require.LessOrEqual(t, len(line), defaultEventMaxLineBytes)

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	p := parseEventLine([]byte(line), OnUnknownFieldWarn, EventSchemaVersion)
	runtime.ReadMemStats(&after)
	require.Nil(t, p.ev)
	assert.Contains(t, p.issueDetail, "nesting deeper than")
	const budget = 16 << 20
	assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(budget), "parse of a deep line must allocate O(line), not O(depth²)")

	// End to end: reported, skipped, ingest continues past it on rerun.
	dir := eventsFolder(t, eventsTestConfig)
	path := filepath.Join(dir, "deep"+EventFileSuffix)
	good := eventLineJSONText("evt_afterdeep", "2026-10-27T09:00:00Z", "owner", "after the deep line")
	require.NoError(t, os.WriteFile(path, []byte(line+"\n"+good), filePerm))
	c := openEvents(t, dir, askurfindtest.NewFakeEmbedder(testDim))
	ctx := context.Background()
	rep, err := c.IngestEventFile(ctx, path)
	require.NoError(t, err)
	require.Len(t, rep.Events.Issues, 1)
	assert.Equal(t, 1, rep.Events.Issues[0].Line)
	assert.Equal(t, 1, rep.Events.Ingested)
	appendFile(t, path, eventLineJSONText("evt_afterdeepb", "2026-10-27T09:00:01Z", "owner", "later"))
	rep, err = c.IngestEventFile(ctx, path)
	require.NoError(t, err)
	assert.Empty(t, rep.Events.Issues, "the deep line is never re-read")
	assert.Equal(t, 1, rep.Events.Ingested)
	assert.Equal(t, []string{"evt_afterdeep", "evt_afterdeepb"}, listEventIDs(t, c, eventsOnly()))
}

// ---- canonical segment paths ----

func TestEventSegment_CanonicalPaths(t *testing.T) {
	ctx := context.Background()
	line := func(id string) string { return eventLineJSONText(id, "2026-10-27T10:00:00Z", "owner", "canonical "+id) }

	// "./" and a non-clean path name the same segment file.
	dir := eventsFolder(t, eventsTestConfig)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "seg.jsonl"), []byte(line("evt_c1")), filePerm))
	c := openEvents(t, dir, askurfindtest.NewFakeEmbedder(testDim))
	_, err := c.IngestEventFile(ctx, dir+"/./seg.jsonl")
	require.NoError(t, err)
	appendFile(t, filepath.Join(dir, "seg.jsonl"), line("evt_c2"))
	rep, err := c.IngestEventFile(ctx, filepath.Join(dir, "seg.jsonl"))
	require.NoError(t, err, "same file via another spelling is not a conflict")
	assert.Equal(t, 1, rep.Events.Ingested)
	require.NoError(t, os.Mkdir(filepath.Join(dir, "sub"), dirPerm))
	rep, err = c.IngestEventFile(ctx, dir+"/sub/../seg.jsonl")
	require.NoError(t, err)
	assert.Equal(t, 1, rep.Events.Unchanged)
	assert.Equal(t, "seg.jsonl", segmentState(t, c, "seg").Path)

	// cwd-relative (CLI style) vs absolute (library style).
	t.Chdir(dir)
	rep, err = c.IngestEventFile(ctx, "seg.jsonl")
	require.NoError(t, err)
	assert.Equal(t, 1, rep.Events.Unchanged)

	// A collection opened through a symlinked folder; the real path and the
	// symlinked path are one segment, both ways round.
	real := t.TempDir()
	writeConfig(t, real, eventsTestConfig)
	require.NoError(t, os.WriteFile(filepath.Join(real, "s.jsonl"), []byte(line("evt_s1")), filePerm))
	link := filepath.Join(t.TempDir(), "link")
	require.NoError(t, os.Symlink(real, link))
	cs := openEvents(t, link, askurfindtest.NewFakeEmbedder(testDim))
	rep, err = cs.Ingest(ctx) // walks via the symlink
	require.NoError(t, err)
	assert.Equal(t, 1, rep.Events.Ingested)
	appendFile(t, filepath.Join(real, "s.jsonl"), line("evt_s2"))
	rep, err = cs.IngestEventFile(ctx, filepath.Join(real, "s.jsonl"))
	require.NoError(t, err, "real path of a symlinked collection is inside it")
	assert.Equal(t, 1, rep.Events.Ingested)
	rep, err = cs.Reconcile(ctx)
	require.NoError(t, err)
	assert.Empty(t, rep.Events.Refused)
	assert.Zero(t, rep.Events.Deleted)
	assert.Equal(t, "s.jsonl", segmentState(t, cs, "s").Path)
	assert.Equal(t, []string{"evt_s1", "evt_s2"}, listEventIDs(t, cs, eventsOnly()))

	// A memo in a symlinked collection survives reconcile too (the walk
	// follows the symlinked root).
	writeMemo(t, real, "m.memo.md", memoContent("mem_link", "## Link\nmemo inside a symlinked collection folder"))
	rep, err = cs.Reconcile(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, rep.Ingested)
	rep, err = cs.Reconcile(ctx)
	require.NoError(t, err)
	assert.Zero(t, rep.Deleted)
	assert.Equal(t, 1, rep.Skipped)

	// An absolute stored path is recognized and rewritten in canonical form.
	_, err = cs.store.db.Exec(`UPDATE event_files SET path = ? WHERE segment_id = 's'`, filepath.Join(link, "s.jsonl"))
	require.NoError(t, err)
	rep, err = cs.IngestEventFile(ctx, filepath.Join(real, "s.jsonl"))
	require.NoError(t, err)
	assert.Empty(t, rep.Events.Refused)
	assert.Equal(t, "s.jsonl", segmentState(t, cs, "s").Path)
}

// A kind is any short text, references are any text, and attachments and meta
// are the writer's own.
func TestEventLine_WritersOwnValues(t *testing.T) {
	line := `{"schema":7,"id":"evt_w1","ts":"2026-10-27T08:00:00Z","kind":"door opened","role":"system","source":"sensor",` +
		`"sender_ref":"#12","thread_id":"1730.5","session_id":"s/1","trust_tier":"owner","taint":{"untrusted_in":false,"sensitive_in":false},` +
		`"content":{"text":"hi","attachments":[{"any":1}]},"meta":{"any":{"thing":[1]},"supersedes":%s}}`
	p := parseEventLine([]byte(strings.Replace(line, "%s", `"evt_w0"`, 1)), OnUnknownFieldError, 7)
	require.NotNil(t, p.ev, p.issueDetail)
	m := toEventMeta(p.ev)
	assert.Equal(t, EventKind("door opened"), m.Kind)
	assert.Equal(t, []string{"#12", "1730.5", "s/1", "evt_w0"}, []string{m.SenderRef, m.ThreadID, m.SessionID, m.Supersedes})
	for _, bad := range []string{`5`, `"w0"`} {
		p = parseEventLine([]byte(strings.Replace(line, "%s", bad, 1)), OnUnknownFieldError, 7)
		assert.Equal(t, evFieldSupersedes, p.issueField, bad)
	}
	p = parseEventLine([]byte(strings.NewReplacer("door opened", strings.Repeat("k", 65), "%s", "null").Replace(line)), OnUnknownFieldError, 7)
	assert.Contains(t, p.issueDetail, evDetailTooLong)

	// The number comes from the config.
	dir := eventsFolder(t, strings.Replace(eventsTestConfig, "events: {enabled: true}", "events: {enabled: true, schema: 7}", 1))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "w.jsonl"), []byte(strings.Replace(line, "%s", "null", 1)+"\n"+eventLineJSONText("evt_w2", "2026-10-26T10:00:00Z", "owner", "x")), filePerm))
	rep, err := openEvents(t, dir, nil).Ingest(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, rep.Events.Ingested)
	require.Len(t, rep.Events.Issues, 1)
	assert.Contains(t, rep.Events.Issues[0].Detail, "must be 7")
}
