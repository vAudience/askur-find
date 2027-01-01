# `.memo.md` front-matter schema

askur-find ingests **only** `*.memo.md` files. Each carries a YAML front-matter block
(metadata, set by whoever writes the memo) followed by markdown body. The body
is chunked by heading structure; front-matter is denormalized onto every chunk.

A file whose front-matter fails validation is **reported back**, never silently
dropped (`validation.on_malformed`). If the file was indexed before, its earlier
content leaves the index with the same run, until the file is valid again: a
search never finds text that the file no longer holds.

An `id` belongs to one file. A second file with the same id is reported and not
indexed; the first one stays. A file that was moved keeps its id.

## Fields

| Field | Type | Required | Enum / rule | Indexed? |
|---|---|---|---|---|
| `id` | string | ✓ | `mem_` prefix (nanoID) | ✓ (unique) |
| `source_id` | string | | where the memo came from (message id, document id) | stored |
| `source_kind` | enum | ✓ | conversation·document·reflection·tool_output·user_note·derived | stored |
| `origin` | string | | slack·email·telegram·cron·file·agent | ✓ |
| `created_at` | RFC3339 | ✓ | | ✓ (range) |
| `ingested_at` | RFC3339 | | askur-find-stamped | stored |
| `scope` | enum | ✓ | global·project·session | ✓ |
| `scope_ref` | string | | concrete scope key | ✓ |
| `memory_type` | enum | ✓ | fact·event·rule·procedure·preference·decision·reference | ✓ |
| `sensitivity` | enum | ✓ | public·internal·confidential·personal (data classification) | ✓ |
| `data_origin` | string | | whose data it is; `""` = your own | ✓ |
| `entities` | []string | | lowercase slugs | ✓ (ANY-membership) |
| `topics` | []string | | lowercase stems | ✓ (ANY-membership) |
| `project` | string | | | ✓ |
| `confidence` | float | | 0..1 — trust-in-prompt | ✓ (range) |
| `importance` | float | | 0..1 — retain-during-decay | ✓ (range) |
| `expires_at` | RFC3339? | | null = never | ✓ (range) |
| `supersedes` | []string | | `mem_` ids this replaces | stored |
| `status` | enum | ✓ | active·superseded·archived·tombstoned·**held** | ✓ |
| `outcome` | string | | free result label ("worked", "failed", …) | ✓ |
| `derived` | map | | annotations added by tools | stored |
| `tags` | []string | | lowercase | stored |

**Indexed** fields back cheap filters (`Filter` in the retrieval contract).
**Stored** fields are retrievable but not filterable. `entities`/`topics` are
indexed via child tables for ANY-membership filtering; body text is indexed by an
FTS5 virtual table for BM25.

### Why these and not more

`scope`, `memory_type`, `entities` and the date narrow a search; `status`,
`expires_at` and `supersedes` describe the life of a memo; `sensitivity` and
`data_origin` say whose data it is and how it may be used. Every field somebody
must fill is one they can fill wrongly, so the set is small.

`confidence` and `importance` are **separate axes**: confidence gates whether a
recalled memo is trusted in a prompt; importance gates whether it survives decay.

### How some of them behave

- **`status: held`** parks a memo that somebody still has to admit. Like every
  status but `active` it is left out of retrieval and lists unless asked for
  (`--status held`).
- **`outcome`** is a free label and can be filtered by (`Filter.Outcomes`,
  `--outcome a,b`).
- **Sub-directories** are not in the front matter: each chunk carries the
  directory of its file, relative to the folder, and can be filtered by it
  (`Filter.SubpathPrefix`, `--subpath`). So directories can serve as categories.
- **Pending embeddings**: when the embedding server is down, a memo is indexed
  for search by words, and `askur-find backfill` adds the vectors later. After a
  change of model the same command embeds everything anew. Vectors of different
  dimensions are never mixed.
- **Tombstones**: `askur-find tombstone --memo-ids/--source-ids` sets
  `status: tombstoned` in the memo file and indexes it again. No command removes a
  memo file; do that yourself and run `askur-find reconcile`.

## Example

```markdown
---
id: mem_example1
source_id: msg_example1
source_kind: conversation
origin: slack
created_at: 2026-07-01T09:12:00Z
scope: project
scope_ref: project-a1b2c3
memory_type: decision
sensitivity: internal
data_origin: ""
entities: [sam, acme, askur-find]
topics: [memory-architecture, rag]
project: askur-find
confidence: 0.9
importance: 0.7
expires_at: null
supersedes: []
status: active
tags: [storage]
---

## Decision: askur-find storage layer

Vectors live as BLOB columns in the same SQLite database; cosine is computed in Go
over the filtered candidates.

### Rationale

SQLite is needed anyway for filters and full-text search. A second store would
bring nothing.
```

Chunking splits this into `## Decision…` and `### Rationale` chunks, each tagged
with its `heading_path` (e.g. `["Decision: askur-find storage layer", "Rationale"]`) for
citation and parent-section expansion on read.
