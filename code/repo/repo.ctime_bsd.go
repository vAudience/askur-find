// SPDX-License-Identifier: AGPL-3.0-only

//go:build darwin || freebsd || netbsd

package repo

import "syscall"

func ctimeNs(s *syscall.Stat_t) int64 { return s.Ctimespec.Nano() }
