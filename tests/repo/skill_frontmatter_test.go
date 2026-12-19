package repo

// The port of test_skill_frontmatter.py (#312): every shipped SKILL.md has strict single-line YAML frontmatter that
// every harness parses identically.

import (
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var (
	frontmatterField         = regexp.MustCompile(`^([A-Za-z0-9_-]+):(?:[ \t]+(.*)|[ \t]*)$`)
	frontmatterInlineComment = regexp.MustCompile(`[ \t]#`)
	// YAML 1.2 indicator characters that cannot begin an unquoted plain scalar (quotes and block scalars handled
	// separately).
	plainForbiddenLeading      = ",[]{}#&*!%@`"
	stringOnlyForbiddenLeading = "?:-~"
	yamlNonStringLiterals      = []string{"~", "null", "Null", "NULL", "true", "True", "TRUE", "false", "False", "FALSE"}
	simpleEscapes              = map[byte]string{'0': "\x00", 'a': "\a", 'b': "\b", 't': "\t", '\t': "\t", 'n': "\n",
		'v': "\v", 'f': "\f", 'r': "\r", 'e': "\x1b", ' ': " ", '"': `"`, '/': "/", '\\': `\`, 'N': "\u0085",
		'_': " ", 'L': " ", 'P': " "}
	hexEscapes = map[byte]int{'x': 2, 'u': 4, 'U': 8}
)

// shippedSkills is every shipped SKILL.md: the shared skills, the Pi packages' and every selected one.
func shippedSkills(t *testing.T, root string) []string {
	found := append(glob(t, root, "skills/*/SKILL.md"), glob(t, root, "pi-packages/*/skills/*/SKILL.md")...)
	for _, name := range loadSkillSelection(t, root).every() {
		found = append(found, filepath.Join(root, "skills", name, "SKILL.md"))
	}
	slices.Sort(found)
	return slices.Compact(found)
}

func parseDoubleQuoted(raw, key, location string) (string, error) {
	var out strings.Builder
	for index := 1; index < len(raw); index++ {
		char := raw[index]
		switch char {
		case '"':
			if rest := strings.Trim(raw[index+1:], " \t"); rest != "" {
				return "", fmt.Errorf("%s: unexpected content after closing quote for '%s': %q", location, key, rest)
			}
			return out.String(), nil
		case '\\':
			index++
			if index >= len(raw) {
				return "", fmt.Errorf("%s: trailing backslash in double-quoted value for '%s'", location, key)
			}
			escape := raw[index]
			if text, ok := simpleEscapes[escape]; ok {
				out.WriteString(text)
			} else if width, ok := hexEscapes[escape]; ok {
				digits := raw[index+1 : min(index+1+width, len(raw))]
				code, err := strconv.ParseUint(digits, 16, 32)
				if len(digits) != width || err != nil || strings.ContainsAny(digits, "+-_") {
					return "", fmt.Errorf("%s: invalid \\%c escape in double-quoted value for '%s'", location, escape, key)
				}
				out.WriteRune(rune(code))
				index += width
			} else {
				return "", fmt.Errorf("%s: invalid escape '\\%c' in double-quoted value for '%s'", location, escape, key)
			}
		default:
			out.WriteByte(char)
		}
	}
	return "", fmt.Errorf("%s: unterminated double-quoted value for '%s'", location, key)
}

func parseSingleQuoted(raw, key, location string) (string, error) {
	var out strings.Builder
	for index := 1; index < len(raw); index++ {
		if raw[index] != '\'' {
			out.WriteByte(raw[index])
			continue
		}
		if index+1 < len(raw) && raw[index+1] == '\'' {
			out.WriteByte('\'')
			index++
			continue
		}
		if rest := strings.Trim(raw[index+1:], " \t"); rest != "" {
			return "", fmt.Errorf("%s: unexpected content after closing single quote for '%s': %q", location, key, rest)
		}
		return out.String(), nil
	}
	return "", fmt.Errorf("%s: unterminated single-quoted value for '%s'", location, key)
}

// parseScalar parses one single-line YAML scalar (plain, single-quoted or double-quoted) strictly.
func parseScalar(raw, key, location string) (string, error) {
	if raw == "" {
		return "", fmt.Errorf("%s: empty value for '%s'", location, key)
	}
	switch first := raw[0]; {
	case first == '"':
		return parseDoubleQuoted(raw, key, location)
	case first == '\'':
		return parseSingleQuoted(raw, key, location)
	case first == '|' || first == '>':
		return "", fmt.Errorf("%s: block scalar ('%c') is not allowed for '%s'", location, first, key)
	case strings.IndexByte(plainForbiddenLeading, first) >= 0:
		return "", fmt.Errorf("%s: unquoted '%s' starts with YAML special character '%c'", location, key, first)
	case strings.IndexByte("?:-", first) >= 0 && (len(raw) == 1 || raw[1] == ' ' || raw[1] == '\t'):
		return "", fmt.Errorf("%s: unquoted '%s' starts with YAML indicator %q", location, key, raw[:min(2, len(raw))])
	}
	if key == "name" || key == "description" {
		if strings.IndexByte(stringOnlyForbiddenLeading, raw[0]) >= 0 {
			return "", fmt.Errorf("%s: unquoted '%s' starts with special character '%c'", location, key, raw[0])
		}
		if slices.Contains(yamlNonStringLiterals, raw) {
			return "", fmt.Errorf("%s: unquoted '%s' parses as YAML non-string literal '%s'; quote or reword", location, key, raw)
		}
	}
	if strings.Contains(raw, ": ") || strings.Contains(raw, ":\t") || strings.HasSuffix(raw, ":") {
		return "", fmt.Errorf("%s: unquoted '%s' contains ': ' or trailing ':' (invalid plain YAML scalar; quote or reword)", location, key)
	}
	if frontmatterInlineComment.MatchString(raw) {
		return "", fmt.Errorf("%s: unquoted '%s' contains whitespace followed by '#' (starts a YAML comment and truncates it)", location, key)
	}
	return raw, nil
}

// frontmatterErrors is every frontmatter error of a SKILL.md document (none when it is valid).
func frontmatterErrors(text, expectedName, source string) []string {
	lines := splitLines(text)
	if len(lines) == 0 || lines[0] != "---" {
		return []string{source + ":1: missing opening '---' frontmatter delimiter"}
	}
	end := slices.Index(lines[1:], "---")
	if end < 0 {
		return []string{source + ": missing closing '---' frontmatter delimiter"}
	}
	end++
	var errors []string
	seen := map[string]bool{}
	fields := map[string]string{}
	for index, line := range lines[1:end] {
		number := index + 2
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimLeft(line, " \t\n\r\v\f"), "#") {
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			errors = append(errors, fmt.Sprintf("%s:%d: unexpected indented line in frontmatter (multi-line values are not allowed)", source, number))
			continue
		}
		match := frontmatterField.FindStringSubmatch(line)
		if match == nil {
			errors = append(errors, fmt.Sprintf("%s:%d: invalid frontmatter mapping line: %q", source, number, line))
			continue
		}
		key, raw := match[1], strings.Trim(match[2], " \t")
		if seen[key] {
			errors = append(errors, fmt.Sprintf("%s:%d: duplicate frontmatter key '%s'", source, number, key))
			continue
		}
		seen[key] = true
		value, err := parseScalar(raw, key, fmt.Sprintf("%s:%d", source, number))
		if err != nil {
			errors = append(errors, err.Error())
			continue
		}
		fields[key] = value
	}
	if !seen["name"] {
		errors = append(errors, source+": missing required frontmatter key 'name'")
	} else if name, ok := fields["name"]; ok {
		if strings.TrimSpace(name) == "" {
			errors = append(errors, source+": frontmatter 'name' must be non-empty")
		} else if name != expectedName {
			errors = append(errors, fmt.Sprintf("%s: frontmatter 'name' ('%s') must match directory name '%s'", source, name, expectedName))
		}
	}
	if !seen["description"] {
		errors = append(errors, source+": missing required frontmatter key 'description'")
	} else if description, ok := fields["description"]; ok && strings.TrimSpace(description) == "" {
		errors = append(errors, source+": frontmatter 'description' must be non-empty")
	}
	return errors
}

func TestEveryShippedSkillHasValidFrontmatter(t *testing.T) {
	root := repoRoot(t)
	skills := shippedSkills(t, root)
	relatives := map[string]bool{}
	for _, skill := range skills {
		relatives[rel(t, root, skill)] = true
	}
	expected := []string{"skills/security-audit/SKILL.md", "skills/orchestration/SKILL.md",
		"skills/engram-memory/SKILL.md"} // the Pi package installs it from here (#174)
	for _, name := range loadSkillSelection(t, root).every() {
		expected = append(expected, "skills/"+name+"/SKILL.md")
	}
	for _, skill := range expected {
		if !relatives[skill] {
			t.Errorf("%s is not shipped", skill)
		}
	}
	for _, skill := range skills {
		relative := rel(t, root, skill)
		if !isFile(skill) {
			t.Errorf("Missing shipped skill file: %s", relative)
			continue
		}
		if errors := frontmatterErrors(readFile(t, skill), filepath.Base(filepath.Dir(skill)), relative); len(errors) > 0 {
			t.Errorf("%s", strings.Join(errors, "\n"))
		}
	}
}

func TestRejectsUnquotedColonSpaceTrailingColonAndInlineComment(t *testing.T) {
	for _, text := range []string{
		"---\nname: demo\ndescription: Threat modeling: auth/session\n---\nbody\n",
		"---\nname: demo\ndescription: Threat modeling:\tauth/session\n---\nbody\n",
		"---\nname: demo\ndescription: Ends with a colon:\n---\nbody\n",
		"---\nname: demo\ndescription: Fixes #39 in parser\n---\nbody\n",
		"---\nname: demo: extra\ndescription: Valid.\n---\nbody\n",
		"---\nname: demo\ndescription: Valid.\ncompatibility: Note: requires foo\n---\nbody\n",
	} {
		if len(frontmatterErrors(text, "demo", "skills/demo/SKILL.md")) == 0 {
			t.Errorf("expected a frontmatter error for %q", text)
		}
	}
	valid := "---\nname: demo\ndescription: Uses https://example.com, v1:2, C# and user's repo.\n" +
		"disable-model-invocation: true\n---\nbody\n"
	if errors := frontmatterErrors(valid, "demo", "skills/demo/SKILL.md"); len(errors) > 0 {
		t.Errorf("%v", errors)
	}
}

func TestRejectsLeadingSpecialCharactersBlockScalarsAndNonStrings(t *testing.T) {
	for _, value := range []string{"[bracketed]", "{mapped: yes}", ",comma", "#comment", "&anchor text", "*alias",
		"!tag text", "| literal", "> folded", "%directive", "@reserved", "`backtick", "- bullet", "-hyphen",
		"? question", ":colon", "~", "~tilde", "null", "true", "false"} {
		text := "---\nname: demo\ndescription: " + value + "\n---\nbody\n"
		if len(frontmatterErrors(text, "demo", "skills/demo/SKILL.md")) == 0 {
			t.Errorf("expected a rejection for description %q", value)
		}
	}
	for _, name := range []string{"*demo", "@demo", "[demo]", "-demo", "null"} {
		text := "---\nname: " + name + "\ndescription: Valid description.\n---\nbody\n"
		if len(frontmatterErrors(text, name, "skills/demo/SKILL.md")) == 0 {
			t.Errorf("expected a rejection for name %q", name)
		}
	}
	indented := "---\nname: demo\ndescription: First line\n  continuation\n---\nbody\n"
	if len(frontmatterErrors(indented, "demo", "skills/demo/SKILL.md")) == 0 {
		t.Error("an indented continuation is accepted")
	}
}

func TestAcceptsQuotedScalarsAndRejectsMalformedQuotes(t *testing.T) {
	for _, text := range []string{
		"---\nname: \"demo\"\ndescription: \"Threat modeling: auth/session #1 (\\\"strict\\\")\"\n---\nbody\n",
		"---\nname: 'demo'\ndescription: 'Threat modeling: user''s auth/session #1'\n---\nbody\n",
	} {
		if errors := frontmatterErrors(text, "demo", "skills/demo/SKILL.md"); len(errors) > 0 {
			t.Errorf("%q: %v", text, errors)
		}
	}
	for _, text := range []string{
		"---\nname: demo\ndescription: \"unterminated\n---\nbody\n",
		"---\nname: demo\ndescription: 'unterminated\n---\nbody\n",
		"---\nname: demo\ndescription: \"closed\" trailing\n---\nbody\n",
		"---\nname: demo\ndescription: 'user's skill'\n---\nbody\n",
		"---\nname: demo\ndescription: \"bad \\q escape\"\n---\nbody\n",
		"---\nname: demo\ndescription: \"   \"\n---\nbody\n",
	} {
		if len(frontmatterErrors(text, "demo", "skills/demo/SKILL.md")) == 0 {
			t.Errorf("expected an error for %q", text)
		}
	}
}

func TestRequiresMatchingNameNonEmptyDescriptionAndValidFraming(t *testing.T) {
	for _, text := range []string{
		"name: demo\ndescription: Missing opening fence.\n---\n",
		"---\nname: demo\ndescription: Missing closing fence.\n",
		"---\nname: other\ndescription: Mismatched name.\n---\n",
		"---\ndescription: Missing name.\n---\n",
		"---\nname: demo\n---\n",
		"---\nname: demo\ndescription:\n---\n",
		"---\nname:demo\ndescription: Missing space after colon.\n---\n",
		"---\nname: demo\ndescription: First.\ndescription: Duplicate.\n---\n",
	} {
		if len(frontmatterErrors(text, "demo", "skills/demo/SKILL.md")) == 0 {
			t.Errorf("expected an error for %q", text)
		}
	}
}
