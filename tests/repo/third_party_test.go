package repo

// The port of test_third_party.py (#312): every piece of third-party material carries its licence and notice. The
// shared skills adapted from upstream need their licence and NOTICE files and a THIRD_PARTY_NOTICES.md row; every file
// modified from an Apache-2.0 upstream carries a change notice in the file itself (section 4(b)).

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

const (
	thirdPartyNotices = "THIRD_PARTY_NOTICES.md"
	changeNotice      = "Modified by the Loomatic project (https://github.com/whirmill/loomatic)"
)

var (
	sharedNotices = [][]string{
		{"skills/frontend-design", "LICENSE.txt", "NOTICE"},
		{"skills/modern-python", "NOTICE"},
	}
	// sharedApacheModified are the shared files modified from an Apache-2.0 upstream.
	sharedApacheModified = []string{"skills/frontend-design/SKILL.md"}
)

// changeNoticeProblem is "" when path opens with a prominent change notice, else what is wrong: the notice is the
// first non-empty line after any YAML frontmatter or shebang, an HTML comment in Markdown or a # comment elsewhere,
// naming changeNotice.
func changeNoticeProblem(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return "unreadable: " + err.Error()
	}
	if !utf8.Valid(data) {
		return "unreadable: not UTF-8"
	}
	lines := splitLines(string(data))
	index := 0
	if len(lines) > 0 && lines[0] == "---" {
		closing := slices.Index(lines[1:], "---")
		if closing < 0 {
			return "unterminated YAML frontmatter"
		}
		index = closing + 2
	} else if len(lines) > 0 && strings.HasPrefix(lines[0], "#!") {
		index = 1
	}
	for index < len(lines) && strings.TrimSpace(lines[index]) == "" {
		index++
	}
	first := ""
	if index < len(lines) {
		first = lines[index]
	}
	if !(strings.HasPrefix(first, "<!--") || strings.HasPrefix(first, "#")) || !strings.Contains(first, changeNotice) {
		return "no '" + changeNotice + "' change notice at the top (Apache-2.0 section 4(b))"
	}
	return ""
}

// splitLines splits text into lines as Python's str.splitlines does for \n, \r\n and \r endings.
func splitLines(text string) []string {
	text = strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\r", "\n")
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

func thirdPartyProblems(root string) []string {
	path := filepath.Join(root, thirdPartyNotices)
	if !isFile(path) {
		return []string{thirdPartyNotices + " is missing"}
	}
	data, _ := os.ReadFile(path)
	var found []string
	for _, entry := range sharedNotices {
		directory := entry[0]
		for _, name := range entry[1:] {
			if !isFile(filepath.Join(root, directory, name)) {
				found = append(found, directory+"/"+name+" is missing")
			}
		}
		if !strings.Contains(string(data), "`"+directory+"/") {
			found = append(found, directory+": no row in "+thirdPartyNotices)
		}
	}
	for _, relative := range sharedApacheModified {
		if problem := changeNoticeProblem(filepath.Join(root, relative)); problem != "" {
			found = append(found, relative+": "+problem)
		}
	}
	return found
}

// thirdPartyCopy is a temporary root holding copies of the checked material.
func thirdPartyCopy(t *testing.T) string {
	root := t.TempDir()
	paths := append([]string{thirdPartyNotices}, sharedApacheModified...)
	for _, entry := range sharedNotices {
		for _, name := range entry[1:] {
			paths = append(paths, entry[0]+"/"+name)
		}
	}
	for _, relative := range paths {
		copyFile(t, filepath.Join(repoRoot(t), relative), filepath.Join(root, relative))
	}
	return root
}

func TestRepositoryThirdPartyMaterialIsComplete(t *testing.T) {
	if problems := thirdPartyProblems(repoRoot(t)); len(problems) > 0 {
		t.Errorf("%v", problems)
	}
}

func TestCopiedMaterialPasses(t *testing.T) {
	if problems := thirdPartyProblems(thirdPartyCopy(t)); len(problems) > 0 {
		t.Errorf("%v", problems)
	}
}

func TestMissingNoticesFile(t *testing.T) {
	root := thirdPartyCopy(t)
	if err := os.Remove(filepath.Join(root, thirdPartyNotices)); err != nil {
		t.Fatal(err)
	}
	if got := thirdPartyProblems(root); !slices.Equal(got, []string{thirdPartyNotices + " is missing"}) {
		t.Errorf("%v", got)
	}
}

func TestMissingLicenceOrNoticeFile(t *testing.T) {
	for _, entry := range sharedNotices {
		for _, name := range entry[1:] {
			relative := entry[0] + "/" + name
			root := thirdPartyCopy(t)
			if err := os.Remove(filepath.Join(root, relative)); err != nil {
				t.Fatal(err)
			}
			if got := thirdPartyProblems(root); !slices.Equal(got, []string{relative + " is missing"}) {
				t.Errorf("%s: %v", relative, got)
			}
		}
	}
}

func TestMissingNoticesRow(t *testing.T) {
	for _, entry := range sharedNotices {
		root := thirdPartyCopy(t)
		notices := filepath.Join(root, thirdPartyNotices)
		writeFile(t, notices, strings.ReplaceAll(readFile(t, notices), "`"+entry[0]+"/", "`elsewhere/"))
		if got := thirdPartyProblems(root); !slices.Equal(got, []string{entry[0] + ": no row in " + thirdPartyNotices}) {
			t.Errorf("%s: %v", entry[0], got)
		}
	}
}

func TestChangeNoticePlacement(t *testing.T) {
	for _, check := range []struct{ text, expected string }{
		{"---\nname: x\n---\n\n<!-- " + changeNotice + " -->\nbody\n", ""},
		{"#!/bin/sh\n# " + changeNotice + "\n", ""},
		{"# " + changeNotice + "\n", ""},
		{"---\nname: x\n", "unterminated YAML frontmatter"},
		{"---\nname: x\n---\nbody\n<!-- " + changeNotice + " -->\n", "change notice at the top"},
		{changeNotice + "\n", "change notice at the top"},
		{"", "change notice at the top"},
	} {
		path := filepath.Join(t.TempDir(), "SKILL.md")
		writeFile(t, path, check.text)
		problem := changeNoticeProblem(path)
		if (check.expected == "" && problem != "") || (check.expected != "" && !strings.Contains(problem, check.expected)) {
			t.Errorf("%q: %q, want %q", check.text, problem, check.expected)
		}
	}
}
