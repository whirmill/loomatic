package heavy

import (
	"encoding/binary"

	"golang.org/x/sys/unix"
)

// loadAverage is os.getloadavg(): struct loadavg { fixpt_t ldavg[3]; long fscale; } from sysctl vm.loadavg.
func loadAverage() [3]float64 {
	raw, err := unix.SysctlRaw("vm.loadavg")
	if err != nil || len(raw) < 24 {
		return [3]float64{}
	}
	scale := float64(binary.LittleEndian.Uint64(raw[16:24]))
	if scale == 0 {
		return [3]float64{}
	}
	var out [3]float64
	for index := range out {
		out[index] = float64(binary.LittleEndian.Uint32(raw[index*4:])) / scale
	}
	return out
}
