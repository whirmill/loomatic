package repo

// The port of test_harness_parity.py (#312): the installer's harness registry (tools/installer/internal/harness, read
// from its source) and loomux's per-kind tables agree (#239, stage 15; owner decision HR-2). tools/loomux keeps its own
// tables (it never imports the installer), so a harness added on one side only would install without a lane kind, or
// start lanes the installer never configures. loomux's tables are read from their Go source (the composite literal of a
// package-level map variable: its literal keys and their first string), never built or run here.

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var goStringLiteral = regexp.MustCompile(`"((?:[^"\\]|\\.)*)"`)

// registryHarnesses is the installer's harness registry (harness.Harnesses): each one's fields.
func registryHarnesses(t *testing.T) []map[string]any {
	t.Helper()
	var found []map[string]any
	for _, item := range goList(t, loadGoPackage(t, "tools/installer/internal/harness").value(t, "Harnesses")) {
		found = append(found, goFields(t, item))
	}
	if len(found) == 0 {
		t.Fatal("the harness registry is empty")
	}
	return found
}

func laneKinds(t *testing.T) []string {
	var kinds []string
	for _, harness := range registryHarnesses(t) {
		kinds = append(kinds, harness["LaneKind"].(string))
	}
	slices.Sort(kinds)
	return kinds
}

// mapTable returns each literal key of the map literal assigned to package-level name in the Go file at path, with
// the text of its value (what follows its colon at the map's top level, up to its comma).
func mapTable(t *testing.T, path, name string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	// `var name = map[...]...{` or, inside a `var (...)` block, `\tname = map[...]...{`.
	match := regexp.MustCompile(`(?m)^(?:var |\t)` + regexp.QuoteMeta(name) + `\s*=\s*map\[string\][^{\n]*\{`).FindStringIndex(text)
	if match == nil {
		t.Fatalf("%s has no package-level map literal %s", path, name)
	}
	entries := map[string]string{}
	depth, index, start := 1, match[1], match[1]
	key, hasKey := "", false
	for depth > 0 {
		char := text[index]
		if char == '"' {
			literal := goStringLiteral.FindStringSubmatchIndex(text[index:])
			end := index + literal[1]
			if depth == 1 && !hasKey && strings.HasPrefix(strings.TrimLeft(text[end:], " \t\n"), ":") {
				key, hasKey = text[index+literal[2]:index+literal[3]], true
				start = end + strings.Index(text[end:], ":") + 1
			}
			index = end
			continue
		}
		if char == '`' {
			index = index + 1 + strings.Index(text[index+1:], "`") + 1
			continue
		}
		switch char {
		case '{', '(', '[':
			depth++
		case '}', ')', ']':
			depth--
		}
		if (char == ',' && depth == 1) || depth == 0 {
			if hasKey {
				entries[key] = strings.TrimSpace(text[start:index])
			}
			hasKey = false
			if depth == 1 {
				start = index + 1
			}
		}
		index++
	}
	if len(entries) == 0 && !strings.Contains(text[match[1]-1:min(match[1]+1, len(text))], "{}") {
		t.Fatalf("%s %s has no literal key", path, name)
	}
	return entries
}

func loomuxTable(t *testing.T, relative, name string) map[string]string {
	return mapTable(t, filepath.Join(repoRoot(t), "tools/loomux/internal", relative), name)
}

func firstString(t *testing.T, value string) string {
	t.Helper()
	found := goStringLiteral.FindStringSubmatch(value)
	if found == nil {
		t.Fatalf("no string in %s", value)
	}
	return found[1]
}

func TestEveryLaneKindIsARegistryHarnessAndBack(t *testing.T) {
	kinds := laneKinds(t)
	for _, table := range [][2]string{{"lane/config.go", "Access"}, {"lane/sessions.go", "ResumeArgs"},
		{"notify/config.go", "harnesses"}} {
		keys := slices.Sorted(maps.Keys(loomuxTable(t, table[0], table[1])))
		if !slices.Equal(keys, kinds) {
			t.Errorf("%s %s: %v, the registry's lane kinds %v", table[0], table[1], keys, kinds)
		}
	}
}

func TestThePartialKindTablesNameRegistryHarnessesOnly(t *testing.T) {
	// A table of the kinds that need something (a trust prompt, lane environment): a subset, never a new kind.
	kinds := laneKinds(t)
	for _, table := range [][2]string{{"lane/trust.go", "Harnesses"}, {"lane/config.go", "LaneEnvByKind"}} {
		found := loomuxTable(t, table[0], table[1])
		if len(found) == 0 {
			t.Errorf("%s %s is empty", table[0], table[1])
		}
		for key := range found {
			if !slices.Contains(kinds, key) {
				t.Errorf("%s %s: %s is no registry harness", table[0], table[1], key)
			}
		}
	}
}

func TestTheLabelsAgree(t *testing.T) {
	// The trust prompt's labels are the installer's; the notifier names the product (Claude Code) by the same word.
	labels := map[string]string{}
	for _, harness := range registryHarnesses(t) {
		labels[harness["LaneKind"].(string)] = harness["Label"].(string)
	}
	for key, value := range loomuxTable(t, "lane/trust.go", "Harnesses") {
		if !strings.HasPrefix(value, "{") {
			t.Fatalf("trust.Harnesses holds Harness{label, ...} entries, not %s", value)
		}
		if got := firstString(t, value); got != labels[key] {
			t.Errorf("trust %s: %q, the registry's %q", key, got, labels[key])
		}
	}
	for key, value := range loomuxTable(t, "notify/config.go", "harnesses") {
		if got := strings.Fields(firstString(t, value))[0]; got != labels[key] {
			t.Errorf("notify %s: %q, the registry's %q", key, got, labels[key])
		}
	}
}

func TestTheTableReaderReadsKeysAndValuesAtTheTopLevel(t *testing.T) {
	// Nested literals, strings with braces or commas and raw strings do not end an entry early.
	path := filepath.Join(t.TempDir(), "x.go")
	writeFile(t, path, "package x\n\nvar Demo = map[string][][2]string{\n\t\"a\": {{\"K\", \"v,}\"}, {\"L\", `r{`}},\n\t\"b\": {},\n}\n"+
		"var (\n\tOther = map[string]string{\"c\": \"C d\", \"e\": \"E\"}\n)\n")
	if got := mapTable(t, path, "Demo"); !maps.Equal(got, map[string]string{"a": "{{\"K\", \"v,}\"}, {\"L\", `r{`}}", "b": "{}"}) {
		t.Errorf("Demo: %v", got)
	}
	if got := mapTable(t, path, "Other"); !maps.Equal(got, map[string]string{"c": `"C d"`, "e": `"E"`}) {
		t.Errorf("Other: %v", got)
	}
}

func TestAntigravityIsAgyToLoomux(t *testing.T) {
	// Owner decision HR-4: the installer key stays antigravity, loomux's kind agy.
	for _, harness := range registryHarnesses(t) {
		if harness["Key"] == "antigravity" && harness["LaneKind"] != "agy" {
			t.Errorf("antigravity's lane kind is %v", harness["LaneKind"])
		}
	}
}
