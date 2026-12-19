package provider

import (
	"os"
	"syscall"
)

func waitStatus(state *os.ProcessState) (syscall.WaitStatus, bool) {
	status, ok := state.Sys().(syscall.WaitStatus)
	return status, ok
}
