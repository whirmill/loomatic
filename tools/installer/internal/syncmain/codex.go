package syncmain

// The standalone Codex commands (the former render_codex_config.py and codex_source_inventory.py, #311; docs/codex.md):
//
//	installer/sync render-codex-config [--repo-root ROOT] [--home HOME] [--preserve-unmanaged] [--dry-run]
//	installer/sync codex-source-inventory [--repo-root ROOT] [--home HOME]

import (
	"fmt"
	"io"
	"path/filepath"

	"github.com/whirmill/loomatic/internal/cli"
	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/tools/installer/internal/codexcfg"
	"github.com/whirmill/loomatic/tools/installer/internal/codexinv"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

const (
	RenderCodexConfig    = "render-codex-config"
	CodexSourceInventory = "codex-source-inventory"
)

// renderCodexConfig renders ~/.codex/config.toml from the repository's baseline and the local overrides, then prints
// the render and the billing notes.
func renderCodexConfig(argv []string, prog, root, home string, stdout, stderr io.Writer) int {
	parser := cli.New(prog, "Render ~/.codex/config.toml from the repo baseline and optional local overrides.")
	parser.Stdout, parser.Stderr = stdout, stderr
	repoRoot := root
	parser.String(&repoRoot, "Path to the Loomatic checkout root.", "--repo-root")
	parser.String(&home, "Home directory to render into.", "--home")
	var preserve, dryRun bool
	parser.Flag(&preserve, "Skip writing when ~/.codex/config.toml exists without the managed marker.",
		"--preserve-unmanaged")
	parser.Flag(&dryRun, "Render and report the intended action without writing ~/.codex/config.toml.", "--dry-run")
	if code, ok := parser.Run(argv); !ok {
		return code
	}
	repoRoot, _ = filepath.Abs(repoRoot)
	home, _ = filepath.Abs(home)
	rendered, err := codexcfg.Render(repoRoot, home, preserve, dryRun)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", prog, err)
		return 1
	}
	fmt.Fprintln(stdout, rendered)
	notes, err := codexcfg.BillingNotes(repoRoot, home)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", prog, err)
		return 1
	}
	for _, note := range notes {
		fmt.Fprintln(stdout, note)
	}
	return 0
}

// codexSourceInventory prints the shared skills Codex gets (skills/selection.toml) as JSON: {"runtime_skills": [...]};
// with --home, only the optional ones that home has enabled (the selection a sync installs there).
func codexSourceInventory(argv []string, prog, root string, stdout, stderr io.Writer) int {
	parser := cli.New(prog, "List the shared skills Codex gets (skills/selection.toml).")
	parser.Stdout, parser.Stderr = stdout, stderr
	repoRoot, home := root, ""
	parser.String(&repoRoot, "", "--repo-root")
	parser.String(&home, "only the optional skills this home has enabled", "--home")
	if code, ok := parser.Run(argv); !ok {
		return code
	}
	repoRoot, _ = filepath.Abs(repoRoot)
	if resolved, err := filepath.EvalSymlinks(repoRoot); err == nil {
		repoRoot = resolved
	}
	var optional *skills.Optional
	if home != "" {
		enabled, err := skills.EnabledOptional(repoRoot, home, nil, nil)
		if err != nil {
			fmt.Fprintf(stderr, "%s: %v\n", prog, err)
			return 1
		}
		var names []string
		for name := range enabled {
			names = append(names, name)
		}
		set := skills.Optional(names)
		optional = &set
	}
	names, err := (&codexinv.Inventory{RepoRoot: repoRoot}).SelectedSkillNames(optional)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", prog, err)
		return 1
	}
	if names == nil {
		names = []string{}
	}
	if err := jsonout.Write(stdout, map[string]any{"runtime_skills": names}, jsonout.Options{Indent: 2}); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", prog, err)
		return 1
	}
	return 0
}
