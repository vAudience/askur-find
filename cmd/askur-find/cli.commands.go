// SPDX-License-Identifier: AGPL-3.0-only

package main

// The subcommands of the memory engine. They parse flags, open the collection
// and print; everything else is in the library.

import (
	"context"
	"flag"
	"fmt"
	"os"
	"reflect"
	"strings"
	"time"

	askurfind "github.com/vAudience/askur-find"
	"github.com/vAudience/askur-find/internal/visible"
)

// runInit writes a starter .askur-find.config into the folder (unless one exists).
func runInit(args []string) int {
	folder, rest, ok := popFolder(args)
	if !ok {
		return exitUsage
	}
	fs := flag.NewFlagSet(cmdInit, flag.ContinueOnError)
	force := fs.Bool("force", false, "overwrite an existing .askur-find.config")
	if err := fs.Parse(rest); err != nil {
		return exitUsage
	}
	path, err := askurfind.InitFolder(folder, *force)
	if err != nil {
		// The message names the folder: who manages many needs to see which one.
		return fail(cmdInit, false, fmt.Errorf(fmtInitFolderErr, folder, err))
	}
	_, _ = fmt.Fprintf(os.Stdout, "wrote %s\n", visible.Name(path))
	return exitOK
}

// runSync backs both `ingest` (deleteVanished=false) and `reconcile` (=true).
func runSync(ctx context.Context, command string, args []string, deleteVanished bool) int {
	folder, rest, ok := popFolder(args)
	if !ok {
		return exitUsage
	}
	fs := flag.NewFlagSet(command, flag.ContinueOnError)
	jsonMode := fs.Bool("json", false, "emit JSON envelope")
	if err := fs.Parse(rest); err != nil {
		return exitUsage
	}
	c, err := openCollection(folder)
	if err != nil {
		return fail(command, *jsonMode, err)
	}
	defer func() { _ = c.Close() }()

	sync := c.Ingest
	if deleteVanished {
		sync = c.Reconcile
	}
	report, err := sync(ctx)
	if err != nil {
		return fail(command, *jsonMode, err)
	}
	emit(os.Stdout, command, report, *jsonMode, func() string { return summarizeReport(report) })
	// A refused event file is an integrity finding: always non-zero.
	if report.HasRefusals() {
		return exitError
	}
	if report.HasIssues() && c.Config().Validation.OnMalformed == askurfind.OnMalformedError {
		return exitError
	}
	return exitOK
}

// runRetrieve runs a query. Defaults of mode and top-k are applied by
// Collection.Retrieve.
func runRetrieve(ctx context.Context, args []string) int {
	folder, rest, ok := popFolder(args)
	if !ok {
		return exitUsage
	}
	fs := flag.NewFlagSet(cmdRetrieve, flag.ContinueOnError)
	query := fs.String("query", "", "query text")
	mode := fs.String("mode", "", "retrieve mode (default from config)")
	topK := fs.Int("top-k", 0, "max results (default from config)")
	rerank := fs.Bool("rerank", false, "apply recency/confidence/importance boost")
	diversify := fs.Bool("diversify", false, "apply MMR diversity selection")
	expand := fs.Bool("expand", false, "merge each hit's surrounding section into expanded_text")
	pattern := fs.String("pattern", "", "literal substring for chain-mode narrowing")
	jsonMode := fs.Bool("json", false, "emit JSON envelope")
	filters := registerFilterFlags(fs)
	if err := fs.Parse(rest); err != nil {
		return exitUsage
	}
	flt, err := filters.toFilter()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return exitUsage
	}
	c, err := openCollection(folder)
	if err != nil {
		return fail(cmdRetrieve, *jsonMode, err)
	}
	defer func() { _ = c.Close() }()

	results, err := c.Retrieve(ctx, askurfind.RetrieveRequest{
		Query:        *query,
		Filter:       flt,
		Mode:         askurfind.RetrieveMode(*mode),
		TopK:         *topK,
		Rerank:       *rerank,
		Diversify:    *diversify,
		Expand:       *expand,
		ExactPattern: *pattern,
	})
	if err != nil {
		return fail(cmdRetrieve, *jsonMode, err)
	}
	dtos := toResultDTOs(results)
	sayIfEmpty(ctx, c, len(dtos))
	emit(os.Stdout, cmdRetrieve, dtos, *jsonMode, func() string { return summarizeResults(dtos) })
	return exitOK
}

// runList returns filtered memos without scoring.
func runList(ctx context.Context, args []string) int {
	folder, rest, ok := popFolder(args)
	if !ok {
		return exitUsage
	}
	fs := flag.NewFlagSet(cmdList, flag.ContinueOnError)
	sortBy := fs.String("sort", string(askurfind.SortByCreatedAt), "sort field: created_at|importance|confidence")
	limit := fs.Int("limit", askurfind.DefaultListLimit, "max results (0 = unlimited)")
	desc := fs.Bool("desc", true, "sort descending")
	jsonMode := fs.Bool("json", false, "emit JSON envelope")
	filters := registerFilterFlags(fs)
	if err := fs.Parse(rest); err != nil {
		return exitUsage
	}
	flt, err := filters.toFilter()
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return exitUsage
	}
	c, err := openCollection(folder)
	if err != nil {
		return fail(cmdList, *jsonMode, err)
	}
	defer func() { _ = c.Close() }()

	// On the command line `--limit 0` lists everything; in the library 0 means
	// "unset" and a negative limit "all".
	effLimit := *limit
	if effLimit <= 0 {
		effLimit = -1
	}
	chunks, err := c.List(ctx, askurfind.ListRequest{
		Filter: flt, SortBy: askurfind.SortField(*sortBy), Desc: *desc, Limit: effLimit,
	})
	if err != nil {
		return fail(cmdList, *jsonMode, err)
	}
	dtos := chunksToDTOs(chunks)
	sayIfEmpty(ctx, c, len(dtos))
	emit(os.Stdout, cmdList, dtos, *jsonMode, func() string { return summarizeResults(dtos) })
	return exitOK
}

// sayIfEmpty tells no results from no index: one that was never filled, or that
// another version made and this one emptied.
func sayIfEmpty(ctx context.Context, c *askurfind.Collection, results int) {
	if results > 0 {
		return
	}
	if stats, err := c.Stats(ctx); err == nil && len(stats) == 0 {
		fmt.Fprintln(os.Stderr, noteEmptyIndex)
	}
}

const noteEmptyIndex = "note: nothing is indexed in this folder; run: askur-find ingest <folder>"

// runValidate parses+validates all memos without embedding/storing.
func runValidate(args []string) int {
	folder, rest, ok := popFolder(args)
	if !ok {
		return exitUsage
	}
	fs := flag.NewFlagSet(cmdValidate, flag.ContinueOnError)
	jsonMode := fs.Bool("json", false, "emit JSON envelope")
	if err := fs.Parse(rest); err != nil {
		return exitUsage
	}
	report, err := askurfind.ValidateFolder(folder)
	if err != nil {
		return fail(cmdValidate, *jsonMode, err)
	}
	emit(os.Stdout, cmdValidate, report, *jsonMode, func() string { return summarizeReport(report) })
	if report.HasIssues() {
		return exitError
	}
	return exitOK
}

// runBackfill embeds pending/mis-stamped chunks (embedder-outage healing +
// model-swap re-embed). Idempotent.
func runBackfill(ctx context.Context, args []string) int {
	folder, rest, ok := popFolder(args)
	if !ok {
		return exitUsage
	}
	fs := flag.NewFlagSet(cmdBackfill, flag.ContinueOnError)
	jsonMode := fs.Bool("json", false, "emit JSON envelope")
	if err := fs.Parse(rest); err != nil {
		return exitUsage
	}
	c, err := openCollection(folder)
	if err != nil {
		return fail(cmdBackfill, *jsonMode, err)
	}
	defer func() { _ = c.Close() }()

	n, err := c.BackfillEmbeddings(ctx)
	if err != nil {
		return fail(cmdBackfill, *jsonMode, err)
	}
	data := backfillDTO{Backfilled: n}
	emit(os.Stdout, cmdBackfill, data, *jsonMode, func() string { return fmt.Sprintf(fmtBackfillSummary, n) })
	return exitOK
}

// runHealth prints the two-axis health report; exits non-zero when either
// axis is down so scripts/probes can branch on the exit code.
func runHealth(ctx context.Context, args []string) int {
	folder, rest, ok := popFolder(args)
	if !ok {
		return exitUsage
	}
	fs := flag.NewFlagSet(cmdHealth, flag.ContinueOnError)
	jsonMode := fs.Bool("json", false, "emit JSON envelope")
	if err := fs.Parse(rest); err != nil {
		return exitUsage
	}
	c, err := openCollection(folder)
	if err != nil {
		return fail(cmdHealth, *jsonMode, err)
	}
	defer func() { _ = c.Close() }()

	rep := c.Health(ctx)
	emit(os.Stdout, cmdHealth, rep, *jsonMode, func() string { return summarizeHealth(rep) })
	if !rep.OK() {
		return exitError
	}
	return exitOK
}

// runStats prints per-subpath memo/chunk/pending counts.
func runStats(ctx context.Context, args []string) int {
	folder, rest, ok := popFolder(args)
	if !ok {
		return exitUsage
	}
	fs := flag.NewFlagSet(cmdStats, flag.ContinueOnError)
	jsonMode := fs.Bool("json", false, "emit JSON envelope")
	if err := fs.Parse(rest); err != nil {
		return exitUsage
	}
	c, err := openCollection(folder)
	if err != nil {
		return fail(cmdStats, *jsonMode, err)
	}
	defer func() { _ = c.Close() }()

	stats, err := c.Stats(ctx)
	if err != nil {
		return fail(cmdStats, *jsonMode, err)
	}
	emit(os.Stdout, cmdStats, stats, *jsonMode, func() string { return summarizeStats(stats) })
	return exitOK
}

// runTombstone rewrites the addressed memo FILES to status: tombstoned and
// re-ingests them (files are the source of truth — never an rm, never an
// index-only delete). Exactly one of --memo-ids / --source-ids is required.
func runTombstone(ctx context.Context, args []string) int {
	folder, rest, ok := popFolder(args)
	if !ok {
		return exitUsage
	}
	fs := flag.NewFlagSet(cmdTombstone, flag.ContinueOnError)
	memoIDs := fs.String("memo-ids", "", "comma-separated memo ids (mem_…)")
	sourceIDs := fs.String("source-ids", "", "comma-separated source ids")
	jsonMode := fs.Bool("json", false, "emit JSON envelope")
	if err := fs.Parse(rest); err != nil {
		return exitUsage
	}
	memos, sources := splitCSV(*memoIDs), splitCSV(*sourceIDs)
	if (len(memos) == 0) == (len(sources) == 0) {
		fmt.Fprintln(os.Stderr, errTombstoneIDsUsage)
		return exitUsage
	}
	c, err := openCollection(folder)
	if err != nil {
		return fail(cmdTombstone, *jsonMode, err)
	}
	defer func() { _ = c.Close() }()

	var n int
	if len(memos) > 0 {
		n, err = c.TombstoneByMemoID(ctx, memos...)
	} else {
		n, err = c.TombstoneBySourceID(ctx, sources...)
	}
	if err != nil {
		return fail(cmdTombstone, *jsonMode, err)
	}
	data := tombstoneDTO{Tombstoned: n}
	emit(os.Stdout, cmdTombstone, data, *jsonMode, func() string { return fmt.Sprintf(fmtTombstoneSummary, n) })
	return exitOK
}

// runSegments lists every indexed event-log segment with its incremental
// state and persisted line issues.
func runSegments(ctx context.Context, args []string) int {
	folder, rest, ok := popFolder(args)
	if !ok {
		return exitUsage
	}
	fs := flag.NewFlagSet(cmdSegments, flag.ContinueOnError)
	jsonMode := fs.Bool("json", false, "emit JSON envelope")
	if err := fs.Parse(rest); err != nil {
		return exitUsage
	}
	c, err := openCollection(folder)
	if err != nil {
		return fail(cmdSegments, *jsonMode, err)
	}
	defer func() { _ = c.Close() }()

	states, err := c.EventSegments(ctx)
	if err != nil {
		return fail(cmdSegments, *jsonMode, err)
	}
	emit(os.Stdout, cmdSegments, states, *jsonMode, func() string { return summarizeSegments(states) })
	return exitOK
}

// runSegmentDelete drops every indexed document of the given segments
// (erasure, rotation); --compact then rewrites the index file.
func runSegmentDelete(ctx context.Context, args []string) int {
	folder, rest, ok := popFolder(args)
	if !ok {
		return exitUsage
	}
	fs := flag.NewFlagSet(cmdSegmentDelete, flag.ContinueOnError)
	segments := fs.String("segments", "", "comma-separated segment ids (event file basename without .jsonl)")
	compact := fs.Bool("compact", false, "FTS merge + VACUUM + WAL truncate after deleting")
	jsonMode := fs.Bool("json", false, "emit JSON envelope")
	if err := fs.Parse(rest); err != nil {
		return exitUsage
	}
	ids := splitCSV(*segments)
	if len(ids) == 0 {
		fmt.Fprintln(os.Stderr, errSegmentsUsage)
		return exitUsage
	}
	c, err := openCollection(folder)
	if err != nil {
		return fail(cmdSegmentDelete, *jsonMode, err)
	}
	defer func() { _ = c.Close() }()

	n, err := c.DeleteEventSegments(ctx, ids...)
	if err != nil {
		return fail(cmdSegmentDelete, *jsonMode, err)
	}
	if *compact {
		if err := c.Compact(ctx); err != nil {
			return fail(cmdSegmentDelete, *jsonMode, err)
		}
	}
	data := segmentDeleteDTO{Deleted: n, Compacted: *compact}
	emit(os.Stdout, cmdSegmentDelete, data, *jsonMode, func() string { return fmt.Sprintf(fmtSegmentDeleteSummary, n, *compact) })
	return exitOK
}

// ---- result DTOs + summaries ----

const (
	summaryTextCap   = 120
	fmtInitFolderErr = "%s: %w"

	fmtBackfillSummary  = "backfilled=%d"
	fmtTombstoneSummary = "tombstoned=%d"
	fmtHealthSummary    = "index=%s embedder=%s pending_embeds=%d"
	fmtHealthAxisErr    = "\n  %s: %s"
	fmtStatsLine        = "\n  %-24s memos=%d events=%d chunks=%d pending_embeds=%d"
	healthAxisOK        = "ok"
	healthAxisDown      = "DOWN"
	healthIndexAxis     = "index"
	healthEmbedderAxis  = "embedder"
	statsRootLabel      = "(root)"
	statsEmpty          = "(empty index)"

	errTombstoneIDsUsage = "error: exactly one of --memo-ids or --source-ids is required"

	errSegmentsUsage        = "error: --segments is required"
	fmtSegmentDeleteSummary = "deleted_segments=%d compacted=%t"
	fmtSegmentLine          = "\n  %-24s offset=%d lines=%d events=%d issues=%d sha256=%s\n      %s"
	fmtSegmentIssueLine     = "\n      %s line %d @%d [%s] %s"
	segmentsEmpty           = "(no event segments)"
	fmtEventSummary         = "\nevents: files=%d ingested=%d unchanged=%d chunks=%d metadata_only=%d pending_embeds=%d blank=%d partial_tails=%d deleted_segments=%d issues=%d warnings=%d refused=%d"
	fmtEventIssueLine       = "\n  EVENT_%s %s:%d [%s] %s"
	fmtRefusedLine          = "\n  REFUSED %s (%s) %s: %s"
	fmtEventProvenance      = " {%s %s tier=%s untrusted_in=%t sensitive_in=%t %s}"
)

// segmentDeleteDTO is the segment-delete JSON payload.
type segmentDeleteDTO struct {
	Deleted   int  `json:"deleted"`
	Compacted bool `json:"compacted"`
}

// sayf is Fprintf for a summary: strings come from files and from a server, and
// each keeps to its line.
func sayf(b *strings.Builder, format string, args ...any) {
	for i, a := range args {
		if v := reflect.ValueOf(a); v.Kind() == reflect.String {
			args[i] = visible.Words(v.String())
		}
	}
	fmt.Fprintf(b, format, args...)
}

func summarizeSegments(states []askurfind.EventSegmentState) string {
	if len(states) == 0 {
		return segmentsEmpty
	}
	var b strings.Builder
	sayf(&b, "%d segment(s):", len(states))
	for _, st := range states {
		sayf(&b, fmtSegmentLine, st.Segment, st.ByteOffset, st.Lines, st.Events, st.IssueCount, st.PrefixSHA256, st.Path)
		for _, iss := range st.Issues {
			sayf(&b, fmtSegmentIssueLine, strings.ToUpper(iss.Severity), iss.Line, iss.ByteOffset, iss.Field, iss.Detail)
		}
	}
	return b.String()
}

// backfillDTO / tombstoneDTO are the JSON envelope payloads of the two
// count-returning maintenance commands.
type backfillDTO struct {
	Backfilled int `json:"backfilled"`
}

type tombstoneDTO struct {
	Tombstoned int `json:"tombstoned"`
}

func summarizeHealth(rep askurfind.HealthReport) string {
	axis := func(ok bool) string {
		if ok {
			return healthAxisOK
		}
		return healthAxisDown
	}
	var b strings.Builder
	sayf(&b, fmtHealthSummary, axis(rep.IndexOK), axis(rep.EmbedderOK), rep.PendingEmbeds)
	if rep.IndexErr != "" {
		sayf(&b, fmtHealthAxisErr, healthIndexAxis, rep.IndexErr)
	}
	if rep.EmbedderErr != "" {
		sayf(&b, fmtHealthAxisErr, healthEmbedderAxis, rep.EmbedderErr)
	}
	return b.String()
}

func summarizeStats(stats []askurfind.SubpathStats) string {
	if len(stats) == 0 {
		return statsEmpty
	}
	var b strings.Builder
	sayf(&b, "%d subpath(s):", len(stats))
	for _, st := range stats {
		label := st.Subpath
		if label == "" {
			label = statsRootLabel
		}
		sayf(&b, fmtStatsLine, label, st.Memos, st.Events, st.Chunks, st.PendingEmbeds)
	}
	return b.String()
}

type resultDTO struct {
	ChunkID      string   `json:"chunk_id"`
	MemoID       string   `json:"memo_id"` // the event id for event documents
	DocKind      string   `json:"doc_kind"`
	Score        float64  `json:"score"`
	VectorScore  float64  `json:"vector_score"`
	LexicalScore float64  `json:"lexical_score"`
	RerankFactor float64  `json:"rerank_factor,omitempty"`
	HeadingPath  []string `json:"heading_path"`
	Scope        string   `json:"scope"`
	MemoryType   string   `json:"memory_type"`
	Text         string   `json:"text"`
	ExpandedText string   `json:"expanded_text,omitempty"`
	// Event is the hit's provenance (trust tier, taint, ids, ts, file
	// position) — present on every event hit.
	Event *askurfind.EventMeta `json:"event,omitempty"`
}

func toResultDTOs(results []askurfind.ScoredChunk) []resultDTO {
	out := make([]resultDTO, len(results))
	for i, sc := range results {
		out[i] = resultDTO{
			ChunkID: sc.Chunk.ID, MemoID: sc.Chunk.MemoID, Score: sc.Score,
			VectorScore: sc.VectorScore, LexicalScore: sc.LexicalScore,
			RerankFactor: sc.RerankFactor,
			HeadingPath:  sc.Chunk.HeadingPath, Scope: string(sc.Chunk.Frontmatter.Scope),
			MemoryType: string(sc.Chunk.Frontmatter.MemoryType), Text: sc.Chunk.Text,
			ExpandedText: sc.ExpandedText,
			DocKind:      string(sc.Chunk.DocKind), Event: sc.Chunk.Event,
		}
	}
	return out
}

func chunksToDTOs(chunks []askurfind.Chunk) []resultDTO {
	scored := make([]askurfind.ScoredChunk, len(chunks))
	for i, c := range chunks {
		scored[i] = askurfind.ScoredChunk{Chunk: c}
	}
	return toResultDTOs(scored)
}

func summarizeReport(r *askurfind.IngestReport) string {
	var b strings.Builder
	sayf(&b, "ingested=%d skipped=%d deleted=%d chunks=%d pending_embeds=%d issues=%d duplicates=%d",
		r.Ingested, r.Skipped, r.Deleted, r.ChunkCount, r.PendingEmbeds, len(r.Issues), len(r.NearDuplicates))
	for _, iss := range r.Issues {
		sayf(&b, "\n  ISSUE %s [%s]: %s", iss.Path, iss.Field, iss.Detail)
	}
	for _, dup := range r.NearDuplicates {
		sayf(&b, "\n  DUP %s == %s (%s)", dup.MemoID, dup.DupMemoID, dup.DupPath)
	}
	for _, sf := range r.SimilarFlags {
		sayf(&b, "\n  SIMILAR %s ~ %s (%.3f, %s)", sf.MemoID, sf.OtherMemoID, sf.Similarity, sf.OtherPath)
	}
	if ev := r.Events; ev != nil {
		sayf(&b, fmtEventSummary, ev.Files, ev.Ingested, ev.Unchanged, ev.ChunkCount, ev.MetadataOnly,
			ev.PendingEmbeds, ev.BlankLines, ev.PartialTails, ev.Deleted, len(ev.Issues), len(ev.Warnings), len(ev.Refused))
		for _, iss := range append(append([]askurfind.EventLineIssue{}, ev.Issues...), ev.Warnings...) {
			sayf(&b, fmtEventIssueLine, strings.ToUpper(iss.Severity), iss.Path, iss.Line, iss.Field, iss.Detail)
		}
		for _, rf := range ev.Refused {
			sayf(&b, fmtRefusedLine, rf.Path, rf.Segment, rf.Code, rf.Detail)
		}
	}
	return b.String()
}

func summarizeResults(dtos []resultDTO) string {
	if len(dtos) == 0 {
		return "(no results)"
	}
	var b strings.Builder
	sayf(&b, "%d result(s):", len(dtos))
	for i, d := range dtos {
		prov := ""
		if e := d.Event; e != nil {
			prov = fmt.Sprintf(fmtEventProvenance, e.Kind, e.Channel, e.TrustTier, e.Taint.UntrustedIn, e.Taint.SensitiveIn, e.TS.Format(time.RFC3339Nano))
		}
		sayf(&b, "\n  %2d. [%.4f] %s %s%s\n      %s",
			i+1, d.Score, d.MemoID, strings.Join(d.HeadingPath, " › "), prov, capText(d.Text))
	}
	return b.String()
}

func capText(s string) string {
	s = visible.Words(strings.TrimSpace(s))
	r := []rune(s)
	if len(r) <= summaryTextCap {
		return s
	}
	return string(r[:summaryTextCap]) + "…"
}
