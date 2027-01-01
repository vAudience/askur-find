// SPDX-License-Identifier: AGPL-3.0-only

package askurfind

// How the files of a memory folder are opened. The folder may come from somebody
// else, for example with a git repository: a link in it could lead to any file of
// whoever runs the program, and a pipe would block. So links and everything that
// is not a regular file are refused.

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"syscall"
)

const (
	// Permissions of what the engine creates: notes are their owner's business.
	dirPerm  = 0o700
	filePerm = 0o600

	maxConfigBytes = 1 << 20
	noLimit        = math.MaxInt64 - 1
)

var (
	errIsLink     = errors.New("it is a link; the files of a memory folder are not followed through links")
	errNotRegular = errors.New("it is not a regular file")
)

// openRegular opens the regular file at path for reading.
func openRegular(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, syscall.ELOOP) {
		return nil, &fs.PathError{Op: "open", Path: path, Err: errIsLink}
	}
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = &fs.PathError{Op: "open", Path: path, Err: errNotRegular}
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

// readRegular reads the regular file at path, if it is no larger than limit.
func readRegular(path string, limit int64) ([]byte, error) {
	f, err := openRegular(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err == nil && int64(len(data)) > limit {
		err = &fs.PathError{Op: "read", Path: path, Err: fmt.Errorf("it is larger than %d bytes", limit)}
	}
	if err != nil {
		return nil, err
	}
	return data, nil
}

// notRegular says why the file of a directory entry is not read, or "".
func notRegular(d fs.DirEntry) string {
	switch {
	case d.Type()&fs.ModeSymlink != 0:
		return errIsLink.Error()
	case !d.Type().IsRegular():
		return errNotRegular.Error()
	}
	return ""
}

// ownFile makes sure that path, if it exists, is a regular file, and that only
// its owner can read it.
func ownFile(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		return &fs.PathError{Op: "open", Path: path, Err: errIsLink}
	case !info.Mode().IsRegular():
		return &fs.PathError{Op: "open", Path: path, Err: errNotRegular}
	case info.Mode().Perm()&^filePerm != 0:
		return os.Chmod(path, info.Mode().Perm()&filePerm)
	}
	return nil
}
