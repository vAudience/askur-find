// SPDX-License-Identifier: AGPL-3.0-only

//go:build linux || openbsd || dragonfly

// The constraint must be written out: Go reads a "_linux" file name ending only
// before the first dot of a name, so here it says nothing.

package repo

import "syscall"

func ctimeNs(s *syscall.Stat_t) int64 { return s.Ctim.Nano() }
