//go:build darwin || freebsd || netbsd || openbsd || dragonfly

package shared

import "syscall"

func mtimeNanos(info *syscall.Stat_t) int64 { return syscall.TimespecToNsec(info.Mtimespec) }
