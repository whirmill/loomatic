// Package placement parses the [placement] table of this machine's loomux config (${XDG_CONFIG_HOME:-~/.config}/
// loomux/config.toml): which machines `lane start` spreads lanes over and their weights (#407). It is per machine and
// never in routing.toml, which travels between machines. Shared by `lane` and the installer's overlay check, so one
// rule refuses a table both would reject. No table means policy "off": starts behave as without placement.
//
//	[placement]
//	policy = "balanced"            # or "off"
//	[placement.machines.local]     # the reserved name: this machine
//	weight = 1
//	arch = "arm64"
//	[placement.machines.<label>]   # a saved machine (loomux hosts)
//	weight = 2
//	arch = "amd64"
//	[placement.brake]              # optional; these are the defaults
//	min_mem_available_pct = 15
//	max_load_per_core = 1.5
//
// An unknown key, policy or arch, a weight that is not a positive number, two labels that differ only in case, or a
// balanced policy without this machine's entry is refused.
package placement

import (
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

const (
	PolicyOff      = "off"
	PolicyBalanced = "balanced"
	// Local is the reserved machine name: this machine.
	Local = "local"
	// DefaultMinMemAvailablePct and DefaultMaxLoadPerCore are the brake's defaults.
	DefaultMinMemAvailablePct = 15.0
	DefaultMaxLoadPerCore     = 1.5
)

var (
	Policies = []string{PolicyOff, PolicyBalanced}
	Arches   = []string{"amd64", "arm64"}
)

// Machine is one machine placement may use.
type Machine struct {
	Label  string  // "local" for this machine, else a label of `loomux hosts`
	Weight float64 // > 0
	Arch   string  // amd64, arm64 or "" (not given)
}

// Brake skips a machine in memory or CPU distress.
type Brake struct {
	MinMemAvailablePct float64 // Linux: MemAvailable / MemTotal below this, in percent
	MaxLoadPerCore     float64 // the 1-minute load per core above this
}

// Config is the [placement] table.
type Config struct {
	Policy   string
	Machines []Machine // in configuration order
	Brake    Brake
}

// Enabled is whether starts are placed at all.
func (c *Config) Enabled() bool { return c != nil && c.Policy == PolicyBalanced }

// Machine is the machine labeled label (case-insensitive, as `loomux hosts` labels are matched); nil for none.
func (c *Config) Machine(label string) *Machine {
	for index := range c.Machines {
		if strings.EqualFold(c.Machines[index].Label, label) {
			return &c.Machines[index]
		}
	}
	return nil
}

// Off is the configuration without a [placement] table.
func Off() *Config {
	return &Config{Policy: PolicyOff, Brake: Brake{DefaultMinMemAvailablePct, DefaultMaxLoadPerCore}}
}

// Error is a refused table: the key it names and why.
type Error struct {
	Key, Reason string
}

func (e *Error) Error() string { return e.Key + ": " + e.Reason }

func refused(key, format string, args ...any) error {
	return &Error{key, fmt.Sprintf(format, args...)}
}

// Parse is the [placement] table of a loomux config's text; Off() without one. Other top-level keys are not its
// business (backend is the dispatcher's).
func Parse(text string) (*Config, error) {
	var raw map[string]any
	meta, err := toml.Decode(text, &raw)
	if err != nil {
		return nil, refused("config", "not valid TOML (%v)", err)
	}
	value, ok := raw["placement"]
	if !ok {
		return Off(), nil
	}
	table, ok := value.(map[string]any)
	if !ok {
		return nil, refused("placement", "must be a table")
	}
	config := Off()
	config.Policy = ""
	for _, key := range sortedKeys(table) {
		switch key {
		case "policy", "machines", "brake":
		default:
			return nil, refused("placement."+key, "unknown key (placement takes policy, machines and brake)")
		}
	}
	policy, ok := table["policy"].(string)
	if !ok || !slices.Contains(Policies, policy) {
		if _, given := table["policy"]; !given {
			return nil, refused("placement.policy", "missing: policy = %q or %q", PolicyBalanced, PolicyOff)
		}
		return nil, refused("placement.policy", "%s is not one of %s", show(table["policy"]),
			strings.Join(Policies, ", "))
	}
	config.Policy = policy
	if value, given := table["machines"]; given {
		machines, ok := value.(map[string]any)
		if !ok {
			return nil, refused("placement.machines", "must be a table of [placement.machines.<label>] tables")
		}
		for _, label := range labelOrder(meta, machines) {
			machine, err := parseMachine(label, machines[label])
			if err != nil {
				return nil, err
			}
			if label != Local && strings.EqualFold(label, Local) {
				return nil, refused("placement.machines."+label, "the reserved name of this machine is spelled %q",
					Local)
			}
			if other := config.Machine(label); other != nil {
				return nil, refused("placement.machines."+label, "the same machine as %s (labels match without "+
					"regard to case)", other.Label)
			}
			config.Machines = append(config.Machines, machine)
		}
	}
	if value, given := table["brake"]; given {
		brake, ok := value.(map[string]any)
		if !ok {
			return nil, refused("placement.brake", "must be a table")
		}
		for _, key := range sortedKeys(brake) {
			if key != "min_mem_available_pct" && key != "max_load_per_core" { // named before its value is read
				return nil, refused("placement.brake."+key, "unknown key (brake takes min_mem_available_pct and "+
					"max_load_per_core)")
			}
			number, err := positive("placement.brake."+key, brake[key])
			if err != nil {
				return nil, err
			}
			if key == "max_load_per_core" {
				config.Brake.MaxLoadPerCore = number
				continue
			}
			if number >= 100 {
				return nil, refused("placement.brake."+key, "%s is not a percentage below 100", show(brake[key]))
			}
			config.Brake.MinMemAvailablePct = number
		}
	}
	if config.Policy == PolicyBalanced && config.Machine(Local) == nil {
		return nil, refused("placement.machines.local", "missing: a balanced policy needs this machine's weight "+
			"([placement.machines.local] weight = N)")
	}
	return config, nil
}

// Load is Parse of the file at path; Off() when it does not exist. An error names the file.
func Load(path string) (*Config, error) {
	text, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Off(), nil
	}
	if err != nil {
		return nil, fmt.Errorf("cannot read %s: %w", path, err)
	}
	config, err := Parse(string(text))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return config, nil
}

// SavedConflict refuses a saved machine labeled like the reserved name (it would be this machine and that one at
// once): labels are `loomux hosts`' labels.
func SavedConflict(labels []string) error {
	for _, label := range labels {
		if strings.EqualFold(label, Local) {
			return refused("placement.machines.local", "a saved machine is labeled %q too, the reserved name of this "+
				"machine: relabel that saved machine", label)
		}
	}
	return nil
}

func parseMachine(label string, value any) (Machine, error) {
	key := "placement.machines." + label
	table, ok := value.(map[string]any)
	if !ok {
		return Machine{}, refused(key, "must be a table")
	}
	if strings.TrimSpace(label) == "" {
		return Machine{}, refused(key, "an empty label")
	}
	machine := Machine{Label: label}
	for _, field := range sortedKeys(table) {
		switch field {
		case "weight":
			number, err := positive(key+".weight", table[field])
			if err != nil {
				return Machine{}, err
			}
			machine.Weight = number
		case "arch":
			arch, ok := table[field].(string)
			if !ok || !slices.Contains(Arches, arch) {
				return Machine{}, refused(key+".arch", "%s is not one of %s", show(table[field]),
					strings.Join(Arches, ", "))
			}
			machine.Arch = arch
		default:
			return Machine{}, refused(key+"."+field, "unknown key (a machine takes weight and arch)")
		}
	}
	if machine.Weight == 0 {
		return Machine{}, refused(key+".weight", "missing: weights are set by hand (a positive number)")
	}
	return machine, nil
}

// positive is a TOML number above zero (an integer or a finite float; never a bool or a string).
func positive(key string, value any) (float64, error) {
	var number float64
	switch typed := value.(type) {
	case int64:
		number = float64(typed)
	case float64:
		number = typed
	default:
		return 0, refused(key, "%s is not a number", show(value))
	}
	if math.IsNaN(number) || math.IsInf(number, 0) || number <= 0 {
		return 0, refused(key, "%s is not a positive number", show(value))
	}
	return number, nil
}

// labelOrder is the machines' labels in configuration order (the decoder's key order), every label once.
func labelOrder(meta toml.MetaData, machines map[string]any) []string {
	var order []string
	for _, key := range meta.Keys() {
		if len(key) >= 3 && key[0] == "placement" && key[1] == "machines" {
			if _, ok := machines[key[2]]; ok && !slices.Contains(order, key[2]) {
				order = append(order, key[2])
			}
		}
	}
	for _, label := range sortedKeys(machines) { // not reached by Keys (an inline table): after, sorted
		if !slices.Contains(order, label) {
			order = append(order, label)
		}
	}
	return order
}

func sortedKeys(table map[string]any) []string {
	keys := make([]string, 0, len(table))
	for key := range table {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

// show is a TOML value as an error names it.
func show(value any) string {
	switch typed := value.(type) {
	case string:
		return fmt.Sprintf("%q", typed)
	case nil:
		return "nothing"
	case map[string]any:
		return "a table"
	case []any, []map[string]any:
		return "an array"
	}
	return fmt.Sprint(value)
}
