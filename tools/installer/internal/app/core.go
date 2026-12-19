// Package app is one install, doctor or listing run for a home (the Python's bootstrap_app package, one file per
// mixin): the selection, the probes, the files and directories it syncs, the component kinds, the package lists'
// steps, the Go builds, the overlay, the pinned CPython and the install itself.
package app

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/whirmill/loomatic/tools/installer/internal/paths"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

// ParseVersion parses a dotted numeric version for minimum-version comparisons.
func ParseVersion(value string) ([]int, error) {
	var out []int
	for _, part := range strings.Split(value, ".") {
		if part == "" || strings.Trim(part, "0123456789") != "" {
			return nil, fmt.Errorf("Invalid numeric version: %s", value)
		}
		number, err := strconv.Atoi(part)
		if err != nil {
			return nil, fmt.Errorf("Invalid numeric version: %s", value)
		}
		out = append(out, number)
	}
	return out, nil
}

// VersionAtLeast reports current >= minimum (shorter versions padded with zeros).
func VersionAtLeast(current, minimum string) (bool, error) {
	a, err := ParseVersion(current)
	if err != nil {
		return false, err
	}
	b, err := ParseVersion(minimum)
	if err != nil {
		return false, err
	}
	for len(a) < len(b) {
		a = append(a, 0)
	}
	for len(b) < len(a) {
		b = append(b, 0)
	}
	return slices.Compare(a, b) >= 0, nil
}

var HerdrPlugins = []string{".local/share/herdr/plugins/autoname", ".local/share/herdr/plugins/laneguard"}

const (
	InstallRecord = paths.InstallRecord
	// ConfigurationOnly starts the line a configuration-only run prints for each package effect it skips.
	ConfigurationOnly = "Configuration only:"
	ExplicitInstall   = "installer/sync.py install --yes"
)

// FirstSynced is synced before every other component: the lane engine and the lane authority guard live in mux.
var FirstSynced = []string{"mux"}

// SyncOrder is components in sync order: FirstSynced first, then the rest as given (stable), then last (as given).
func SyncOrder(components, last []string) []string {
	var tail []string
	for _, name := range last {
		if slices.Contains(components, name) && !slices.Contains(FirstSynced, name) {
			tail = append(tail, name)
		}
	}
	var out []string
	for _, name := range FirstSynced {
		if slices.Contains(components, name) {
			out = append(out, name)
		}
	}
	for _, name := range components {
		if !slices.Contains(FirstSynced, name) && !slices.Contains(tail, name) {
			out = append(out, name)
		}
	}
	return append(out, tail...)
}

// SplitSelector splits a selector on commas and whitespace.
func SplitSelector(raw string) []string {
	return strings.Fields(strings.ReplaceAll(raw, ",", " "))
}

// Dedupe keeps each item once, in order.
func Dedupe(items []string) []string {
	out := []string{}
	for _, item := range items {
		if !slices.Contains(out, item) {
			out = append(out, item)
		}
	}
	return out
}

// RelativeString is a relative path's posix form ("" for ".").
func RelativeString(path string) string {
	if path == "." {
		return ""
	}
	return filepath.ToSlash(path)
}

// LoadManifest reads the installer manifest.
func LoadManifest(path string) (*py.Object, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return py.LoadsTOML(string(data))
}

// PathRelativeToHome is path below home, else its name.
func PathRelativeToHome(path, home string) string {
	relative, err := filepath.Rel(home, path)
	if err != nil || relative == ".." || strings.HasPrefix(relative, "../") {
		return filepath.Base(path)
	}
	return relative
}

func lexists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func isLink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func isFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func executable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0
}

// UniqueBackupDestination is destination, or the first destination.N that does not exist.
func UniqueBackupDestination(destination string) string {
	if !lexists(destination) {
		return destination
	}
	for counter := 1; ; counter++ {
		candidate := fmt.Sprintf("%s.%d", destination, counter)
		if !lexists(candidate) {
			return candidate
		}
	}
}

// ExpandUserPath is ~ and ~/... under home; any other path as it is.
func ExpandUserPath(path, home string) string {
	if strings.HasPrefix(path, "~/") {
		return filepath.Join(home, path[2:])
	}
	if path == "~" {
		return home
	}
	return path
}

// ExpandMarker is marker.replace("~", home, 1).
func ExpandMarker(marker, home string) string { return strings.Replace(marker, "~", home, 1) }

// IsRelativeTo is PurePath.is_relative_to.
func IsRelativeTo(path, base string) bool {
	path, base = filepath.Clean(path), filepath.Clean(base)
	return path == base || strings.HasPrefix(path, strings.TrimSuffix(base, "/")+"/")
}

// as is errors.As.
func as(err error, target any) bool { return errorsAs(err, target) }
