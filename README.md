# askur-find

One search command for Markdown notes and code, for people and for coding
agents. `askur-find find` answers with ranked definitions and note sections, their
lines, and the command to type next. It runs locally, needs no server and no
model, and never runs anything from the tree it searches.

It also contains a small memory engine for Markdown notes (see below).

## Install

You need Go (the version in `go.mod` or newer) and git. It is tested on Linux; for
macOS it is only checked that it builds. Windows is not supported.

```sh
git clone https://github.com/vAudience/askur-find
cd askur-find
go install ./cmd/askur-find
export PATH="$PATH:$(go env GOPATH)/bin"
askur-find version
```

## First search

Still in the clone:

```sh
askur-find map
askur-find find expandEnv
askur-find open askurfind.config.env.go#expandEnv
askur-find find "where is a missing required variable reported" --lang go
```

- `map` outlines a directory or a file.
- `find` takes a name, several names, or a question in words. Narrow it with
  `--path`, `--lang go,ts,py,md`, `--kind`, `--since <commit or date>`.
- `open` shows a handle from an earlier answer, `path`, `path#name` or
  `path:from-to`. A file whose own name holds `#` or `:` comes first.
- An answer is cut to a token budget (`--budget`); the last line says how to get
  the rest. `--json` gives the same as JSON.

Another tree: `askur-find find <words> --repo /path/to/it`. No setup and no config. The
index is kept in your user cache directory (`ASKUR_FIND_CACHE_DIR` overrides it), never
inside the searched tree.

## Keeping files out

In a git work tree, untracked files that git ignores are not searched. To keep
others out of `find`, `open` and `map`, also files git tracks, put a file named
`.askur-findignore` into the tree, in the form of a `.gitignore`:

```
fixtures/
/docs/drafts/
*.generated.go
```

It counts for its directory and everything below, also when you search a directory
further down, and also when git ignores the file itself. Files it excludes are neither
listed nor indexed; what the index held of them is overwritten with the next call.
`.ignore` files are read the same way, within the work tree. The ignore file itself is
listed and searched.

No rule is dropped silently. If an ignore file cannot be read, or a line of
`.askur-findignore` cannot be applied, the call ends and says which. Lines of other
ignore files that cannot be applied are counted in the answer. A line cannot be
applied if it is malformed, longer than 300 bytes, has more than 8 `*`, or comes
after 2,000 others. One exception: an ignore file that git tracks
but that you told git to leave off the disk (`skip-worktree`, sparse checkout) is
not read, and nothing says so.

The memory engine does not read these files: it takes every `*.memo.md` in its
folder.

## For agents (MCP)

`askur-find mcp` serves `find`, `open` and `map` as read-only tools on stdin/stdout.
No network port. It searches the work tree it is started in, or the directories
given with `--repo`. The tool descriptions are kept short, since a model reads them
in every session (under 2,000 bytes, held by a test).

```json
{ "mcpServers": { "askur-find": { "command": "askur-find", "args": ["mcp"] } } }
```

## Honest limits

- Outlines exist for Go, TypeScript/TSX, Python and Markdown headings. Other
  files are searched as text.
- There is no "who calls this" and no type analysis. Matching is by names and
  words. A hit marked `likely` or `not checked` is exactly that.
- "No match" means: none in the files searched. Files over 1 MiB, binaries,
  links, ignored files and files that look like secrets are not searched.
- **Secrets are not masked.** "Looks like a secret" means the file's name or a
  private-key block in it. A token or password in ordinary source is shown in
  results, also to a model ([SECURITY.md](SECURITY.md)).
- Submodules and nested repositories are not searched; the answer names them, and
  each can be searched with `--repo`.
- Every call checks the tree first and, for `find`, reads the files in scope, so
  it gets slower with the size of the tree. The first call parses everything and
  takes longest. There are no published timings.
- A question in words finds a place that holds at least two of its words.
  `testdata/quality` has a small set of questions with expected places, one of
  them missed for this reason; it guards the ranking, it does not measure it.
- It does not replace `rg` and `git`, and we publish no comparison with them: try
  it on your own code.
- With git filters (line-ending conversion, `core.autocrlf`, Git LFS and other
  clean/smudge filters), files can be marked as differing from the commit
  although `git status` is clean: askur-find compares the bytes on disk and never runs
  a filter. In a sparse checkout the files left out are not searched; the answer
  says how many.

## Memory engine

Notes as `*.memo.md` files with front matter
([schema](docs/memo-schema.md)), and optionally JSONL event logs
([format](docs/jsonl-ingest.md)). Search is by words alone, or also by meaning
with any OpenAI-compatible embedding server. Without one:

```sh
askur-find init notes
sed -i.bak -e 's/provider: "local"/provider: "none"/' \
  -e 's/default_mode: "semantic"/default_mode: "lexical"/' \
  -e '/api_key:/d' notes/.askur-find.config
cat > notes/release.memo.md <<'MEMO'
---
id: mem_release1
source_kind: user_note
created_at: 2026-01-15T10:00:00Z
scope: global
memory_type: rule
sensitivity: internal
status: active
---
# Releases

Tag a release only after the tests are green.
MEMO
askur-find ingest notes
askur-find retrieve notes --query "when to tag a release"
```

With a server, keep `provider` and set `base_url`, `model` and `dimensions` in
`.askur-find.config`, and the key in the variable `ASKUR_FIND_EMBED_KEY`. A server on
another machine gets the text of your notes, so it also has to be named outside the
folder: `export ASKUR_FIND_ALLOW_HOSTS=api.example.com`. That means https on port
443; write `host:8443` for another port, and `http://host:8000` to allow sending in
clear.

One process at a time may write to a folder. How well a query by meaning finds its
place depends on the embedding model; nothing here measures it.

As a library, import `github.com/vAudience/askur-find` and use `askurfind.Open`; code
search is under `code/`. The API may change before version 1.0. Why things are built
as they are: [docs/design.md](docs/design.md). All settings:
[configs/askurfind.config.example.yaml](configs/askurfind.config.example.yaml).

## Licence

[AGPL-3.0](LICENSE) (SPDX `AGPL-3.0-only`); copyright in [NOTICE](NOTICE). This
includes the library packages: a program that imports them is bound by the same
licence. What askur-find is built from is listed in [THIRD_PARTY.md](THIRD_PARTY.md).
