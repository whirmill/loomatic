package app

// Install profiles (installer/profiles/<name>.toml; the Python's bootstrap_app/profiles.py): what an install may
// select and whether it runs package steps. full selects the manifest's platform defaults and runs the package steps
// on explicit installs; a profile with a components list (access-only) syncs exactly those, runs no package step and
// names its manual prerequisites. A profile may name its multiplexer backend (mux_backend). The install record keeps
// the profile, so later installs without --profile reapply it.

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
	"github.com/whirmill/loomatic/tools/installer/internal/manifest"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

const (
	Profiles       = "installer/profiles"
	DefaultProfile = "full"
	RecordKey      = "profile"
)

var (
	profileName = regexp.MustCompile(`^[a-z][a-z0-9-]*$`)
	profileKeys = []string{"description", "components", "package_steps", "manual", "mux_backend"}
	manualKeys  = []string{"commands", "name", "step"}
)

// ManualStep is a manual prerequisite of a profile: present when one of its commands is in ~/.local/bin or on PATH.
type ManualStep struct {
	Name     string
	Commands []string
	Step     string // where its documented command is
}

// Profile is an install profile.
type Profile struct {
	Name         string
	Description  string
	Components   []string // nil: the manifest's platform defaults, any component selectable
	PackageSteps bool     // false: no package list, dependency install, fetch or root command
	Manual       []ManualStep
	MuxBackend   string // its machines' multiplexer backend (rex or herdr); "": the machine's choice
}

// Restricted reports a profile that lists its components.
func (p *Profile) Restricted() bool { return p.Components != nil }

// ProfileNames is the profiles of repoRoot, sorted.
func ProfileNames(repoRoot string) []string {
	matches, _ := filepath.Glob(filepath.Join(repoRoot, Profiles, "*.toml"))
	var names []string
	for _, match := range matches {
		names = append(names, strings.TrimSuffix(filepath.Base(match), ".toml"))
	}
	sort.Strings(names)
	return names
}

// Full is full without its file: a tree with no installer/profiles installs as it did before profiles.
var Full = Profile{Name: DefaultProfile, Description: "Every component.", PackageSteps: true}

// LoadProfile is profile name, validated against the manifest's components.
func LoadProfile(repoRoot, name string, manifestData *py.Object) (*Profile, error) {
	names := ProfileNames(repoRoot)
	if name == DefaultProfile && !isDir(filepath.Join(repoRoot, Profiles)) {
		full := Full
		return &full, nil
	}
	if !slices.Contains(names, name) {
		listed := strings.Join(names, ", ")
		if listed == "" {
			listed = "none"
		}
		return nil, fmt.Errorf("unknown profile %s (profiles: %s; %s)", py.ReprString(name), listed, Profiles)
	}
	where := Profiles + "/" + name + ".toml"
	data, err := os.ReadFile(filepath.Join(repoRoot, where))
	if err == nil && !utf8.Valid(data) {
		return nil, fmt.Errorf("%s: unreadable: 'utf-8' codec can't decode the file", where)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: unreadable: %s", where, py.OSErrorText(err))
	}
	table, err := py.LoadsTOML(string(data))
	if err != nil {
		return nil, fmt.Errorf("%s: unreadable: %v", where, err)
	}
	return ParseProfile(name, table, manifestData, where)
}

// ParseProfile checks a profile's table.
func ParseProfile(name string, data, manifestData *py.Object, where string) (*Profile, error) {
	if !profileName.MatchString(name) {
		return nil, fmt.Errorf("%s: a profile name is lowercase letters, digits and dashes", where)
	}
	var unknown []string
	for _, key := range data.Keys() {
		if !slices.Contains(profileKeys, key) {
			unknown = append(unknown, key)
		}
	}
	sort.Strings(unknown)
	if len(unknown) > 0 {
		return nil, fmt.Errorf("%s: unknown keys %s", where, strings.Join(unknown, ", "))
	}
	description, isText := data.Value("description").(string)
	if !isText || strings.TrimSpace(description) == "" {
		return nil, fmt.Errorf("%s: description must be a non-empty string", where)
	}
	packageSteps, isBool := data.Value("package_steps").(bool)
	if !isBool {
		return nil, fmt.Errorf("%s: package_steps must be true or false", where)
	}
	profile := &Profile{Name: name, Description: strings.TrimSpace(description), PackageSteps: packageSteps}
	known := manifest.Components(manifestData)
	if value, ok := data.Get("components"); ok && value != nil {
		list, isList := value.([]any)
		names, allText := py.StringList(value)
		if !isList || len(list) == 0 || !allText || len(Dedupe(names)) != len(names) {
			return nil, fmt.Errorf("%s: components must be a non-empty list of distinct component names", where)
		}
		var missing, kinds []string
		for _, component := range names {
			if !known.Has(component) {
				missing = append(missing, component)
			}
		}
		if len(missing) > 0 {
			return nil, fmt.Errorf("%s: unknown components %s", where, strings.Join(missing, ", "))
		}
		for _, component := range names {
			if py.Equal(py.Get(known.Value(component), "kind"), "dependencies") && !packageSteps {
				kinds = append(kinds, component)
			}
		}
		if len(kinds) > 0 {
			return nil, fmt.Errorf("%s: %s install packages only, which package_steps = false never runs", where,
				strings.Join(kinds, ", "))
		}
		profile.Components = names
	} else if !packageSteps {
		return nil, fmt.Errorf("%s: a profile without package steps lists its components", where)
	}
	manual, isList := py.GetOr(data, "manual", []any{}).([]any)
	if !isList {
		return nil, fmt.Errorf("%s: manual must be a list of [[manual]] tables", where)
	}
	for _, item := range manual {
		entry, isDict := py.AsDict(item)
		keys := entry.Keys()
		sort.Strings(keys)
		if !isDict || !slices.Equal(keys, manualKeys) {
			return nil, fmt.Errorf("%s: each [[manual]] has exactly name, commands and step", where)
		}
		stepName, nameOK := entry.Value("name").(string)
		step, stepOK := entry.Value("step").(string)
		commands, commandsOK := entry.Value("commands").([]any)
		names, allText := py.StringList(entry.Value("commands"))
		valid := nameOK && stepName != "" && stepOK && step != "" && commandsOK && len(commands) > 0 && allText
		for _, command := range names {
			if command == "" || strings.Contains(command, "/") {
				valid = false
			}
		}
		if !valid {
			return nil, fmt.Errorf("%s: [[manual]] %s: name, step and command names (no path)", where,
				py.Repr(entry.Value("name")))
		}
		profile.Manual = append(profile.Manual, ManualStep{stepName, names, step})
	}
	if value, ok := data.Get("mux_backend"); ok && value != nil {
		backend, _ := value.(string)
		if !slices.Contains(MuxBackends, backend) || !known.Has(backend) {
			return nil, fmt.Errorf("%s: mux_backend must be one of %s (a manifest component)", where,
				strings.Join(MuxBackends, ", "))
		}
		var other []string
		for _, step := range profile.Manual {
			for _, candidate := range MuxBackends {
				if candidate != backend && slices.Contains(step.Commands, candidate) {
					other = append(other, step.Name)
				}
			}
		}
		if len(other) > 0 {
			return nil, fmt.Errorf("%s: mux_backend is %s, but [[manual]] %s names the other backend (one backend per "+
				"machine)", where, backend, strings.Join(other, ", "))
		}
		profile.MuxBackend = backend
	}
	return profile, nil
}

// MissingManualSteps is the profile's manual prerequisites this home lacks: none of their commands in ~/.local/bin
// or on PATH.
func MissingManualSteps(profile *Profile, home, path string) []ManualStep {
	present := func(command string) bool {
		return executable(filepath.Join(home, ".local/bin", command)) || hconfig.LookPath(command, path) != ""
	}
	var out []ManualStep
	for _, step := range profile.Manual {
		if !slices.ContainsFunc(step.Commands, present) {
			out = append(out, step)
		}
	}
	return out
}
