# Why it is built this way

Short reasons for the choices a reader of the code will ask about.

## Code search

### One index per repository, keyed by content

Parsed symbols are stored under the git blob name of the content, computed in Go
also for unsaved files. So the work trees of a repository share them and only
new content is parsed. The index is an SQLite database in the user's cache
directory (directory 0700, files 0600), never inside the searched tree, with many
readers and one writer under a file lock.

The text of files is not stored. Storing it would keep a second copy of whatever
the tree holds. The price: every query in words reads the files in scope. The
index does hold names, signatures, the first sentence of doc comments and, for
`--more`, one line per hit not yet shown, for 7 days at most.

### Nothing from the tree is run

Git is asked which files, which tree and which commit, with fsmonitor, hooks,
signature programs and every transport switched off. It never hashes or compares
file contents, so no filter of the repository runs. Its view of the work tree is
used only where it agrees with the directory that holds `.git`. Files are read
through `os.Root`; links are listed and not followed. Where there is a `.git` and
git does not answer, the call ends: without git, what it ignores is not known.

### No rule about files to keep out fails silently

Somebody who writes such a rule relies on it, so each way in which one can fail to
count is either an error or said in the answer.

- **Which files hold rules.** `.askur-findignore`, which is this tool's own, counts
  in every directory from the top of the file system down to the file, so also above
  the searched directory. `.ignore` counts from the top of the work tree, or from
  the searched directory without one. Both count when git ignores or does not know
  them. `.gitignore` and `.git/info/exclude` are git's business in a work tree, and
  are read by askur-find in a plain directory.
- **A rule file that is tracked but not on disk** (`skip-worktree`, sparse checkout)
  is the one exception: it is not read, and nothing says so yet.
- **A rule file that cannot be read ends the call**: no permission, a link, a pipe,
  more than 1 MiB. What is in it is unknown, so nothing can be said about what the
  answer should not show. A link is not followed because it may lead out of the tree.
- **A line that cannot be applied** ends the call when it is in
  `.askur-findignore`: the message names file and line, and who can read it can fix
  it. In the files other tools read too, it is left out, and the answer says how many
  were and names the first. Those files are often not the caller's own, and one odd
  line in them must not make a repository unsearchable.
- **When the time for matching rules is used up**, the call ends.

Patterns mean what they mean in git; a test asks git itself. One difference: `?` and
`[…]` stand for a character, not for a byte.

### What is kept out leaves the index

A file can be excluded after it was indexed. Then its rows are overwritten and not
only released (`secure_delete`, also in the full-text index), places and kept
answers that refer to it are deleted, and the log beside the database is emptied. An
index of another version is removed as a whole. This happens with the next call on
that directory; until then, and in a directory that is never searched again, the old
index stays. What the file system or the disk keeps of overwritten files is beyond
this.

### Output is cleaned in one place

Text from files can steer a terminal, or hide from a person what a model reads.
`internal/visible` removes control characters and everything without a shape of its
own. In JSON they are escaped instead, so that the value, for example a path, still
is the value. Hidden characters in file names are shown as escapes.

### Everything a call holds is bounded

A small tree can repeat itself without limit. So the number of definitions, of
places ranked and of lines kept has a limit, and the answer says when one is
reached. Ignore rules have a time limit; when it is reached the call fails,
because going on without the rules would search what they exclude.

### Parsers

Go is parsed with `go/parser`, Markdown with a few lines of our own, TypeScript,
TSX and Python with [bonsai](https://github.com/msuozzo/bonsai): tree-sitter
grammars translated to Go, so the program needs no cgo. A running parse cannot be
cancelled, only abandoned. So each parser has a memory ceiling and a deadline,
all parses of the process pass one gate by the size of their source, and files
over 1 MiB or with brackets nested over 1,000 deep are not parsed. A test holds
the whole program under 1.1 GB on trees built to be expensive.

### MCP over stdin and stdout only

No network port means no new way in. The roots are fixed at the start; a call can
choose among them and nothing else. The tool descriptions are read by the model in
every session, so a test holds them under 2,000 bytes. The protocol is written out
in `code/mcp` instead of taking an SDK, since three tools need four methods.
Cancellation messages are not acted on: a call ends by itself or after two minutes.

## Memory engine

### SQLite, and the files are the truth

One `index.db` per memory folder, in pure Go, no server. It is a cache: delete it
and `askur-find reconcile` builds it again from the files. So an index of another
version is not converted but dropped, and the next ingest fills it, which also means
embedding everything anew.

### The folder is not trusted with what is outside it

A folder of notes can come from somebody else, with its config. So the config can
read only environment variables made for this tool (`ASKUR_FIND_…`), none of them in
the address of the embedding server, and a server on another machine needs a yes
that is not in the folder (`ASKUR_FIND_ALLOW_HOSTS`). The yes covers scheme, host and
port, so the config cannot choose to send in clear or to another service. A host has one
spelling: what resolvers could read in two ways (letters beyond ASCII, escapes, a dot
at the end, IPv6 zones, short or hexadecimal numbers) is refused, and requests go to
the address built from what was checked. Redirects are not followed,
since they would go around that. Links and everything else that is not a regular file
are not read and are reported. The consent is asked by `Open`, which reads the
address from the folder; a program that builds its own client with `NewEmbedder`
answers for the address itself.

### Vectors in the same database, compared one by one

Filters, lists and full-text search need SQLite anyway. Vectors are BLOB columns
beside them, and cosine is computed in Go over the chunks that pass the filter.
That is exact and needs no second store; the cost grows with the number of
chunks. `VectorStore` is an interface, so a store with its own index can replace it.

### A memo is replaced as a whole

Full-text rows have no foreign keys, and a changed memo gets new chunk ids. So one
transaction deletes all rows of a memo and writes the new ones. No stale chunk
stays behind.

### The semantic score leads in hybrid mode

Cosine values of a good and a second-best hit lie close together. With a fusion by
ranks, a chunk that repeats the words of the query can overtake the one that
answers it. So matching words only break ties, and rank what has no vector.

### Event logs are append-only by hash

Events are a second kind of document in the same index, so every query mode works
for them. Ingest continues at a byte offset and first checks the hash of everything
before it. When that changed, the file is refused and not indexed anew: to index a
rewritten log quietly would hide the change. The rebuild is an explicit command.

The trust and taint flags are required on each line, and duplicate or differently
spelled keys are rejected, so a line cannot be read in two ways.

The format is version 1 of our own. A log that exists already may carry another
number in `schema`, and its lines cannot be changed, since logs are only appended to.
So the expected number is a setting (`events.schema`) and not a list of versions.
