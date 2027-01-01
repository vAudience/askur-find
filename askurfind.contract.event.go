// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"fmt"
	"time"
)

// JSONL event logs are the second kind of document next to memos.
//
// A collection with `events.enabled: true` also indexes `*.jsonl` files whose
// lines are events (one JSON object per line, append-only). Each
// line is one document: its id is the event id, its text is content.text
// (empty: metadata only, never embedded), and its provenance (trust tier,
// taint, ids, time) is indexed for filtering and carried on every hit.
// docs/jsonl-ingest.md describes the format, what is guaranteed and what not.

// DocKind discriminates the document kinds a collection can hold.
type DocKind string

const (
	// DocKindMemo is a `*.memo.md` file, the default kind.
	DocKindMemo DocKind = "memo"
	// DocKindEvent is one line of a `*.jsonl` event-log file.
	DocKindEvent DocKind = "event"
)

// EventSchemaVersion is the number a line carries in its `schema` field, unless
// events.schema in the config says another.
const EventSchemaVersion = 1

// Event file + id conventions.
const (
	// EventFileSuffix marks event-log files; the file's basename without it is
	// the SEGMENT ID (unique per collection).
	EventFileSuffix = ".jsonl"
	// EventIDPrefix is the required prefix of an event id.
	EventIDPrefix = "evt_"
)

// EventKind says what an event is. Any short text will do: it is stored, filtered
// and shown, and means nothing to askur-find. These are the common ones.
type EventKind string

const (
	EventKindIn     EventKind = "in"     // a message that came in
	EventKindOut    EventKind = "out"    // an answer that went out
	EventKindTool   EventKind = "tool"   // the result of a tool
	EventKindSystem EventKind = "system" // anything the program itself noted
)

// EventRole is the conversational role of an event.
type EventRole string

const (
	EventRoleUser      EventRole = "user"
	EventRoleAssistant EventRole = "assistant"
	EventRoleTool      EventRole = "tool"
	EventRoleSystem    EventRole = "system"
)

// TrustTier says how far the origin of an event's text is trusted. askur-find indexes and filters it; which tiers count as
// untrusted is for the caller to decide.
type TrustTier string

// Trust tiers, most trusted first.
const (
	TrustTierOwner        TrustTier = "owner"
	TrustTierOrg          TrustTier = "org"
	TrustTierAttestedPeer TrustTier = "attested-peer"
	TrustTierKnown        TrustTier = "known"
	TrustTierUnknown      TrustTier = "unknown"
	TrustTierHostile      TrustTier = "hostile"
)

// EventTaint is the inherited taint flag set of an event.
type EventTaint struct {
	UntrustedIn bool     `json:"untrusted_in"`
	SensitiveIn bool     `json:"sensitive_in"`
	Origin      []string `json:"origin,omitempty"`
}

// EventMeta is the provenance of an event document. It is attached to EVERY
// chunk of the event (Chunk.Event) — so every retrieval hit carries the tier,
// taint, id and ts a consumer needs to render untrusted text inside data
// delimiters — plus the exact file position the event was indexed from.
type EventMeta struct {
	ID         string     `json:"id"`
	TS         time.Time  `json:"ts"`
	Kind       EventKind  `json:"kind"`
	Role       EventRole  `json:"role"`
	Source     string     `json:"source"`
	Channel    string     `json:"channel"` // source text before the first ':' ("slack", "email", "cron")
	SenderRef  string     `json:"sender_ref,omitempty"`
	TrustTier  TrustTier  `json:"trust_tier"`
	Taint      EventTaint `json:"taint"`
	ThreadID   string     `json:"thread_id,omitempty"`
	SessionID  string     `json:"session_id,omitempty"`
	ParentID   string     `json:"parent_id,omitempty"`
	Because    []string   `json:"because,omitempty"`
	Supersedes string     `json:"supersedes,omitempty"` // meta.supersedes — stored, NOT acted on
	Segment    string     `json:"segment"`              // segment id (file basename without .jsonl)
	Line       int        `json:"line"`                 // 1-based line number in the file
	ByteOffset int64      `json:"byte_offset"`          // offset of the line's first byte
	LineSHA256 string     `json:"line_sha256"`          // sha256 hex of the raw line (without its newline)
	// MetadataOnly reports that the event carried no content.text: it is
	// filterable and listable but has no lexical or vector presence.
	MetadataOnly bool `json:"metadata_only,omitempty"`
}

// EventFilter constrains EVENT documents. It is ANDed with Filter's common
// fields; it never constrains memo documents (see Filter.DocKinds). Zero-value
// fields are ignored; slice fields match ANY.
type EventFilter struct {
	Kinds    []EventKind
	Roles    []EventRole
	Channels []string // source channel (text before the first ':')
	// SourcePrefix is a literal (wildcard-escaped) prefix of the full source,
	// e.g. "slack:C0123/".
	SourcePrefix string
	SenderRefs   []string
	// TrustTiers is an allow-list; ExcludeTrustTiers a deny-list. Both may be
	// set. Excluding {unknown, hostile} is how a consumer keeps untrusted
	// bytes out of a result set.
	TrustTiers        []TrustTier
	ExcludeTrustTiers []TrustTier
	// UntrustedIn / SensitiveIn: nil = no constraint; non-nil = must equal.
	UntrustedIn *bool
	SensitiveIn *bool
	ThreadIDs   []string
	SessionIDs  []string
	Segments    []string
	// TSFrom / TSTo bound the event ts, inclusive, at full (nanosecond)
	// precision. Filter.CreatedAfter/CreatedBefore also apply to events (at
	// second precision) since an event's created_at is its ts.
	TSFrom *time.Time
	TSTo   *time.Time
}

// IsZero reports whether the filter carries no constraint.
func (f EventFilter) IsZero() bool {
	return len(f.Kinds) == 0 && len(f.Roles) == 0 && len(f.Channels) == 0 && f.SourcePrefix == "" &&
		len(f.SenderRefs) == 0 && len(f.TrustTiers) == 0 && len(f.ExcludeTrustTiers) == 0 &&
		f.UntrustedIn == nil && f.SensitiveIn == nil && len(f.ThreadIDs) == 0 && len(f.SessionIDs) == 0 &&
		len(f.Segments) == 0 && f.TSFrom == nil && f.TSTo == nil
}

// Valid reports whether t is one of the tiers an event can have.
func (t TrustTier) Valid() bool { return validTrustTiers[string(t)] }

// check refuses a trust tier that no event can have. In ExcludeTrustTiers such a
// value, a typing error for instance, would exclude nothing, and the caller
// would get what it wanted to keep out.
func (f Filter) check() error {
	for _, tiers := range [][]TrustTier{f.Event.TrustTiers, f.Event.ExcludeTrustTiers} {
		for _, t := range tiers {
			if !t.Valid() {
				return newFilterInvalidError(fmt.Sprintf("unknown trust tier %q", string(t)))
			}
		}
	}
	return nil
}

// Severity of an EventLineIssue.
const (
	// EventIssueError: the line was NOT indexed (malformed, invalid, duplicate,
	// oversized). Recorded in the index and reported; the file's offset moves
	// past it so later lines still index (unless events.strict).
	EventIssueError = "error"
	// EventIssueWarn: the line WAS indexed but carried something worth a look
	// (unknown fields under validation.on_unknown_field: warn).
	EventIssueWarn = "warn"
)

// EventLineIssue pins one problem to its exact file position. Never dropped:
// issues are returned on the IngestReport AND persisted per segment
// (Collection.EventSegments), so a later run can still list them.
type EventLineIssue struct {
	Path       string `json:"path"`
	Segment    string `json:"segment"`
	Line       int    `json:"line"`
	ByteOffset int64  `json:"byte_offset"`
	EventID    string `json:"event_id,omitempty"` // when the line decoded far enough to carry one
	Field      string `json:"field"`
	Detail     string `json:"detail"`
	Severity   string `json:"severity"`
}

// SegmentRefusal reports an event file askur-find refused to touch: its already
// indexed prefix changed (an append-only log was rewritten) or its segment id
// collides with another file. The previously indexed rows are left exactly as
// they were; recovery is an explicit rebuild (DeleteEventSegments + ingest).
type SegmentRefusal struct {
	Path    string `json:"path"`
	Segment string `json:"segment"`
	Code    string `json:"code"`
	Detail  string `json:"detail"`
}

// EventIngestReport summarizes the event side of an ingest/reconcile run.
type EventIngestReport struct {
	Files         int              `json:"files"`          // event files examined
	Unchanged     int              `json:"unchanged"`      // files with no new complete line
	Ingested      int              `json:"ingested"`       // events newly indexed
	ChunkCount    int              `json:"chunk_count"`    // chunks written for them
	MetadataOnly  int              `json:"metadata_only"`  // events without content.text
	PendingEmbeds int              `json:"pending_embeds"` // chunks stored without a vector (embedder down)
	BlankLines    int              `json:"blank_lines"`    // whitespace-only lines consumed
	PartialTails  int              `json:"partial_tails"`  // files ending in an unterminated line (left for the next run)
	Deleted       int              `json:"deleted"`        // segments dropped because their file vanished (reconcile)
	Issues        []EventLineIssue `json:"issues,omitempty"`
	Warnings      []EventLineIssue `json:"warnings,omitempty"`
	Refused       []SegmentRefusal `json:"refused,omitempty"`
}

// EventSegmentState is the persisted incremental-ingest state of one event
// file: how far it was read and the sha256 of exactly that prefix.
//
// Path is CANONICAL: slash-separated, relative to the collection folder after
// both are made absolute and symlink-evaluated — so the same file reached via
// "./", a relative or absolute path, or a symlinked folder is one segment.
// Persisted issue paths (Issues[].Path) use the same form; issues on an
// IngestReport carry the path as the caller gave it.
type EventSegmentState struct {
	Segment      string           `json:"segment"`
	Path         string           `json:"path"`
	ByteOffset   int64            `json:"byte_offset"`   // bytes consumed (always at a line boundary)
	PrefixSHA256 string           `json:"prefix_sha256"` // sha256 hex of bytes [0, ByteOffset)
	Lines        int              `json:"lines"`         // complete lines consumed
	Events       int              `json:"events"`        // events indexed
	IssueCount   int              `json:"issue_count"`   // error-severity lines recorded
	UpdatedAt    time.Time        `json:"updated_at"`
	Issues       []EventLineIssue `json:"issues,omitempty"`
}
