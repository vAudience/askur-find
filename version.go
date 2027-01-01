// SPDX-License-Identifier: AGPL-3.0-only

// Package askurfind is the memory engine of askur-find. Memo files (*.memo.md,
// YAML front matter and Markdown body) are the source of truth; an SQLite index
// in pure Go (FTS5 with BM25, vectors as BLOBs) serves semantic, lexical, hybrid
// and list retrieval over them.
//
// Start with Collection: Open or OpenWithEmbedder, then Ingest or Reconcile,
// Retrieve, List, Validate and Close; InitFolder sets up a folder. One process at
// a time may write to a folder (see Collection).
//
// Code search is in the packages under code/.
package askurfind

import _ "embed"

// VersionsYAML is the embedded versions.yaml, the one place of the version. It
// is embedded here because go:embed cannot reach a parent directory.
//
//go:embed versions.yaml
var VersionsYAML []byte
