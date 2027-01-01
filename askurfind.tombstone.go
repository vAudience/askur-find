// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

// Deletion by tombstone. The memo files are the source of truth, so deleting a
// memo means writing a status into its front matter: no call removes a memo file
// or only its index row. Removing files for good is left to a person. The
// changed files are ingested again, so that the index follows.

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
)

// tombstoneTempPattern names the temp file used for the atomic
// write-then-rename rewrite (same directory as the memo, so rename never
// crosses filesystems).
const tombstoneTempPattern = ".askur-find-tombstone-*.tmp"

// TombstoneByMemoID rewrites the memo files with the given memo IDs to
// status: tombstoned (front-matter mutation, atomic per file) and re-ingests
// them so the index follows. Unknown IDs and already-tombstoned memos are
// no-ops, not errors (idempotent). Returns the number of files transitioned.
func (c *Collection) TombstoneByMemoID(ctx context.Context, memoIDs ...string) (int, error) {
	paths, err := c.store.memoPathsByMemoIDs(ctx, memoIDs)
	if err != nil {
		return 0, err
	}
	return c.tombstonePaths(ctx, paths)
}

// TombstoneBySourceID is TombstoneByMemoID by the source_id of the memos, for
// when the thing they came from is withdrawn.
func (c *Collection) TombstoneBySourceID(ctx context.Context, sourceIDs ...string) (int, error) {
	paths, err := c.store.memoPathsBySourceIDs(ctx, sourceIDs)
	if err != nil {
		return 0, err
	}
	return c.tombstonePaths(ctx, paths)
}

// RewriteMemoStatus rewrites the status in the front matter of one memo file,
// by path, without touching the index: for work on many files with one Reconcile
// at the end. Unknown keys, their order and comments survive; the write is atomic
// (temporary file and rename). Returns false when the file already has the
// status. The index does not follow until the caller runs Reconcile.
func RewriteMemoStatus(path string, status MemoStatus) (bool, error) {
	return rewriteMemoStatus(path, status)
}

func (c *Collection) tombstonePaths(ctx context.Context, paths []string) (int, error) {
	count := 0
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return count, wrapTombstoneError(err, path)
		}
		// The path is from the index, which may have come with the folder.
		if _, _, err := canonicalEventRel(c.folder, path); err != nil || !strings.HasSuffix(path, memoFileSuffix) {
			return count, wrapTombstoneError(errFileOutsideCollection, path)
		}
		changed, err := rewriteMemoStatus(path, MemoStatusTombstoned)
		if err != nil {
			return count, err
		}
		if changed {
			count++
		}
	}
	if count > 0 {
		// Re-ingest so the index follows the files. Full-folder sync is the
		// simplest correct path: the mtime+hash diff skips everything untouched.
		if _, err := c.Ingest(ctx); err != nil {
			return count, err
		}
	}
	return count, nil
}

// rewriteMemoStatus changes the status in one memo file, keeps the body as it
// is, and writes atomically. Returns false when the file already has the status.
func rewriteMemoStatus(path string, status MemoStatus) (bool, error) {
	raw, err := readRegular(path, noLimit)
	if err != nil {
		return false, wrapMemoUnreadableError(err, path)
	}
	fmBytes, body, ok := splitFrontmatter(raw)
	if !ok {
		return false, newMemoMalformedError(path, frontmatterFence, "missing or unterminated YAML front-matter block")
	}
	// The edit works on the yaml.Node tree and not on MemoFrontmatter: going
	// through the struct would drop every key the schema does not know.
	var doc yaml.Node
	if err := yaml.Unmarshal(fmBytes, &doc); err != nil {
		return false, wrapTombstoneError(err, path)
	}
	changed, err := setMappingValue(&doc, frontmatterStatusKey, string(status))
	if err != nil {
		return false, wrapTombstoneError(err, path)
	}
	if !changed {
		return false, nil
	}
	out, err := yaml.Marshal(&doc)
	if err != nil {
		return false, wrapTombstoneError(err, path)
	}
	content := frontmatterFence + "\n" + string(out) + frontmatterFence + "\n" + body
	if err := writeFileAtomic(path, []byte(content)); err != nil {
		return false, err
	}
	return true, nil
}

// writeFileAtomic writes via a temp file in the same directory + rename, so a
// crash mid-write can never leave a half-written memo (the parser would report
// it malformed forever after).
//
// The new file has the permissions of the old one: a note only its owner could
// read must not become readable by changing its status.
func writeFileAtomic(path string, content []byte) error {
	info, err := os.Lstat(path)
	if err != nil {
		return wrapTombstoneError(err, path)
	}
	mode := info.Mode().Perm()
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, tombstoneTempPattern)
	if err != nil {
		return wrapTombstoneError(err, path)
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(content); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return wrapTombstoneError(err, path)
	}
	// Sync before the rename: a rename orders what is visible, not what is on
	// the disk. Without it a power loss can leave a truncated memo under the
	// new name.
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return wrapTombstoneError(err, path)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return wrapTombstoneError(err, path)
	}
	if err := os.Chmod(tmpName, mode); err != nil {
		_ = os.Remove(tmpName)
		return wrapTombstoneError(err, path)
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return wrapTombstoneError(err, path)
	}
	// Best-effort directory fsync so the rename itself is durable; a failure
	// here does not undo an otherwise-complete write.
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// frontmatterStatusKey is the YAML key the tombstone rewrite mutates.
const frontmatterStatusKey = "status"

// setMappingValue sets key to value in the document's top-level mapping.
// Returns changed=false when the value already equals the target. A missing
// key is appended (a memo without status would not have parsed as valid, but
// the rewrite must still terminate deterministically on such input).
func setMappingValue(doc *yaml.Node, key, value string) (bool, error) {
	if doc.Kind != yaml.DocumentNode || len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return false, newMemoMalformedError(frontmatterStatusKey, frontmatterStatusKey, "front-matter is not a YAML mapping")
	}
	m := doc.Content[0]
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			if m.Content[i+1].Value == value {
				return false, nil
			}
			m.Content[i+1].Value = value
			m.Content[i+1].Tag = yamlStrTag
			m.Content[i+1].Style = 0
			return true, nil
		}
	}
	m.Content = append(m.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: yamlStrTag, Value: key},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: yamlStrTag, Value: value},
	)
	return true, nil
}

// yamlStrTag is the canonical YAML string tag for rewritten scalar values.
const yamlStrTag = "!!str"
