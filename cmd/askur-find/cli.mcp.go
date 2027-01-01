// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"

	version "github.com/itsatony/go-version"

	"github.com/vAudience/askur-find/code/mcp"
)

const cmdMCP = "mcp"

type dirList []string

func (d *dirList) String() string     { return fmt.Sprint(*d) }
func (d *dirList) Set(v string) error { *d = append(*d, v); return nil }

// runMCP serves find, open and map over stdin and stdout until stdin ends.
func runMCP(ctx context.Context, args []string) int {
	var dirs dirList
	fs := flag.NewFlagSet(cmdMCP, flag.ContinueOnError)
	fs.Var(&dirs, "repo", "directory to search; repeat for several (default: the work tree around the current directory)")
	if err := fs.Parse(args); err != nil || fs.NArg() > 0 {
		return exitUsage
	}
	tuneMemory()
	srv, err := mcp.New(ctx, version.MustGet().Project.Version, dirs)
	if err != nil {
		return fail(cmdMCP, false, err)
	}
	// Reading stdin does not watch the context: end with it all the same.
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, os.Stdin, os.Stdout) }()
	select {
	case err = <-done:
	case <-ctx.Done():
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		return fail(cmdMCP, false, err)
	}
	return exitOK
}
