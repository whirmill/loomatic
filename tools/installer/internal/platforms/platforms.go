// Package platforms is the host platform the installer runs on (the Python's bootstrap_platforms): its key and the
// package managers looked for on PATH (informational: doctor, the selector's banner; the installer runs none of their
// install or refresh steps).
package platforms

import (
	"os"
	"runtime"

	"github.com/whirmill/loomatic/tools/installer/internal/hconfig"
)

// Platform is a host platform.
type Platform struct {
	Key               string
	InstallerPriority []string
}

var (
	MacOS = Platform{"darwin", []string{"brew"}}
	Linux = Platform{"linux", []string{"apt-get", "dnf", "yay", "pacman", "brew"}}
)

// Detect is the platform of goos (runtime.GOOS when ""): macOS on darwin, Linux anywhere else.
func Detect(goos string) Platform {
	if goos == "" {
		goos = runtime.GOOS
	}
	if goos == "darwin" {
		return MacOS
	}
	return Linux
}

// AvailableInstallers is the package managers of the priority list on PATH.
func (p Platform) AvailableInstallers() []string {
	var out []string
	for _, name := range p.InstallerPriority {
		if hconfig.LookPath(name, os.Getenv("PATH")) != "" {
			out = append(out, name)
		}
	}
	return out
}
