package heavy

import (
	"os"
	"strconv"
	"strings"
)

// loadAverage is os.getloadavg(): the first three fields of /proc/loadavg.
func loadAverage() [3]float64 {
	var out [3]float64
	data, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return out
	}
	fields := strings.Fields(string(data))
	for index := 0; index < 3 && index < len(fields); index++ {
		out[index], _ = strconv.ParseFloat(fields[index], 64)
	}
	return out
}
