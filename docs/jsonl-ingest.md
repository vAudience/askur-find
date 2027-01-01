# JSONL event logs

A memory folder can hold logs beside its `*.memo.md` files, or instead of them:
`*.jsonl` files to which a program appends one event per line, for example the
messages of a chat or what an agent did. Each line becomes a document that can be
searched, with its origin attached. This page is for whoever writes such a log.

Turn it on in `.askur-find.config`:

```yaml
events:
  enabled: true      # off by default: a stray *.jsonl is never indexed
```

## A line

```json
{"schema":1,"id":"evt_7Kd2","ts":"2026-10-26T10:14:03Z","kind":"in","role":"user","source":"email:msg-889","trust_tier":"unknown","taint":{"untrusted_in":true,"sensitive_in":false},"content":{"text":"The invoice is attached."}}
```

One JSON object, ended by a line feed.

| Field | Needed | What it holds |
|---|---|---|
| `schema` | yes | `1`, the version of this format (`events.schema` in the config changes the number that is expected) |
| `id` | yes | `evt_` and letters or digits, at most 64 characters; never used twice in a folder |
| `ts` | yes | time, RFC 3339 |
| `kind` | yes | any text up to 64 bytes: `in`, `out`, `tool`, `system`, or your own |
| `role` | yes | `user`, `assistant`, `tool` or `system` |
| `source` | yes | where it came from; the part before the first `:` is the channel (`email`, `slack`) |
| `trust_tier` | yes | `owner`, `org`, `attested-peer`, `known`, `unknown` or `hostile` |
| `taint` | yes | `untrusted_in` and `sensitive_in`, both true or false: whether untrusted or sensitive text went into this event; optional `origin`, a list of event ids |
| `content` | yes | `text`, which is searched (may be missing); `attachments` may be anything and is not read |
| `sender_ref`, `thread_id`, `session_id` | no | any text; they can be filtered by |
| `parent_id` | no | an event id |
| `because` | no | a list of texts, for example the ids of events that led to this one |
| `meta` | no | an object of your own; only `supersedes`, an event id, is read, and only to be shown |

A field that is not in this table is handled as `validation.on_unknown_field` says:
`error` refuses the line, `warn` indexes it and says so, `ignore` indexes it.

Refused in any case: a key that appears twice in one object, a key that differs
from one of the table only in case (`Trust_Tier`), more than 32 levels of nesting,
and a line over 1 MiB (`events.max_line_bytes`). Two programs could otherwise read
different flags from the same line.

`askur-find` does not check whether the log is true: that the ids exist, or that
the flags are right, is for the writer to see to.

## Writing and indexing

- **Only append.** `ingest` remembers how far it read and a hash of everything up
  to there. When that part changed, the file is refused and nothing of it is
  indexed anew, because a rewritten log should be noticed. To accept the change:
  `askur-find segment-delete <folder> --segments <name>`, then `ingest`.
- **Write whole lines.** A last line without line feed waits for the next run.
- **Name files so that no two are alike.** The name without `.jsonl` is the id of
  the segment, also across directories. Moving a file is fine.
- **Bad lines are reported and skipped**, with file, line number and field, and
  `askur-find segments <folder>` lists them again later. With `events.strict: true`
  the first bad line stops the file instead.
- **Removing a file** and running `askur-find reconcile` removes its events from
  the index. `segment-delete --compact` also rewrites the index file without them.

## Searching

Without `--doc-kind event` a search finds memos only. This keeps out what came from
people you do not know:

```sh
askur-find retrieve <folder> --doc-kind event --query "invoice" \
  --exclude-trust-tier unknown,hostile --untrusted-in false
```

A tier that does not exist, a typing error for instance, is refused; it would
otherwise exclude nothing.

Every hit carries the fields of its line and its place in the file. In Go the same
is in `Filter.Event` and `Chunk.Event`; `Collection.IngestEventFile` indexes one
file after each append. The text is returned as it was written: mark it as foreign
before you give it to a model.
