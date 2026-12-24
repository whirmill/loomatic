package repo

// The port of test_skill_sizes.py (#312): every managed skill stays under one shared size tripwire, and each harness
// under a description budget. The installed skills are what the Go installer installs into a temporary home (the
// harness components, engram-memory and orchestration; with the opt-in components that carry a skill for the worst
// case), read from each harness's native skill roots.

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

const (
	// skillLimit is a coarse tripwire with headroom, not a per-skill squeeze: past the limit, move mechanics into a
	// script's help or a references/ file before raising it.
	skillLimit = 10 * 1024
	// orchestrationLimit is the orchestration skill's own, tighter bound: the procedure only.
	orchestrationLimit = 8 * 1024
)

var (
	// descriptionBudgets are UTF-8 bytes of the description values every session of a harness loads, 15% over the sum
	// measured on 2026-12-04. Shorten a description before raising a budget.
	descriptionBudgets = map[string]int{"claude": 3015, "codex": 3015, "pi": 3015, "antigravity": 3015}
	// skillRoots are the native skill roots each harness reads in every session; ~/.agents/skills is discovered
	// natively by Pi, Codex and Antigravity.
	skillRoots = map[string][]string{
		"claude":      {".claude/skills"},
		"codex":       {".codex/skills", ".agents/skills"},
		"pi":          {".pi/agent/skills", ".pi/agent/packages", ".agents/skills"},
		"antigravity": {".gemini/config/skills", ".agents/skills"},
	}
	descriptionLine = regexp.MustCompile(`(?m)^description:[ \t]*(.*)$`)
	installedHomes  sync.Map // bool (with every optional skill) -> *installedHome
)

type installedHome struct {
	once sync.Once
	home string
	err  string
}

// optionalSkillComponents is the components of the selection's optional skills.
func optionalSkillComponents(t *testing.T) []string {
	var found []string
	for _, entry := range table(tomlMap(t, "skills/selection.toml"), "optional") {
		found = append(found, entry.(map[string]any)["component"].(string))
	}
	slices.Sort(found)
	return slices.Compact(found)
}

// skillHome is a temporary home the Go installer installed the harnesses' skills into (configuration only), once per
// test binary for each case.
func skillHome(t *testing.T, everyOptional bool) string {
	t.Helper()
	value, _ := installedHomes.LoadOrStore(everyOptional, &installedHome{})
	entry := value.(*installedHome)
	entry.once.Do(func() {
		home := filepath.Join(gokitRunHome(t), fmt.Sprintf("skills-home-%v", everyOptional))
		components := []string{"claude", "codex", "pi", "antigravity", "engram-memory", "orchestration"}
		if everyOptional {
			components = append(components, optionalSkillComponents(t)...)
			// A configuration-only install runs no dependencies component's packages: its marker says the home has
			// it, as an explicit install leaves it.
			for _, name := range optionalSkillComponents(t) {
				if table(tomlMap(t, "installer/manifest.toml"), "components", name)["kind"] == "dependencies" {
					writeFile(t, filepath.Join(home, ".local/state/loomatic", name+".installed"),
						name+" installed by loomatic bootstrap\n")
				}
			}
		}
		providePinnedGo(t, home)
		result := runSync(t, home, nil, "install", "--yes", "--skip-dependency-install", "--components",
			strings.Join(components, ","), "--home", home)
		if result.code != 0 {
			entry.err = fmt.Sprintf("install: exit %d:\n%s%s", result.code, tail(result.stdout, 3000), tail(result.stderr, 3000))
		}
		entry.home = home
	})
	if entry.err != "" {
		t.Fatal(entry.err)
	}
	return entry.home
}

// gokitRunHome is the run's temporary home (gokit.Main's, removed at its end).
func gokitRunHome(t *testing.T) string {
	if value := os.Getenv(gokit.TestHome); value != "" {
		return value
	}
	return gokit.Home(t)
}

// installedSkills is, per harness, the installed SKILL.md files of its native roots by their path in the home.
func installedSkills(t *testing.T, home string) map[string][]string {
	found := map[string][]string{}
	for harness, roots := range skillRoots {
		for _, root := range roots {
			if !isDir(filepath.Join(home, root)) {
				continue
			}
			for _, path := range walkFiles(t, filepath.Join(home, root), nil) {
				if filepath.Base(path) == "SKILL.md" {
					found[harness] = append(found[harness], path)
				}
			}
		}
	}
	return found
}

func skillName(path string) string { return filepath.Base(filepath.Dir(path)) }

// skillDescription is the single-line frontmatter description; a folded or multi-line value fails.
func skillDescription(text, origin string) (string, error) {
	if !strings.HasPrefix(text, "---\n") {
		return "", fmt.Errorf("%s: missing frontmatter", origin)
	}
	end := strings.Index(text[4:], "\n---\n")
	if end < 0 {
		return "", fmt.Errorf("%s: missing frontmatter", origin)
	}
	match := descriptionLine.FindStringSubmatch(text[4 : 4+end])
	if match == nil || slices.Contains([]string{"", ">", "|", ">-", "|-"}, strings.TrimSpace(match[1])) {
		return "", errors.New(origin + ": description must be one non-empty line")
	}
	return strings.Trim(strings.TrimSpace(match[1]), `"'`), nil
}

func descriptionSizes(t *testing.T, skills []string) map[string]int {
	sizes := map[string]int{}
	for _, path := range skills {
		description, err := skillDescription(readFile(t, path), path)
		if err != nil {
			t.Fatal(err)
		}
		sizes[skillName(path)] = len(description)
	}
	return sizes
}

func budgetFailure(harness string, sizes map[string]int, budget int) string {
	total := 0
	for _, size := range sizes {
		total += size
	}
	if total <= budget {
		return ""
	}
	names := slices.SortedFunc(maps.Keys(sizes), func(a, b string) int {
		if sizes[a] != sizes[b] {
			return sizes[b] - sizes[a]
		}
		return strings.Compare(a, b)
	})
	var largest []string
	for _, name := range names[:min(5, len(names))] {
		largest = append(largest, fmt.Sprintf("%s %d B", name, sizes[name]))
	}
	return fmt.Sprintf("%s skill descriptions total %d B over the %d B budget; largest: %s. Shorten a description "+
		"before raising the budget.", harness, total, budget, strings.Join(largest, ", "))
}

func TestEveryManagedSkillIsUnderTheLimit(t *testing.T) {
	root := repoRoot(t)
	skills := append(glob(t, root, "skills/*/SKILL.md"), glob(t, root, ".agents/skills/*/SKILL.md")...)
	if len(skills) <= 10 {
		t.Fatalf("only %d skills", len(skills))
	}
	for _, skill := range skills {
		if size := len(readFile(t, skill)); size >= skillLimit {
			t.Errorf("%s: %d B", rel(t, root, skill), size)
		}
	}
}

func TestTheOrchestrationSkillStaysUnder8KiB(t *testing.T) {
	// Every coordinator loads it whole; the mechanics live in docs/orchestration.md and `lane help` (#139).
	if size := len(readRepo(t, "skills/orchestration/SKILL.md")); size >= orchestrationLimit {
		t.Errorf("%d B", size)
	}
}

func TestTheOrchestrationSkillNamesTheAdvisorTopic(t *testing.T) {
	// The advisor's procedure is in `lane help advisor`: the skill's one pointer to it must not be trimmed away (#470).
	if !strings.Contains(readRepo(t, "skills/orchestration/SKILL.md"), "`lane help advisor`") {
		t.Error("the orchestration skill does not name `lane help advisor`")
	}
}

func TestEachHarnessDescriptionSumIsUnderItsBudget(t *testing.T) {
	skills := installedSkills(t, skillHome(t, false))
	if !slices.Equal(slices.Sorted(maps.Keys(skills)), slices.Sorted(maps.Keys(descriptionBudgets))) {
		t.Fatalf("harnesses with skills: %v", slices.Sorted(maps.Keys(skills)))
	}
	for harness, budget := range descriptionBudgets {
		names := map[string]bool{}
		for _, path := range skills[harness] {
			names[skillName(path)] = true
		}
		// The sets the bootstrap installs: a lost source would shrink the sum silently.
		for _, name := range []string{"implementation", "orchestration", "engram-memory"} {
			if !names[name] {
				t.Errorf("%s does not install %s", harness, name)
			}
		}
		if failure := budgetFailure(harness, descriptionSizes(t, skills[harness]), budget); failure != "" {
			t.Error(failure)
		}
	}
}

// TestTheDescriptionSumsPerHarness reports the current sums (test_skill_sizes.py's --report): `go test -v -run
// TestTheDescriptionSumsPerHarness ./tests/repo` logs each harness's default sum against its budget, the sum with every
// optional skill, and each description's size, largest first. Its budgets are the tests above's.
func TestTheDescriptionSumsPerHarness(t *testing.T) {
	optional := loadSkillSelection(t, repoRoot(t)).optional
	defaults, every := installedSkills(t, skillHome(t, false)), installedSkills(t, skillHome(t, true))
	for _, harness := range slices.Sorted(maps.Keys(descriptionBudgets)) {
		sizes, all := descriptionSizes(t, defaults[harness]), descriptionSizes(t, every[harness])
		sum := func(sizes map[string]int) (total int) {
			for _, size := range sizes {
				total += size
			}
			return total
		}
		report := []string{fmt.Sprintf("%s: %d skills, %d B (budget %d B); with every optional skill %d B", harness,
			len(sizes), sum(sizes), descriptionBudgets[harness], sum(all))}
		names := slices.SortedFunc(maps.Keys(all), func(a, b string) int {
			if all[a] != all[b] {
				return all[b] - all[a]
			}
			return strings.Compare(a, b)
		})
		for _, name := range names {
			suffix := ""
			if slices.Contains(optional, name) {
				suffix = " (optional)"
			}
			report = append(report, fmt.Sprintf("  %5d %s%s", all[name], name, suffix))
		}
		t.Log("\n" + strings.Join(report, "\n"))
	}
}

func TestEveryHarnessInstallsTheSameDefaultSelection(t *testing.T) {
	selection := loadSkillSelection(t, repoRoot(t))
	for harness, paths := range installedSkills(t, skillHome(t, false)) {
		names := map[string]bool{}
		for _, path := range paths {
			names[skillName(path)] = true
		}
		for _, name := range selection.skills {
			if !names[name] {
				t.Errorf("%s lacks %s", harness, name)
			}
		}
		for _, name := range selection.optional {
			if names[name] {
				t.Errorf("%s installs the optional %s on a home without its component", harness, name)
			}
		}
	}
}

func TestEveryOptionalSkillInstalledStillFitsEachBudget(t *testing.T) {
	// The worst case: a home with every opt-in component that carries a skill.
	optional := loadSkillSelection(t, repoRoot(t)).optional
	skills := installedSkills(t, skillHome(t, true))
	for harness, budget := range descriptionBudgets {
		names := map[string]bool{}
		for _, path := range skills[harness] {
			names[skillName(path)] = true
		}
		for _, name := range optional {
			if !names[name] {
				t.Errorf("%s lacks the optional %s", harness, name)
			}
		}
		if failure := budgetFailure(harness, descriptionSizes(t, skills[harness]), budget); failure != "" {
			t.Error(failure)
		}
	}
}

func TestFailureNamesTheLargestDescriptions(t *testing.T) {
	message := budgetFailure("claude", map[string]int{"small": 10, "large": 90, "middle": 50}, 100)
	if !strings.Contains(message, "150 B over the 100 B budget") || !strings.Contains(message, "largest: large 90 B, middle 50 B, small 10 B") {
		t.Errorf("%q", message)
	}
	if message := budgetFailure("claude", map[string]int{"small": 10}, 100); message != "" {
		t.Errorf("%q", message)
	}
}

func TestDescriptionReadsOneLineAndRejectsBlockScalars(t *testing.T) {
	if got, err := skillDescription("---\nname: x\ndescription: \"Quoted text.\"\n---\nbody\n", "x"); err != nil || got != "Quoted text." {
		t.Errorf("%q, %v", got, err)
	}
	if _, err := skillDescription("---\nname: x\ndescription: >\n  folded\n---\nbody\n", "x"); err == nil {
		t.Error("a folded description is accepted")
	}
}

func TestNoHarnessInstallsDuplicateSkillNamesAcrossItsNativeRoots(t *testing.T) {
	// agy natively scans ~/.agents/skills, so antigravity's native roots include .agents/skills and no harness may
	// install the same skill name into two native roots.
	if !slices.Contains(skillRoots["antigravity"], ".agents/skills") {
		t.Fatal("antigravity's roots lack .agents/skills")
	}
	for harness, paths := range installedSkills(t, skillHome(t, true)) {
		seen := map[string][]string{}
		for _, path := range paths {
			seen[skillName(path)] = append(seen[skillName(path)], path)
		}
		for name, found := range seen {
			if len(found) > 1 {
				t.Errorf("%s installs %s in several native roots: %v", harness, name, found)
			}
		}
	}
}
