// SPDX-License-Identifier: AGPL-3.0-only

// Package repo reads a directory or git work tree for code search without ever
// running anything from it. git is only asked plumbing questions (which files,
// which tree, which commit) with every configuration hook that could start a
// program switched off; file contents are read and hashed in Go, so git never
// runs a clean filter or textconv.
package repo

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/vAudience/askur-find/internal/visible"
)

const (
	gitBinary       = "git"
	gitEnvPrefix    = "GIT_"
	gitEnvConfig    = "GIT_CONFIG_"
	gitMaxErrDetail = 400
	// A tree can be built to list millions of paths from a few kilobytes, and
	// a pipe or file named like an ignore file can make git wait for ever.
	gitMaxOutput = 64 << 20
	gitDeadline  = 20 * time.Second
	gitWaitDelay = time.Second
)

var errGitTooLarge = errors.New("output too large for one repository")

type bounded struct {
	buf  bytes.Buffer
	over bool
}

func (b *bounded) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > gitMaxOutput {
		b.over = true
		return 0, errGitTooLarge
	}
	return b.buf.Write(p)
}

// hardening is prepended to every git call. A repository's own config may name
// programs (fsmonitor, hooks, signature checkers, transports); none may start.
var hardening = []string{
	"--no-optional-locks",
	"-c", "core.fsmonitor=false",
	"-c", "core.hooksPath=/dev/null",
	"-c", "core.quotePath=false",
	"-c", "log.showSignature=false",
	"-c", "protocol.allow=never",
}

// git runs one read-only git command in dir.
func git(ctx context.Context, dir string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, gitDeadline)
	defer cancel()
	cmd := exec.CommandContext(ctx, gitBinary, append(append([]string{}, hardening...), args...)...)
	cmd.Dir = dir
	for _, kv := range os.Environ() {
		// GIT_CONFIG_… is the caller's own configuration, which may name an
		// ignore file. What starts a program is switched off all the same.
		if !strings.HasPrefix(kv, gitEnvPrefix) || strings.HasPrefix(kv, gitEnvConfig) {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	// An empty protocol allow-list beats any per-protocol setting of the
	// repository, so a partial clone cannot fetch (and start a transport).
	cmd.Env = append(cmd.Env, "GIT_ALLOW_PROTOCOL=none", "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1",
		"LC_ALL=C") // what it says is looked at below
	var out bounded
	var errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	cmd.WaitDelay = gitWaitDelay
	if err := cmd.Run(); err != nil {
		if out.over {
			return nil, errors.New("git " + args[0] + ": " + errGitTooLarge.Error())
		}
		if ctx.Err() != nil {
			return nil, errors.New("git " + args[0] + ": no answer in time (is there a pipe in the tree?)")
		}
		// git may quote the repository's own settings.
		detail := strings.TrimSpace(visible.Words(errOut.String()))
		if detail == "" {
			detail = visible.Words(err.Error()) // git itself did not start
		}
		if len(detail) > gitMaxErrDetail {
			detail = detail[:gitMaxErrDetail]
		}
		return nil, errors.New("git " + args[0] + ": " + detail)
	}
	// git goes on without an ignore file it cannot read, and only warns.
	for line := range strings.Lines(errOut.String()) {
		if strings.Contains(line, "unable to access") || strings.Contains(line, "pattern file") {
			return nil, errors.New("git cannot read a file with its rules: " + strings.TrimSpace(visible.Line(line)) + fixRules)
		}
	}
	return out.buf.Bytes(), nil
}

func gitLine(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := git(ctx, dir, args...)
	return strings.TrimSpace(string(out)), err
}

// nulFields splits NUL-terminated git output.
func nulFields(out []byte) []string {
	s := strings.TrimSuffix(string(out), "\x00")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\x00")
}
