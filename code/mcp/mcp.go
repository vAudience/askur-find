// SPDX-License-Identifier: AGPL-3.0-only

// Package mcp serves find, open and map to an agent as Model Context Protocol
// tools over a pair of streams (normally stdin and stdout). It opens no network
// port, searches only the roots it was started with, and answers with the same
// code and limits as the command line. The client is not trusted: whatever it
// sends gets an error, never a crash or a file outside the roots.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/vAudience/askur-find/internal/names"
	"github.com/vAudience/askur-find/internal/visible"
)

const (
	maxMessage  = 1 << 20
	callTimeout = 2 * time.Minute
	// MaxIDBytes bounds a request id, which is sent back as it came.
	MaxIDBytes = 200

	codeParse          = -32700
	codeInvalidRequest = -32600
	codeNoMethod       = -32601
	codeInvalidParams  = -32602
)

// protocols are the revisions of the protocol this server speaks, newest last.
var protocols = []string{"2024-11-05", "2025-03-26", "2025-06-18", "2025-11-25"}

type request struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

var errTooLong = errors.New("message too long")

// readMessage reads one line; a longer one than maxMessage is thrown away.
func readMessage(r *bufio.Reader) ([]byte, error) {
	var line []byte
	long := false
	for {
		part, err := r.ReadSlice('\n')
		if !long {
			line = append(line, part...)
			long = len(line) > maxMessage
		}
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF) && len(line) > 0:
		case err != nil:
			return nil, err
		}
		if long {
			return nil, errTooLong
		}
		return bytes.TrimSpace(line), nil
	}
}

// Serve answers messages from in, one after the other, until it ends.
func (s *Server) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	lines := bufio.NewReader(in)
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	for ctx.Err() == nil {
		msg, err := readMessage(lines)
		var reply *response
		switch {
		case errors.Is(err, errTooLong):
			reply = failure(nil, codeInvalidRequest, err.Error())
		case errors.Is(err, io.EOF):
			return nil
		case err != nil:
			return err
		case len(msg) == 0:
			continue
		default:
			reply = s.handle(ctx, msg)
		}
		if reply == nil {
			continue
		}
		if err := enc.Encode(reply); err != nil {
			return err
		}
	}
	return ctx.Err()
}

func failure(id json.RawMessage, code int, message string) *response {
	if id == nil {
		id = json.RawMessage("null")
	}
	return &response{JSONRPC: "2.0", ID: id, Error: &rpcError{code, message}}
}

// handle answers one message; nil for a notification.
func (s *Server) handle(ctx context.Context, msg []byte) *response {
	var req request
	if !json.Valid(msg) {
		return failure(nil, codeParse, "not JSON")
	}
	if err := json.Unmarshal(msg, &req); err != nil || req.JSONRPC != "2.0" {
		return failure(nil, codeInvalidRequest, "not a JSON-RPC 2.0 request")
	}
	// A string or a number; anything else is not echoed back.
	if req.ID != nil && (len(req.ID) > MaxIDBytes || bytes.ContainsAny(req.ID[:1], "{[tf")) {
		return failure(nil, codeInvalidRequest, "id must be a short string or number")
	}
	if req.ID == nil || req.Method == "" {
		return nil // a notification, or an answer to something never asked
	}
	var result any
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		version := protocols[len(protocols)-1]
		if slices.Contains(protocols, p.ProtocolVersion) {
			version = p.ProtocolVersion
		}
		result = map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": names.Tool, "version": s.version},
		}
	case "ping":
		result = map[string]any{}
	case "tools/list":
		result = map[string]any{"tools": s.tools()}
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			return failure(req.ID, codeInvalidParams, "params need name and arguments")
		}
		if !slices.Contains(toolNames, p.Name) {
			return failure(req.ID, codeInvalidParams, "no such tool")
		}
		text, err := s.call(ctx, p.Name, p.Arguments)
		if err != nil {
			text = visible.Text(err.Error())
		}
		result = map[string]any{
			"content": []any{map[string]any{"type": "text", "text": text}},
			"isError": err != nil,
		}
	default:
		return failure(req.ID, codeNoMethod, fmt.Sprintf("no method %.60q", req.Method))
	}
	return &response{JSONRPC: "2.0", ID: req.ID, Result: result}
}
