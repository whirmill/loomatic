package placement

// Where a start goes (#407): the architecture a start asks for, the brake on a machine in distress and the weighted
// order of the machines. Pure: the lane measures, counts and probes; this decides.

import (
	"fmt"
	"slices"
	"strings"
)

// NormalizeArch is an architecture as `--arch`, `uname -m` or Go name it: amd64 or arm64; false for another.
func NormalizeArch(text string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "amd64", "x86_64", "x86-64", "x64":
		return "amd64", true
	case "arm64", "aarch64":
		return "arm64", true
	}
	return "", false
}

// Health is what a machine says of itself: its architecture, cores, 1-minute load and memory (macOS: the kernel's
// memory pressure level; Linux: MemAvailable / MemTotal). An unknown signal is never distress.
type Health struct {
	OS              string   `json:"os"`
	Arch            string   `json:"arch"`
	Cores           int      `json:"cores"`
	Load1           float64  `json:"load1"`
	MemAvailablePct *float64 `json:"mem_available_pct"` // Linux; nil elsewhere or unknown
	MemoryPressure  *int     `json:"memory_pressure"`   // macOS kern.memorystatus_vm_pressure_level; nil elsewhere
}

// PressureWarning is macOS's memory pressure level "warning" (1 normal, 2 warning, 4 critical).
const PressureWarning = 2

// Distress is why the brake skips a machine of this health ("" for none): memory pressure at warning or above, less
// memory available than the brake's minimum, or more load per core than its maximum.
func (b Brake) Distress(health Health) string {
	var why []string
	if health.MemoryPressure != nil && *health.MemoryPressure >= PressureWarning {
		level := "warning"
		if *health.MemoryPressure >= 4 {
			level = "critical"
		}
		why = append(why, fmt.Sprintf("memory pressure %s", level))
	}
	if health.MemAvailablePct != nil && *health.MemAvailablePct < b.MinMemAvailablePct {
		why = append(why, fmt.Sprintf("memory available %.0f%% < %s%%", *health.MemAvailablePct,
			trimFloat(b.MinMemAvailablePct)))
	}
	if health.Cores > 0 {
		if perCore := health.Load1 / float64(health.Cores); perCore > b.MaxLoadPerCore {
			why = append(why, fmt.Sprintf("load %.2f per core > %s", perCore, trimFloat(b.MaxLoadPerCore)))
		}
	}
	return strings.Join(why, ", ")
}

func trimFloat(number float64) string {
	return strings.TrimSuffix(strings.TrimRight(fmt.Sprintf("%.2f", number), "0"), ".")
}

// Order is the machines a start tries, first to last: the lowest open lanes / weight first (open: each machine's
// lanes counted here, starts in flight included); a tie goes to this machine, then to configuration order. arch ("" for
// any) keeps only the machines of that architecture; archOf is a machine's architecture when the table gives none
// ("" when unknown: kept, its probe decides).
func (c *Config) Order(open map[string]int, arch string, archOf func(label string) string) []Machine {
	type ranked struct {
		machine  Machine
		position int
	}
	var candidates []ranked
	for position, machine := range c.Machines {
		if arch != "" {
			known := machine.Arch
			if known == "" && archOf != nil {
				known = archOf(machine.Label)
			}
			if known != "" && known != arch {
				continue
			}
		}
		candidates = append(candidates, ranked{machine, position})
	}
	score := func(machine Machine) float64 { return float64(open[machine.Label]) / machine.Weight }
	slices.SortStableFunc(candidates, func(a, b ranked) int {
		left, right := score(a.machine), score(b.machine)
		switch {
		case left < right:
			return -1
		case left > right:
			return 1
		case a.machine.Label == Local:
			return -1
		case b.machine.Label == Local:
			return 1
		}
		return a.position - b.position
	})
	order := make([]Machine, len(candidates))
	for index, item := range candidates {
		order[index] = item.machine
	}
	return order
}
