package repo

// The port of skill_sources.py (#312): skills/selection.toml, the shared skills' selection, as the repository's checks
// read it (#311: the installer's skill_selection the Python checks imported is the Go installer's skills package).

import (
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
)

// skillSelection is skills/selection.toml's skill names: the always-installed ones, then the optional ones (each in
// the file's order).
type skillSelection struct {
	skills, optional []string
}

func (s skillSelection) every() []string { return append(slices.Clone(s.skills), s.optional...) }

var tableHeader = regexp.MustCompile(`(?m)^\[(skills|optional\.([^\]]+))\]\s*$`)
var tableKey = regexp.MustCompile(`(?m)^([A-Za-z0-9_-]+)\s*=`)

// loadSkillSelection reads root's skills/selection.toml (its names in the file's order, as skill_sources.load's
// dict keeps them).
func loadSkillSelection(t testing.TB, root string) skillSelection {
	t.Helper()
	text := readFile(t, filepath.Join(root, "skills/selection.toml"))
	data := tomlText(t, text, "skills/selection.toml")
	for key := range data {
		if key != "skills" && key != "optional" {
			t.Fatalf("skills/selection.toml: an unknown section %s", key)
		}
	}
	var selection skillSelection
	headers := tableHeader.FindAllStringSubmatchIndex(text, -1)
	for index, header := range headers {
		end := len(text)
		if index+1 < len(headers) {
			end = headers[index+1][0]
		}
		if header[4] >= 0 {
			selection.optional = append(selection.optional, text[header[4]:header[5]])
			continue
		}
		for _, key := range tableKey.FindAllStringSubmatch(text[header[1]:end], -1) {
			selection.skills = append(selection.skills, key[1])
		}
	}
	if !slices.Equal(slices.Sorted(maps.Keys(table(data, "skills"))), slices.Sorted(slices.Values(selection.skills))) ||
		!slices.Equal(slices.Sorted(maps.Keys(table(data, "optional"))), slices.Sorted(slices.Values(selection.optional))) {
		t.Fatal("skills/selection.toml: its tables are not in the one form this reader reads")
	}
	return selection
}
