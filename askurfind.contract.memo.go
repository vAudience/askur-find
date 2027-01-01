// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import "time"

// MemoFrontmatter is the metadata block at the top of every `.memo.md` file,
// written by whoever writes the memo. A file whose front matter fails
// validation is reported back, never silently dropped (see ValidationConfig).
//
//   - Confidence and Importance are separate on purpose: Confidence says how
//     far a recalled memo can be trusted in a prompt, Importance how much it
//     matters to keep it. One number for both would lose that.
//   - Supersedes and Status express that a memo replaces another. askur-find
//     flags similar memos; the caller decides what replaces what.
//   - The set of fields is small: every field a writer must fill is one it can
//     fill wrongly.

// SourceKind classifies where a memo originated.
type SourceKind string

const (
	SourceKindConversation SourceKind = "conversation"
	SourceKindDocument     SourceKind = "document"
	SourceKindReflection   SourceKind = "reflection"
	SourceKindToolOutput   SourceKind = "tool_output"
	SourceKindUserNote     SourceKind = "user_note"
	SourceKindDerived      SourceKind = "derived"
)

// Scope says how far a memo applies.
type Scope string

const (
	ScopeGlobal  Scope = "global"
	ScopeProject Scope = "project"
	ScopeSession Scope = "session"
)

// MemoryType is the semantic category of the remembered content.
type MemoryType string

const (
	MemoryTypeFact       MemoryType = "fact"
	MemoryTypeEvent      MemoryType = "event"
	MemoryTypeRule       MemoryType = "rule"
	MemoryTypeProcedure  MemoryType = "procedure"
	MemoryTypePreference MemoryType = "preference"
	MemoryTypeDecision   MemoryType = "decision"
	MemoryTypeReference  MemoryType = "reference"
)

// Sensitivity is the data classification of a memo.
type Sensitivity string

const (
	SensitivityPublic       Sensitivity = "public"
	SensitivityInternal     Sensitivity = "internal"
	SensitivityConfidential Sensitivity = "confidential"
	SensitivityPersonal     Sensitivity = "personal"
)

// MemoStatus drives lifecycle and the contradiction/supersession chain.
type MemoStatus string

const (
	MemoStatusActive     MemoStatus = "active"
	MemoStatusSuperseded MemoStatus = "superseded"
	MemoStatusArchived   MemoStatus = "archived"
	MemoStatusTombstoned MemoStatus = "tombstoned"
	// MemoStatusHeld parks content that a gate has not admitted yet. Like every
	// status but active, it is left out of retrieval and list unless a filter
	// asks for it.
	MemoStatusHeld MemoStatus = "held"
)

// Prefixed nanoID prefixes (never UUIDs/integers).
const (
	MemoIDPrefix  = "mem_"
	ChunkIDPrefix = "chk_"
)

// MemoFrontmatter is the parsed front matter. The yaml tags define the format
// of the file; the validate tags are checked at ingest. Optional fields carry
// omitempty, so that writing the block anew adds no fields the file never had.
type MemoFrontmatter struct {
	// ---- identity & provenance ----
	ID         string     `yaml:"id"                    json:"id"          validate:"required,startswith=mem_"`
	SourceID   string     `yaml:"source_id,omitempty"   json:"source_id"   validate:"omitempty"` // where the memo came from (message id, document id)
	SourceKind SourceKind `yaml:"source_kind"           json:"source_kind" validate:"required,oneof=conversation document reflection tool_output user_note derived"`
	Origin     string     `yaml:"origin,omitempty"      json:"origin"      validate:"omitempty"` // producing channel/tool: slack|email|telegram|cron|file|agent
	CreatedAt  time.Time  `yaml:"created_at"            json:"created_at"  validate:"required"`
	IngestedAt time.Time  `yaml:"ingested_at,omitempty" json:"ingested_at" validate:"omitempty"` // askur-find-stamped on ingest

	// ---- routing / scoping ----
	Scope       Scope       `yaml:"scope"                 json:"scope"        validate:"required,oneof=global project session"`
	ScopeRef    string      `yaml:"scope_ref,omitempty"   json:"scope_ref"    validate:"omitempty"` // concrete scope key
	MemoryType  MemoryType  `yaml:"memory_type"           json:"memory_type"  validate:"required,oneof=fact event rule procedure preference decision reference"`
	Sensitivity Sensitivity `yaml:"sensitivity"           json:"sensitivity"  validate:"required,oneof=public internal confidential personal"`
	DataOrigin  string      `yaml:"data_origin,omitempty" json:"data_origin"  validate:"omitempty"` // whose data it is; "" = one's own

	// ---- entities & topics ----
	Entities []string `yaml:"entities,omitempty" json:"entities" validate:"omitempty,dive,lowercase"` // normalized entity slugs
	Topics   []string `yaml:"topics,omitempty"   json:"topics"   validate:"omitempty,dive,lowercase"` // normalized topic stems
	Project  string   `yaml:"project,omitempty"  json:"project"  validate:"omitempty"`                // convenience single-project filter

	// ---- lifecycle / decay ----
	Confidence float64    `yaml:"confidence"           json:"confidence" validate:"gte=0,lte=1"` // trust-in-prompt
	Importance float64    `yaml:"importance"           json:"importance" validate:"gte=0,lte=1"` // retain-during-decay
	ExpiresAt  *time.Time `yaml:"expires_at,omitempty" json:"expires_at" validate:"omitempty"`   // hard TTL; nil = never
	Supersedes []string   `yaml:"supersedes,omitempty" json:"supersedes" validate:"omitempty,dive,startswith=mem_"`
	Status     MemoStatus `yaml:"status"               json:"status"     validate:"required,oneof=active superseded archived tombstoned held"`
	// Outcome is a free label for the result of something ("worked", "failed",
	// "partial"), for memos written after an action. It can be filtered by.
	Outcome string `yaml:"outcome,omitempty" json:"outcome,omitempty" validate:"omitempty"`

	// ---- annotations by tools ----
	Derived map[string]string `yaml:"derived,omitempty" json:"derived,omitempty"`

	// ---- freeform ----
	Tags []string `yaml:"tags,omitempty" json:"tags" validate:"omitempty,dive,lowercase"`
}
