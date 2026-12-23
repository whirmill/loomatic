package lane

import (
	"runtime"

	"golang.org/x/sys/unix"
)

// nativeArch is this machine's architecture: an amd64 lane binary under Rosetta still names arm64.
func nativeArch() string {
	if translated, err := unix.SysctlUint32("sysctl.proc_translated"); err == nil && translated == 1 {
		return "arm64"
	}
	return runtime.GOARCH
}

// memoryHealth is macOS's memory pressure level (kern.memorystatus_vm_pressure_level; nil when unknown) and no
// available percentage (macOS keeps memory in use and compresses it: the pressure level is its distress signal).
func memoryHealth() (pressure *int, availablePct *float64) {
	level, err := unix.SysctlUint32("kern.memorystatus_vm_pressure_level")
	if err != nil {
		return nil, nil
	}
	value := int(level)
	return &value, nil
}
