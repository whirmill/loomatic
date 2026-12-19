package syncmain

// `installer/sync __tables [--home HOME] [--optional NAMES]`, hidden from the help: the installer's own tables as
// JSON, for the repository tests that check them against the real trees (tests/repo, pr-gate; #311: they imported the
// Python engine's modules, and a Go test outside tools/installer cannot import its internal packages). Read only: it
// writes nothing. With --home, the files the Claude, Antigravity and Pi components install there (--optional: the enabled
// optional skills, comma-separated; without it, the ones the home has installed).

import (
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"github.com/whirmill/loomatic/internal/cli"
	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/tools/installer/internal/antigravitycfg"
	"github.com/whirmill/loomatic/tools/installer/internal/app"
	"github.com/whirmill/loomatic/tools/installer/internal/claudecfg"
	"github.com/whirmill/loomatic/tools/installer/internal/engramcfg"
	"github.com/whirmill/loomatic/tools/installer/internal/harness"
	"github.com/whirmill/loomatic/tools/installer/internal/orchestrationcfg"
	"github.com/whirmill/loomatic/tools/installer/internal/picfg"
	"github.com/whirmill/loomatic/tools/installer/internal/skills"
)

// Tables is the hidden command's name.
const Tables = "__tables"

func tables(argv []string, prog, root string, stdout, stderr io.Writer) int {
	parser := cli.New(prog, "The installer's tables as JSON, for the repository tests.")
	parser.Stdout, parser.Stderr = stdout, stderr
	var home, optionalNames string
	parser.String(&home, "the home whose Claude and Pi files to list", "--home")
	optional := parser.String(&optionalNames, "the enabled optional skills, comma-separated", "--optional")
	if code, ok := parser.Run(argv); !ok {
		return code
	}
	var harnesses []any
	for _, item := range harness.Harnesses {
		harnesses = append(harnesses, map[string]any{"key": item.Key, "label": item.Label, "lane_kind": item.LaneKind,
			"contract": item.Contract, "installed_contract": item.InstalledContract,
			"settings_source": item.SettingsSource})
	}
	var files []any
	for _, file := range engramcfg.Files {
		files = append(files, []any{file.Source, file.Target, int(file.Mode)})
	}
	var orchestration []any
	for _, file := range orchestrationcfg.Files {
		orchestration = append(orchestration, []any{file.Source, file.Target, int(file.Mode)})
	}
	var extra []any
	for _, skill := range antigravitycfg.ExtraSkills {
		extra = append(extra, []any{skill.Source, skill.Name})
	}
	var custom []string
	for kind := range app.CustomKinds {
		custom = append(custom, kind)
	}
	slices.Sort(custom)
	packages := map[string]any{}
	for _, pkg := range picfg.PackageFiles {
		packages[pkg.Name] = pkg.Files
	}
	out := map[string]any{
		"harnesses":        harnesses,
		"engram":           map[string]any{"files": files, "skill_source": engramcfg.SkillSource},
		"antidote_command": app.AntidoteCommand(),
		"custom_kinds":     custom,
		"antigravity":      map[string]any{"extra_skills": extra},
		"orchestration":    map[string]any{"files": orchestration},
		"pi":               map[string]any{"package_files": packages},
	}
	if home != "" {
		home, _ = filepath.Abs(home)
		var enabled *skills.Optional
		if optional.Given() {
			var names []string
			for _, name := range strings.Split(optionalNames, ",") {
				if name = strings.TrimSpace(name); name != "" {
					names = append(names, name)
				}
			}
			set := skills.Optional(names)
			enabled = &set
		}
		claude, err := claudecfg.SourceFiles(root, home, enabled)
		if err != nil {
			fmt.Fprintf(stderr, "%s: %v\n", prog, err)
			return 1
		}
		var pairs []any
		for _, pair := range claude {
			pairs = append(pairs, []any{pair.Source, pair.Target})
		}
		agy, err := antigravitycfg.SourceFiles(root, home, enabled)
		if err != nil {
			fmt.Fprintf(stderr, "%s: %v\n", prog, err)
			return 1
		}
		for _, pair := range agy {
			pairs = append(pairs, []any{pair.Source, pair.Target})
		}
		roots, err := picfg.SourceRoots(root, home, enabled)
		if err != nil {
			fmt.Fprintf(stderr, "%s: %v\n", prog, err)
			return 1
		}
		var piRoots []any
		for _, item := range roots {
			piRoots = append(piRoots, []any{item.Source, item.Target, item.Directory})
		}
		out["harness_source_files"], out["pi_source_roots"] = pairs, piRoots
	}
	if err := jsonout.Write(stdout, out, jsonout.Options{Indent: 2}); err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", prog, err)
		return 1
	}
	return 0
}
