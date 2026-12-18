package contracts

// render-contracts' command line (the Python's render_contracts.main).

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/whirmill/loomatic/internal/cli"
)

// Description is the command's description (the module docstring's first paragraph).
const Description = "Render the root contracts from contracts/ (shared fragments + one template per harness) and a " +
	"user profile."

// Main is `sync.py render-contracts`: check (or with --write regenerate) the committed contracts, print one render,
// or check the installed ones under a home. root: the checkout; home: the --home default.
func Main(argv []string, prog, root, home string, stdout, stderr io.Writer) int {
	parser := cli.New(prog, Description)
	parser.Stdout, parser.Stderr = stdout, stderr
	var write, installed bool
	var harnessKey, profile, homeArg string
	var keys []string
	for _, target := range Targets() {
		keys = append(keys, target[0])
	}
	sorted := append([]string{}, keys...)
	sort.Strings(sorted)
	writeOption := parser.Flag(&write, "rewrite the committed contracts", "--write")
	printOption := parser.String(&harnessKey, "print one harness's render ("+strings.Join(keys, ", ")+")",
		"--print").Choices(sorted...).Metavar("HARNESS")
	installedOption := parser.Flag(&installed, "check the installed contracts under --home against that home's profile",
		"--installed")
	parser.Exclusive(writeOption, printOption, installedOption)
	profileOption := parser.String(&profile, "with --print: the profile to render with (default: none)", "--profile")
	homeOption := parser.String(&homeArg, "with --installed: the home (default: ~)", "--home")
	if code, ok := parser.Run(argv); !ok {
		return code
	}
	if homeOption.Given() {
		home = homeArg
		if home == "" {
			home = "."
		}
	}
	if profileOption.Given() && profile == "" {
		profile = "."
	}
	source := filepath.Join(root, "contracts")
	valueError := func(err error) int {
		fmt.Fprintf(stderr, "render_contracts: %v\n", err)
		return 2
	}
	if harnessKey != "" {
		loaded, err := LoadProfile(profile)
		if err != nil {
			return valueError(err)
		}
		text, err := Render(harnessKey, source, loaded)
		if err != nil {
			return valueError(err)
		}
		io.WriteString(stdout, text)
		return 0
	}
	if installed {
		drift, err := InstalledDrift(root, home)
		if err != nil {
			return valueError(err)
		}
		if len(drift) > 0 {
			fmt.Fprintf(stderr, "differ from the profile's render, run installer/sync.py install: %s\n",
				strings.Join(drift, ", "))
			return 1
		}
		path := HomeProfilePath(home)
		shown := "the defaults"
		if _, err := os.Stat(path); err == nil {
			shown = path
		}
		fmt.Fprintf(stdout, "installed contracts match %s\n", shown)
		return 0
	}
	var stale []string
	for _, target := range Targets() {
		text, err := Render(target[0], source, nil)
		if err != nil {
			var missing *os.PathError
			if errors.As(err, &missing) {
				fmt.Fprintf(stderr, "Traceback (most recent call last):\n%v\n", err)
				return 1
			}
			return valueError(err)
		}
		path := filepath.Join(root, target[1])
		current, err := ReadText(path)
		if err != nil {
			fmt.Fprintf(stderr, "Traceback (most recent call last):\n%v\n", err)
			return 1
		}
		if current == text {
			continue
		}
		if write {
			if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
				fmt.Fprintf(stderr, "Traceback (most recent call last):\n%v\n", err)
				return 1
			}
			fmt.Fprintf(stdout, "rendered %s (%d bytes)\n", target[1], len(text))
		} else {
			stale = append(stale, target[1])
		}
	}
	if len(stale) > 0 {
		fmt.Fprintf(stderr, "stale, edit contracts/ and run python3 installer/sync.py render-contracts --write: %s\n",
			strings.Join(stale, ", "))
		return 1
	}
	return 0
}
