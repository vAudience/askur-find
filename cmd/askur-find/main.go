// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	version "github.com/itsatony/go-version"
	askurfind "github.com/vAudience/askur-find"
)

// main initializes version info, sets up signal-cancellable context, then
// dispatches to the CLI (stdout carries command output,
// stderr carries logs/usage).
func main() {
	if err := version.Initialize(
		version.WithEmbedded(askurfind.VersionsYAML),
		version.WithGitInfo(),
		version.WithBuildInfo(),
	); err != nil {
		fmt.Fprintln(os.Stderr, "version init failed:", err)
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	os.Exit(runCLI(ctx, os.Args[1:]))
}
