// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"fmt"
	"path/filepath"
	"strconv"

	"github.com/itsatony/go-cuserr"
	gonanoid "github.com/matoous/go-nanoid/v2"
)

// Error codes. Every error askur-find returns carries one of these and a
// go-cuserr category, so that callers can branch on the class without matching
// messages.
const (
	errCodeConfigInvalid   = "ASKUR_FIND_CONFIG_INVALID"
	errCodeMemoMalformed   = "ASKUR_FIND_MEMO_MALFORMED"
	errCodeMemoUnreadable  = "ASKUR_FIND_MEMO_UNREADABLE"
	errCodeChunkFailed     = "ASKUR_FIND_CHUNK_FAILED"
	errCodeEmbedFailed     = "ASKUR_FIND_EMBED_FAILED"
	errCodeDimMismatch     = "ASKUR_FIND_DIM_MISMATCH"
	errCodeStoreIO         = "ASKUR_FIND_STORE_IO"
	errCodeModeUnsupported = "ASKUR_FIND_MODE_UNSUPPORTED"
	errCodeFolderInvalid   = "ASKUR_FIND_FOLDER_INVALID"
	errCodeConfigExists    = "ASKUR_FIND_CONFIG_EXISTS"
	errCodeTombstoneFailed = "ASKUR_FIND_TOMBSTONE_FAILED"
	errCodeChainInput      = "ASKUR_FIND_CHAIN_INPUT"
	errCodeFilterInvalid   = "ASKUR_FIND_FILTER_INVALID"

	// Event logs and embedder.
	errCodeEmbedderAbsent       = "ASKUR_FIND_EMBEDDER_ABSENT"
	errCodeEventsDisabled       = "ASKUR_FIND_EVENTS_DISABLED"
	errCodeEventLineMalformed   = "ASKUR_FIND_EVENT_LINE_MALFORMED"
	errCodeSegmentPrefixChanged = "ASKUR_FIND_SEGMENT_PREFIX_CHANGED"
	errCodeSegmentConflict      = "ASKUR_FIND_SEGMENT_CONFLICT"
	errCodeEventFileUnreadable  = "ASKUR_FIND_EVENT_FILE_UNREADABLE"
)

// Exported error codes a consumer is expected to branch on (cuserr.IsErrorCode).
const (
	// ErrCodeSegmentPrefixChanged: an event file's already-indexed prefix
	// changed — refused; rebuild the segment explicitly.
	ErrCodeSegmentPrefixChanged = errCodeSegmentPrefixChanged
	// ErrCodeSegmentConflict: two files claim the same segment id.
	ErrCodeSegmentConflict = errCodeSegmentConflict
	// ErrCodeEventLineMalformed: a malformed line stopped a strict ingest.
	ErrCodeEventLineMalformed = errCodeEventLineMalformed
	// ErrCodeEmbedderAbsent: a semantic/chain query on a lexical-only collection.
	ErrCodeEmbedderAbsent = errCodeEmbedderAbsent
	// ErrCodeEventsDisabled: an event API call on a collection without events.enabled.
	ErrCodeEventsDisabled = errCodeEventsDisabled
)

const (
	errMsgConfigInvalid   = "invalid askur-find configuration"
	errMsgMemoMalformed   = "memo front-matter failed validation"
	errMsgMemoUnreadable  = "memo file could not be read"
	errMsgChunkFailed     = "failed to chunk memo body"
	errMsgEmbedFailed     = "embedding request failed"
	errMsgDimMismatch     = "embedding dimension mismatch"
	errMsgStoreIO         = "index store operation failed"
	errMsgModeUnsupported = "unknown retrieve mode"
	errMsgFolderInvalid   = "memory folder is invalid"
	errMsgConfigExists    = "%s already exists in the folder (pass force to overwrite)"
	errMsgTombstoneFailed = "tombstone rewrite of memo file failed"
	errMsgChainInput      = "chain mode requires both an exact pattern and a query"
	errMsgFilterInvalid   = "filter is invalid"

	errMsgEmbedderAbsent       = "this mode needs an embedder; the collection is lexical-only"
	errMsgEventsDisabled       = "event ingest is disabled for this collection (events.enabled: false)"
	errMsgEventLineMalformed   = "malformed event line (strict mode)"
	errMsgSegmentPrefixChanged = "event file's indexed prefix changed; refusing to re-index (rebuild the segment)"
	errMsgSegmentConflict      = "segment id is already indexed from another file"
	errMsgEventFileUnreadable  = "event file could not be read"
)

// Chain-mode input details (which of the two required inputs is missing).
const (
	errDetailChainPatternRequired = "exact_pattern is empty"
	errDetailChainQueryRequired   = "query is empty"
)

// Error metadata keys (constant — surfaced in logs and CLI error envelopes).
const (
	metaKeyPath     = "path"
	metaKeyField    = "field"
	metaKeyDetail   = "detail"
	metaKeyMode     = "mode"
	metaKeyExpected = "expected"
	metaKeyActual   = "actual"
	metaKeyFolder   = "folder"
	metaKeySegment  = "segment"
	metaKeyLine     = "line"
)

// newConfigInvalidError wraps an underlying error when present, otherwise builds
// a standalone validation error (cross-field checks have no wrapped cause).
func newConfigInvalidError(err error, detail string) error {
	if err != nil {
		return cuserr.WrapWithCustomError(
			err, cuserr.ErrorCategoryValidation, errCodeConfigInvalid, errMsgConfigInvalid,
		).WithMetadata(metaKeyDetail, detail)
	}
	return cuserr.NewCustomErrorWithCategory(
		cuserr.ErrorCategoryValidation, errCodeConfigInvalid, errMsgConfigInvalid,
	).WithMetadata(metaKeyDetail, detail)
}

func newMemoMalformedError(path, field, detail string) error {
	return cuserr.NewCustomErrorWithCategory(
		cuserr.ErrorCategoryValidation, errCodeMemoMalformed, errMsgMemoMalformed,
	).WithMetadata(metaKeyPath, path).WithMetadata(metaKeyField, field).WithMetadata(metaKeyDetail, detail)
}

func wrapMemoUnreadableError(err error, path string) error {
	return cuserr.WrapWithCustomError(
		err, cuserr.ErrorCategoryInternal, errCodeMemoUnreadable, errMsgMemoUnreadable,
	).WithMetadata(metaKeyPath, path)
}

func wrapChunkError(err error, path string) error {
	return cuserr.WrapWithCustomError(
		err, cuserr.ErrorCategoryInternal, errCodeChunkFailed, errMsgChunkFailed,
	).WithMetadata(metaKeyPath, path)
}

func wrapEmbedError(err error, detail string) error {
	return cuserr.WrapWithCustomError(
		err, cuserr.ErrorCategoryExternal, errCodeEmbedFailed, errMsgEmbedFailed,
	).WithMetadata(metaKeyDetail, detail)
}

func newDimMismatchError(expected, actual string) error {
	return cuserr.NewCustomErrorWithCategory(
		cuserr.ErrorCategoryExternal, errCodeDimMismatch, errMsgDimMismatch,
	).WithMetadata(metaKeyExpected, expected).WithMetadata(metaKeyActual, actual)
}

func wrapStoreError(err error, detail string) error {
	return cuserr.WrapWithCustomError(
		err, cuserr.ErrorCategoryInternal, errCodeStoreIO, errMsgStoreIO,
	).WithMetadata(metaKeyDetail, detail)
}

func newModeUnsupportedError(mode string) error {
	return cuserr.NewCustomErrorWithCategory(
		cuserr.ErrorCategoryValidation, errCodeModeUnsupported, errMsgModeUnsupported,
	).WithMetadata(metaKeyMode, mode)
}

// newChainInputError reports a chain-mode request missing one of its two
// required inputs (pattern for the narrowing stage, query for the ranking).
func newChainInputError(detail string) error {
	return cuserr.NewCustomErrorWithCategory(
		cuserr.ErrorCategoryValidation, errCodeChainInput, errMsgChainInput,
	).WithMetadata(metaKeyDetail, detail)
}

// newFilterInvalidError reports a filter value that can match nothing.
func newFilterInvalidError(detail string) error {
	return cuserr.NewCustomErrorWithCategory(
		cuserr.ErrorCategoryValidation, errCodeFilterInvalid, errMsgFilterInvalid+": "+detail,
	).WithMetadata(metaKeyDetail, detail)
}

func wrapFolderInvalidError(err error, folder string) error {
	return cuserr.WrapWithCustomError(
		err, cuserr.ErrorCategoryValidation, errCodeFolderInvalid, errMsgFolderInvalid,
	).WithMetadata(metaKeyFolder, folder)
}

// wrapTombstoneError wraps a failure while rewriting a memo file's status
// (parse, marshal, temp-write, or rename).
func wrapTombstoneError(err error, path string) error {
	return cuserr.WrapWithCustomError(
		err, cuserr.ErrorCategoryInternal, errCodeTombstoneFailed, errMsgTombstoneFailed,
	).WithMetadata(metaKeyPath, path)
}

// newEmbedderAbsentError reports an embedding-dependent query on a
// lexical-only collection.
func newEmbedderAbsentError() error {
	return cuserr.NewCustomErrorWithCategory(
		cuserr.ErrorCategoryValidation, errCodeEmbedderAbsent, errMsgEmbedderAbsent,
	)
}

// newEventsDisabledError reports an event API call on a collection whose
// config does not enable events.
func newEventsDisabledError(folder string) error {
	return cuserr.NewCustomErrorWithCategory(
		cuserr.ErrorCategoryValidation, errCodeEventsDisabled, errMsgEventsDisabled,
	).WithMetadata(metaKeyFolder, folder)
}

// newEventLineError reports the malformed line that stopped a strict ingest.
func newEventLineError(iss EventLineIssue) error {
	return cuserr.NewCustomErrorWithCategory(
		cuserr.ErrorCategoryValidation, errCodeEventLineMalformed, errMsgEventLineMalformed,
	).WithMetadata(metaKeyPath, iss.Path).WithMetadata(metaKeySegment, iss.Segment).
		WithMetadata(metaKeyLine, strconv.Itoa(iss.Line)).WithMetadata(metaKeyField, iss.Field).
		WithMetadata(metaKeyDetail, iss.Detail)
}

// newSegmentPrefixChangedError refuses an event file whose indexed prefix no
// longer matches (append-only violated).
func newSegmentPrefixChangedError(path, segment, detail string) error {
	return cuserr.NewCustomErrorWithCategory(
		cuserr.ErrorCategoryConflict, errCodeSegmentPrefixChanged, errMsgSegmentPrefixChanged,
	).WithMetadata(metaKeyPath, path).WithMetadata(metaKeySegment, segment).WithMetadata(metaKeyDetail, detail)
}

// newSegmentConflictError refuses a second file claiming an indexed segment id.
func newSegmentConflictError(path, segment, detail string) error {
	return cuserr.NewCustomErrorWithCategory(
		cuserr.ErrorCategoryConflict, errCodeSegmentConflict, errMsgSegmentConflict,
	).WithMetadata(metaKeyPath, path).WithMetadata(metaKeySegment, segment).WithMetadata(metaKeyDetail, detail)
}

// wrapEventFileError wraps an I/O failure on an event file.
func wrapEventFileError(err error, path string) error {
	return cuserr.WrapWithCustomError(
		err, cuserr.ErrorCategoryInternal, errCodeEventFileUnreadable, errMsgEventFileUnreadable,
	).WithMetadata(metaKeyPath, path)
}

// newConfigExistsError reports that InitFolder refused to overwrite an
// existing .askur-find.config.
func newConfigExistsError(path string) error {
	return cuserr.NewCustomErrorWithCategory(
		cuserr.ErrorCategoryValidation, errCodeConfigExists, fmt.Sprintf(errMsgConfigExists, filepath.Base(path)),
	).WithMetadata(metaKeyPath, path)
}

// ---- prefixed nanoID generation (never UUIDs/integers) ----

// NewMemoID / NewChunkID mint prefixed nanoIDs. gonanoid.Must panics only on a
// crypto/rand failure, which is unrecoverable for an ID generator.
func NewMemoID() string  { return MemoIDPrefix + gonanoid.Must() }
func NewChunkID() string { return ChunkIDPrefix + gonanoid.Must() }
