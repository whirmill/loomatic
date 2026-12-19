package repo

// The port of test_bootstrap_docs.py (#312): the package-sources document and the installer name the same manual steps
// (stage 8f, #171): antidote's command, which the installer prints when ~/.antidote is not antidote at its pinned
// commit (app.AntidoteCommand, read from the Go installer's source), and the access-only section the profile's manual
// steps point at. A repository-level test: the installer's own suites read no doc.

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// documentedSection is the body of the heading section of doc, up to the next heading of its level or above.
func documentedSection(t *testing.T, doc, heading string) string {
	t.Helper()
	text := readFile(t, doc)
	match := regexp.MustCompile(`(?m)^(#{1,6}) ` + regexp.QuoteMeta(heading) + `$`).FindStringSubmatchIndex(text)
	if match == nil {
		t.Fatalf("%s has no %q section", rel(t, repoRoot(t), doc), heading)
	}
	following := text[match[1]:]
	level := match[3] - match[2]
	if end := regexp.MustCompile(`(?m)^#{1,` + strconv.Itoa(level) + `} `).FindStringIndex(following); end != nil {
		return following[:end[0]]
	}
	return following
}

func TestTheAntidoteSectionDocumentsTheCommandTheInstallerNames(t *testing.T) {
	doc := filepath.Join(repoRoot(t), "docs/package-sources.md")
	command, ok := loadGoPackage(t, "tools/installer/internal/app").returned(t, "AntidoteCommand").(string)
	if !ok || command == "" {
		t.Fatal("app.AntidoteCommand returns no string")
	}
	if !strings.Contains(documentedSection(t, doc, "antidote"), command) {
		t.Errorf("the antidote section does not document %q", command)
	}
	if strings.Contains(readFile(t, doc), "### antigen\n") {
		t.Error("the retired antigen section is back")
	}
}

var manualStep = regexp.MustCompile(`^docs/([^"]+\.md), "([^"]+)", step (\d+)$`)

func TestEachProfileManualStepNamesASectionAndStepOfTheDoc(t *testing.T) {
	root := repoRoot(t)
	count := 0
	for _, path := range glob(t, root, "installer/profiles/*.toml") {
		profile := tomlText(t, readFile(t, path), path)
		steps, _ := profile["manual"].([]map[string]any)
		for _, step := range steps {
			count++
			text, _ := step["step"].(string)
			match := manualStep.FindStringSubmatch(text)
			if match == nil {
				t.Errorf("%s: %q names no doc section step", filepath.Base(path), text)
				continue
			}
			doc := filepath.Join(root, "docs", match[1])
			if !isFile(doc) {
				t.Errorf("%s: %s is missing", filepath.Base(path), doc)
				continue
			}
			if !regexp.MustCompile(`(?m)^` + match[3] + `\. `).MatchString(documentedSection(t, doc, match[2])) {
				t.Errorf("%s: %q has no such step", filepath.Base(path), text)
			}
		}
	}
	if count == 0 {
		t.Fatal("no profile names a manual step")
	}
}
