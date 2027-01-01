// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

// Parsing of event lines (pure, no I/O). The structs below mirror the format
// (docs/jsonl-ingest.md) field by field, so that a strict decode notices unknown
// fields; validation.on_unknown_field decides: error rejects the line, warn
// indexes it and records a warning, ignore indexes it silently. What is in
// content.attachments and meta is the writer's own and not looked at, except
// meta.supersedes.
//
// What a parsed line has been checked for: no duplicate key at any depth and no
// key that only case-folds onto a schema field (askurfind.event.keys.go); schema
// is the expected number; id is evt_ + [0-9A-Za-z]+ (at most 64); ts is present
// and representable; role and trust_tier are known values; kind and source are
// not empty; taint is present with both flags (a line without them is never
// indexed as clean); content is present; parent_id and meta.supersedes are event
// ids. It has not been checked for what the events mean: that referenced ids
// exist, that taint is inherited correctly, that content was redacted. askur-find
// indexes the log; it does not validate it.

type eventLineJSON struct {
	Schema    *int                       `json:"schema"`
	ID        string                     `json:"id"`
	TS        *time.Time                 `json:"ts"`
	Kind      string                     `json:"kind"`
	Role      string                     `json:"role"`
	Source    string                     `json:"source"`
	SenderRef string                     `json:"sender_ref"`
	TrustTier string                     `json:"trust_tier"`
	Taint     *eventTaintJSON            `json:"taint"`
	ThreadID  string                     `json:"thread_id"`
	ParentID  string                     `json:"parent_id"`
	SessionID string                     `json:"session_id"`
	Because   []string                   `json:"because"`
	Content   *eventContentJSON          `json:"content"`
	Meta      map[string]json.RawMessage `json:"meta"`
}

type eventTaintJSON struct {
	UntrustedIn *bool    `json:"untrusted_in"`
	SensitiveIn *bool    `json:"sensitive_in"`
	Origin      []string `json:"origin"`
}

type eventContentJSON struct {
	Text        string          `json:"text"`
	Attachments json.RawMessage `json:"attachments"`
}

// Event-line validation vocabulary.
const (
	eventIDAlphabet  = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	eventIDMaxLength = 64

	eventKindMaxLength = 64
	metaKeySupersedes  = "supersedes"

	sourceChannelSep = ":"
	unknownFieldErr  = "json: unknown field "

	// ts must be representable as UnixNano (the precise range filter).
	tsMinYear = 1678
	tsMaxYear = 2261

	evFieldJSON       = "json"
	evFieldSchema     = "schema"
	evFieldID         = "id"
	evFieldTS         = "ts"
	evFieldKind       = "kind"
	evFieldRole       = "role"
	evFieldSource     = "source"
	evFieldTrustTier  = "trust_tier"
	evFieldTaint      = "taint"
	evFieldContent    = "content"
	evFieldParentID   = "parent_id"
	evFieldSupersedes = "meta.supersedes"
	evFieldLine       = "line"

	evDetailTrailing     = "trailing data after the JSON object"
	evDetailMissing      = "missing (required)"
	evDetailUnknownValue = "unknown value"
	evDetailPrefix       = "must be %s followed by [0-9A-Za-z] (max 64 chars)"
	evDetailTooLong      = "longer than 64 bytes"
	evDetailNoString     = "must be a string"
	evDetailTaintFlags   = "must carry both untrusted_in and sensitive_in"
	evDetailTSRange      = "out of the representable range"
	evDetailOversized    = "line exceeds events.max_line_bytes"
	evDetailDuplicate    = "duplicate event id (already indexed at %s:%d)"
	evDetailDuplicateRun = "duplicate event id (already in this file at line %d)"
	evDetailIDTaken      = "event id collides with an indexed %s document"
	violationSep         = "; "
)

var (
	validEventRoles = map[string]bool{
		string(EventRoleUser): true, string(EventRoleAssistant): true, string(EventRoleTool): true, string(EventRoleSystem): true,
	}
	validTrustTiers = map[string]bool{
		string(TrustTierOwner): true, string(TrustTierOrg): true, string(TrustTierAttestedPeer): true,
		string(TrustTierKnown): true, string(TrustTierUnknown): true, string(TrustTierHostile): true,
	}
)

// lineParse is the outcome of parsing one non-blank line: either an event
// (optionally with a warning) or an issue (field + detail).
type lineParse struct {
	ev          *eventLineJSON
	warn        string // non-empty: indexed, but worth a look (unknown fields)
	issueField  string
	issueDetail string
	eventID     string // best-effort id, also on issues
}

// parseEventLine decodes + validates one line (newline already stripped).
func parseEventLine(line []byte, onUnknownField string, schema int) lineParse {
	// Exact keys first, in EVERY policy: a duplicate or case-variant key
	// could make askur-find read different provenance than another parser
	// (askurfind.event.keys.go).
	if v := checkEventKeys(line); v != nil {
		return lineParse{issueField: v.path, issueDetail: v.detail}
	}
	var ev eventLineJSON
	strictErr := decodeEventStrict(line, &ev, true)
	var out lineParse
	if strictErr != nil {
		msg := strictErr.Error()
		if !strings.HasPrefix(msg, unknownFieldErr) || onUnknownField == OnUnknownFieldError {
			return lineParse{issueField: evFieldJSON, issueDetail: msg, eventID: bestEffortID(line)}
		}
		ev = eventLineJSON{}
		if err := decodeEventStrict(line, &ev, false); err != nil {
			return lineParse{issueField: evFieldJSON, issueDetail: err.Error(), eventID: bestEffortID(line)}
		}
		if onUnknownField == OnUnknownFieldWarn {
			out.warn = msg
		}
	}
	out.eventID = ev.ID
	if field, detail := validateEventLine(&ev, schema); field != "" {
		out.issueField, out.issueDetail = field, detail
		return out
	}
	out.ev = &ev
	return out
}

// Unknown-field policy values (validation.on_unknown_field).
const (
	OnUnknownFieldError  = "error"
	OnUnknownFieldWarn   = "warn"
	OnUnknownFieldIgnore = "ignore"
)

func decodeEventStrict(line []byte, ev *eventLineJSON, strict bool) error {
	dec := json.NewDecoder(bytes.NewReader(line))
	if strict {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(ev); err != nil {
		return err
	}
	// Anything but whitespace after the object (a second value, a stray
	// brace, garbage) makes the line malformed.
	if len(bytes.TrimSpace(line[dec.InputOffset():])) > 0 {
		return errTrailingData
	}
	return nil
}

// errTrailingData is the decode error for anything after the JSON object.
var errTrailingData = trailingDataError{}

type trailingDataError struct{}

func (trailingDataError) Error() string { return evDetailTrailing }

// bestEffortID pulls a string "id" out of an otherwise-rejected line so the
// issue can name the event when possible.
func bestEffortID(line []byte) string {
	var probe struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(line, &probe); err != nil {
		return ""
	}
	return probe.ID
}

// validateEventLine returns the first violating field and ALL violations
// joined (so one report fixes the whole line), or "" when the line is valid.
func validateEventLine(ev *eventLineJSON, schema int) (string, string) {
	var fields, details []string
	add := func(field, detail string) {
		fields = append(fields, field)
		details = append(details, field+": "+detail)
	}
	if ev.Schema == nil || *ev.Schema != schema {
		add(evFieldSchema, "must be "+strconv.Itoa(schema))
	}
	if !hasIDPrefix(ev.ID, EventIDPrefix) {
		add(evFieldID, prefixDetail(EventIDPrefix))
	}
	switch {
	case ev.TS == nil || ev.TS.IsZero():
		add(evFieldTS, evDetailMissing)
	case ev.TS.Year() < tsMinYear || ev.TS.Year() > tsMaxYear:
		add(evFieldTS, evDetailTSRange)
	}
	switch {
	case ev.Kind == "":
		add(evFieldKind, evDetailMissing)
	case len(ev.Kind) > eventKindMaxLength:
		add(evFieldKind, evDetailTooLong)
	}
	if !validEventRoles[ev.Role] {
		add(evFieldRole, evDetailUnknownValue)
	}
	if ev.Source == "" {
		add(evFieldSource, evDetailMissing)
	}
	if !validTrustTiers[ev.TrustTier] {
		add(evFieldTrustTier, evDetailUnknownValue)
	}
	switch {
	case ev.Taint == nil:
		add(evFieldTaint, evDetailMissing)
	case ev.Taint.UntrustedIn == nil || ev.Taint.SensitiveIn == nil:
		add(evFieldTaint, evDetailTaintFlags)
	}
	if ev.Content == nil {
		add(evFieldContent, evDetailMissing)
	}
	supersedes, ok := supersedesOf(ev)
	if !ok {
		add(evFieldSupersedes, evDetailNoString)
	}
	for _, ref := range []struct{ field, id string }{{evFieldParentID, ev.ParentID}, {evFieldSupersedes, supersedes}} {
		if ref.id != "" && !hasIDPrefix(ref.id, EventIDPrefix) {
			add(ref.field, prefixDetail(EventIDPrefix))
		}
	}
	if len(fields) == 0 {
		return "", ""
	}
	return fields[0], strings.Join(details, violationSep)
}

// supersedesOf is meta.supersedes, "" when it is not set; false when it is
// something else than a string.
func supersedesOf(ev *eventLineJSON) (string, bool) {
	raw, ok := ev.Meta[metaKeySupersedes]
	if !ok {
		return "", true
	}
	var id string
	err := json.Unmarshal(raw, &id)
	return id, err == nil
}

func prefixDetail(prefix string) string {
	return strings.Replace(evDetailPrefix, "%s", prefix, 1)
}

// hasIDPrefix reports whether id is prefix + a non-empty [0-9A-Za-z] body
// within the schema's length bound.
func hasIDPrefix(id, prefix string) bool {
	if len(id) > eventIDMaxLength || !strings.HasPrefix(id, prefix) || len(id) == len(prefix) {
		return false
	}
	for _, r := range id[len(prefix):] {
		if !strings.ContainsRune(eventIDAlphabet, r) {
			return false
		}
	}
	return true
}

// sourceChannel is the source's channel: the text before the first ':' (the
// whole source when there is none).
func sourceChannel(source string) string {
	if i := strings.Index(source, sourceChannelSep); i >= 0 {
		return source[:i]
	}
	return source
}

// toEventMeta converts a validated line into the stored provenance (file
// position filled by the caller).
func toEventMeta(ev *eventLineJSON) EventMeta {
	supersedes, _ := supersedesOf(ev) // checked with the line
	return EventMeta{
		ID: ev.ID, TS: ev.TS.UTC(), Kind: EventKind(ev.Kind), Role: EventRole(ev.Role),
		Source: ev.Source, Channel: sourceChannel(ev.Source), SenderRef: ev.SenderRef,
		TrustTier: TrustTier(ev.TrustTier),
		Taint: EventTaint{
			UntrustedIn: *ev.Taint.UntrustedIn, SensitiveIn: *ev.Taint.SensitiveIn, Origin: ev.Taint.Origin,
		},
		ThreadID: ev.ThreadID, SessionID: ev.SessionID, ParentID: ev.ParentID,
		Because: ev.Because, Supersedes: supersedes,
	}
}
