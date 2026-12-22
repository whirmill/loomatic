package lane

import (
	"os"
	"runtime"
	"strconv"
	"strings"
)

// nativeArch is this machine's architecture.
func nativeArch() string { return runtime.GOARCH }

// memoryHealth is MemAvailable / MemTotal in percent from /proc/meminfo (nil when unknown) and no pressure level.
func memoryHealth() (pressure *int, availablePct *float64) {
	data, err := os.ReadFile("/proc/meminfo")
	if err != nil {
		return nil, nil
	}
	fields := map[string]float64{}
	for _, line := range strings.Split(string(data), "\n") {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		parts := strings.Fields(value)
		if len(parts) == 0 {
			continue
		}
		if number, err := strconv.ParseFloat(parts[0], 64); err == nil {
			fields[key] = number
		}
	}
	total, ok := fields["MemTotal"]
	available, known := fields["MemAvailable"]
	if !ok || !known || total <= 0 {
		return nil, nil
	}
	pct := available / total * 100
	return nil, &pct
}
