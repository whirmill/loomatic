package bootstrap

// Project declared bootstrap selections without consulting the target filesystem (the Python's bootstrap_preview.py).

import (
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"

	"github.com/whirmill/loomatic/tools/installer/internal/app"
	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

func destination(declared, home string) *py.Object {
	var path any
	if strings.HasPrefix(declared, "~/") && !strings.ContainsAny(declared[2:], "$~") {
		relative := declared[2:]
		if !strings.HasPrefix(relative, "/") && !slices.Contains(strings.Split(relative, "/"), "..") {
			path = filepath.Join(home, relative)
			if relative == "" || relative == "." {
				path = home
			}
		}
	}
	return py.NewObject().Set("declared", declared).Set("path", path)
}

// BuildPreview is the preview report of a selection, from the manifest alone.
func BuildPreview(selection *app.App, home string, componentsRaw, dependenciesRaw *string) (*py.Object, error) {
	selected, err := selection.ResolveComponents(componentsRaw)
	if err != nil {
		return nil, err
	}
	if err := selection.ResolveDependencies(dependenciesRaw, ""); err != nil {
		return nil, err
	}
	selected = app.Dedupe(append(selected, selection.RetiredDependencyComponents...))
	selected = selection.ImpliedComponents(selected)
	components := py.NewObject()
	for _, name := range selected {
		config := selection.Component(name)
		kind := config.Value("kind")
		var projection string
		destinations := []any{}
		if py.Equal(kind, "sync") {
			projection = "platform_sync_roots"
			for _, root := range selection.SyncRootsForPlatform(config) {
				entry := destination(py.Str(root.Value("target")), home)
				entry.Set("type", root.Value("type")).Set("delete", py.Truthy(root.Value("delete")))
				destinations = append(destinations, entry)
			}
		} else {
			projection = "declared_summary"
			for _, target := range py.Iter(py.GetOr(config, "targets", []any{})) {
				destinations = append(destinations, destination(py.Str(target), home))
			}
		}
		packages := py.NewObject()
		if table, ok := py.AsDict(config.Value("packages")); ok {
			for _, source := range table.Keys() {
				packages.Set(source, append([]any{}, py.Iter(table.Value(source))...))
			}
		}
		components.Set(name, py.NewObject().Set("kind", kind).Set("description", config.Value("description")).
			Set("projection", projection).Set("destinations", destinations).
			Set("managed_sections", py.GetOr(config, "managed_sections", []any{})).Set("packages", packages))
	}
	mode := "platform_default"
	if componentsRaw != nil && len(app.SplitSelector(*componentsRaw)) > 0 {
		mode = "explicit"
	}
	return py.NewObject().Set("platform", selection.Platform.Key).Set("home", home).
		Set("target_state", "not_inspected").Set("selection", py.NewObject().Set("components", mode)).
		Set("components", components).Set("limitations", []any{
		"Target paths and symlinks were not inspected. This is not a diff, a preflight or a safety check.",
		"Destinations are not exhaustive: custom merges, retirements, backups and other install effects are not " +
			"projected. Runtime path overrides are not evaluated.",
		"Package availability and conditional actions (such as zsh's antidote check) are not evaluated. These are " +
			"candidates, not predictions of what will be installed.",
	}), nil
}

// PrintPreview prints the report as text or JSON.
func PrintPreview(out io.Writer, report *py.Object, format string) {
	if format == "json" {
		fmt.Fprintln(out, py.MustDumps(report, py.DumpOptions{Indent: 2, SortKeys: true}))
		return
	}
	fmt.Fprintf(out, "Bootstrap preview (%s): %s\n", py.Str(report.Value("platform")), py.Str(report.Value("home")))
	mode := py.Str(py.Dict(report.Value("selection")).Value("components"))
	fmt.Fprintf(out, "Components (%s):\n", strings.ReplaceAll(mode, "_", " "))
	components := py.Dict(report.Value("components"))
	if components.Len() == 0 {
		fmt.Fprintln(out, "  (none)")
	}
	for _, name := range components.Keys() {
		config := py.Dict(components.Value(name))
		description := ""
		if py.Truthy(config.Value("description")) {
			description = py.Str(config.Value("description"))
		}
		fmt.Fprintf(out, "  %s [%s]: %s\n", name, py.Str(config.Value("kind")), description)
		if py.Equal(config.Value("projection"), "declared_summary") {
			fmt.Fprintln(out, "    Declared summary only (not a projected action list)")
		}
		for _, item := range py.Iter(config.Value("destinations")) {
			entry := py.Dict(item)
			if entry.Value("path") == nil {
				fmt.Fprintf(out, "    %s (unresolved)\n", py.Str(entry.Value("declared")))
			} else {
				remove := ""
				if py.Truthy(entry.Value("delete")) {
					remove = " (declares stale-path removal)"
				}
				fmt.Fprintf(out, "    %s%s\n", py.Str(entry.Value("path")), remove)
			}
		}
		if sections := py.Iter(config.Value("managed_sections")); len(sections) > 0 {
			var names []string
			for _, section := range sections {
				names = append(names, py.Str(section))
			}
			fmt.Fprintf(out, "    Managed categories: %s\n", strings.Join(names, ", "))
		}
		if packages := py.Dict(config.Value("packages")); packages.Len() > 0 {
			var parts []string
			for _, source := range packages.Keys() {
				var entries []string
				for _, entry := range py.Iter(packages.Value(source)) {
					entries = append(entries, py.Str(entry))
				}
				parts = append(parts, source+" "+strings.Join(entries, ", "))
			}
			fmt.Fprintf(out, "    Package lists: %s\n", strings.Join(parts, "; "))
		}
	}
	fmt.Fprintln(out, "Limits:")
	for _, limitation := range py.Iter(report.Value("limitations")) {
		fmt.Fprintf(out, "  - %s\n", py.Str(limitation))
	}
}
