//go:build linux

package shared

import "syscall"

func mtimeNanos(info *syscall.Stat_t) int64 { return syscall.TimespecToNsec(info.Mtim) }
