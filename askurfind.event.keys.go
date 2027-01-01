// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
)

// Exact-key check for event lines (runs BEFORE decoding, in every mode).
//
// encoding/json matches object keys case-insensitively (with Unicode simple
// folding: "Trust_Tier", "truſt_tier" both land on trust_tier) and lets the
// LAST of duplicate keys win. Another parser of the same line can therefore
// read different provenance than askur-find does — e.g. {"trust_tier":"owner", …,
// "Trust_Tier":"hostile"} or a doubled taint.untrusted_in. Because tier and
// taint gate what a consumer trusts, askur-find rejects any line that
//
//   - repeats a key in any object, at any depth (also inside unknown fields
//     and arrays), or
//   - carries a key that case-folds onto a schema field without being its
//     exact spelling.
//
// Keys that match no schema field at all stay governed by
// validation.on_unknown_field (encoding/json ignores them; they cannot alias
// a field).

// eventKeySchema describes the known keys of one JSON object in the schema:
// each key maps to the schema of its value (nil = a scalar, a string array,
// or something askur-find does not model).
type eventKeySchema map[string]*eventKeyNode

type eventKeyNode struct {
	object eventKeySchema // value is an object with these keys
}

var eventLineKeys = eventKeySchema{
	"schema": nil, "id": nil, "ts": nil, "kind": nil, "role": nil, "source": nil,
	"sender_ref": nil, "trust_tier": nil, "thread_id": nil, "parent_id": nil,
	"session_id": nil, "because": nil,
	"taint":   {object: eventKeySchema{"untrusted_in": nil, "sensitive_in": nil, "origin": nil}},
	"content": {object: eventKeySchema{"text": nil, "attachments": nil}},
	"meta":    {object: eventKeySchema{"supersedes": nil}},
}

const (
	evDetailDuplicateKey = "duplicate key"
	evDetailKeyCase      = "key is not the exact spelling of schema field %q"
	evDetailTooDeep      = "nesting deeper than %d levels"
	keyPathSep           = "."
	keyPathItems         = "[]"
	keyPathRoot          = "(root)"

	// maxEventJSONDepth caps object/array nesting. The format itself needs 2
	// levels; anything near the cap is not an event. The cap bounds the walk's stack and keeps a deeply nested line
	// (a poison pill that could otherwise exhaust memory before it is
	// recorded) a cheap, reported issue.
	maxEventJSONDepth = 32
)

// keyViolation names the offending key path and why.
type keyViolation struct {
	path   string
	detail string
}

// keyWalker walks one line. The current key path is a STACK of segments,
// joined only when a violation is reported — memory stays O(depth), and
// depth is capped.
type keyWalker struct {
	dec   *json.Decoder
	stack []string
}

func (w *keyWalker) violation(detail string) *keyViolation {
	path := strings.Join(w.stack, keyPathSep)
	path = strings.ReplaceAll(path, keyPathSep+keyPathItems, keyPathItems)
	if path == "" {
		path = keyPathRoot
	}
	return &keyViolation{path: path, detail: detail}
}

// checkEventKeys walks the whole line token by token. A syntax error is not
// reported here (nil): the decoder that runs next reports it precisely.
func checkEventKeys(line []byte) *keyViolation {
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	w := &keyWalker{dec: dec, stack: make([]string, 0, maxEventJSONDepth)}
	v, err := w.value(0, eventLineKeys)
	if err != nil {
		return nil
	}
	return v
}

// value consumes one value at nesting depth. obj is the schema when the value is
// an object (nil = unmodelled: duplicates are still checked, case is not).
func (w *keyWalker) value(depth int, obj eventKeySchema) (*keyViolation, error) {
	tok, err := w.dec.Token()
	if err != nil {
		return nil, err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil, nil // scalar
	}
	if depth >= maxEventJSONDepth {
		return w.violation(strings.Replace(evDetailTooDeep, "%d", strconv.Itoa(maxEventJSONDepth), 1)), nil
	}
	switch delim {
	case '{':
		return w.object(depth+1, obj)
	case '[':
		w.stack = append(w.stack, keyPathItems)
		for w.dec.More() {
			if v, err := w.value(depth+1, nil); v != nil || err != nil {
				return v, err
			}
		}
		w.stack = w.stack[:len(w.stack)-1]
		_, err = w.dec.Token() // ']'
		return nil, err
	}
	return nil, nil
}

func (w *keyWalker) object(depth int, schema eventKeySchema) (*keyViolation, error) {
	seen := map[string]bool{}
	for w.dec.More() {
		tok, err := w.dec.Token()
		if err != nil {
			return nil, err
		}
		key, _ := tok.(string)
		w.stack = append(w.stack, key)
		if seen[key] {
			return w.violation(evDetailDuplicateKey), nil
		}
		seen[key] = true
		var child *eventKeyNode
		if schema != nil {
			if node, known := schema[key]; known {
				child = node
			} else if canonical := foldedSchemaKey(schema, key); canonical != "" {
				return w.violation(strings.Replace(evDetailKeyCase, "%q", `"`+canonical+`"`, 1)), nil
			}
		}
		var obj eventKeySchema
		if child != nil {
			obj = child.object
		}
		if v, err := w.value(depth, obj); v != nil || err != nil {
			return v, err
		}
		w.stack = w.stack[:len(w.stack)-1]
	}
	_, err := w.dec.Token() // '}'
	return nil, err
}

// foldedSchemaKey returns the schema key that key case-folds onto ("" when
// none) — the alias encoding/json would silently accept.
func foldedSchemaKey(schema eventKeySchema, key string) string {
	for k := range schema {
		if strings.EqualFold(k, key) {
			return k
		}
	}
	return ""
}
