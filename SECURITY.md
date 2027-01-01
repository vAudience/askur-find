# Security

## Reporting

Please report a vulnerability privately, through
[GitHub's private vulnerability reporting](https://github.com/vAudience/askur-find/security/advisories/new)
("Report a vulnerability" on the repository's Security tab). Do not open a public issue for it. There is no
promised response time. Only the newest version is fixed.

## What askur-find is built to withstand

`askur-find find`, `open`, `map` and `mcp` are meant to be safe on a repository you did
not write:

- Nothing from the searched tree is run. git is asked only which files, which
  tree and which commit, with hooks, fsmonitor, signature programs and every
  transport switched off.
- Of files outside the root only ignore rules are read: `.askur-findignore` in the
  directories above it, and `.ignore` up to the top of the work tree. Links are
  listed, not followed.
- Suggested follow-up commands contain names of files, directories and definitions
  only if they are plain: letters, digits and a few signs that mean nothing to a shell.
- The index lives in your cache directory (directory 0700, files 0600).
- Control characters and invisible ones are removed from what is shown, or escaped
  in JSON and in file names.

## What it does not promise

- **Text from the tree is shown to whoever asked, including a model.** A file can
  contain instructions aimed at an agent. askur-find cannot judge meaning.
- **Tokens in ordinary files are not hidden.** Secret files are recognised by
  their name and by a private-key block in the content, and are then not shown.
  An API key, password or token written in a source file, note or log is shown
  like any other line, to you and to the model that asked. Nothing is masked:
  answers give lines as they are in the file. Keep secrets out of the tree, or
  put the files under a `.askur-findignore` rule.
- **A hostile tree can cost time.** Memory is bounded for the whole process
  (a test on trees built to be expensive holds it under 1.1 GB), but files built to be
  slow to parse can keep a first index busy for minutes.
- The index holds names, signatures and first doc-comment sentences from your
  files. What you exclude is overwritten there with the next call on the same
  directory. Delete the cache directory to remove everything.
- **A `.git` file can point to another repository of yours.** Answers then show that
  repository's commit id; names and contents of its files are not shown.

## The memory engine

`init`, `ingest`, `retrieve` and the other commands on a memory folder trust that
folder more than code search trusts a tree. Look at the `.askur-find.config` of a
folder you did not make. What holds all the same:

- The config can use environment variables that begin with `ASKUR_FIND_` and no
  others, and none in `base_url`. Put nothing under such a name that the embedding
  server must not see.
- Text of memos, events and queries is sent to the server in `base_url`. If that is
  not this machine, you have to name it in `ASKUR_FIND_ALLOW_HOSTS`, outside the
  folder: `host` means https on port 443, `host:port` https on that port, and only
  `http://host:port` allows sending in clear. Redirects are not followed. On this machine, any port the config names is
  used.
- Memos, event logs and the config are not read through links. A memo or log that is
  a link is reported. Linked directories are not entered.
- `index.db` holds the full text of all memos and events. It is readable by you only
  (0600), whatever the permissions of the notes are. An `index.db` that came with a
  folder is used as it is: delete it and run `askur-find ingest`.
- Text of a memo you deleted can remain in the free space of `index.db`. To be rid of
  it, delete `index.db` and ingest again.
- `.askur-findignore` does not count here: every `*.memo.md` in the folder is read.
