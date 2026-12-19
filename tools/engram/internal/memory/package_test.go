package memory

// tools/engram/tests/test_pi_engram_memory.py (MemoryPackageTests), part 1: the CLI over the fixture core.

import (
	"path/filepath"
	"strings"
	"testing"
)

// pkg is the MemoryPackageTests world: repositories a and b, the memory home not yet created.
type pkg struct {
	*kit
	a, b string
}

func newPkg(t *testing.T) *pkg {
	t.Helper()
	k := newKit(t)
	return &pkg{kit: k, a: k.repo("repo-a"), b: k.repo("repo-b")}
}

func (p *pkg) installFixture() { p.fakeInstall(p.root, "fixture") }

// save is the suite's save helper (title, text, scope, extra options as name/value pairs).
func (p *pkg) save(cwd, title, text, scope string, success bool, extra ...string) m {
	p.t.Helper()
	topic := "fixture/topic"
	var options []string
	for index := 0; index+1 < len(extra); index += 2 {
		if extra[index] == "topic" {
			topic = extra[index+1]
			continue
		}
		options = append(options, "--"+strings.ReplaceAll(extra[index], "_", "-"), extra[index+1])
	}
	args := append([]string{"save", "--title", title, "--topic", topic, "--evidence", "Explicit synthetic user request",
		"--type", "decision", "--confirm", "--scope", scope}, options...)
	return p.invoke(cwd, text, success, args...)
}

func errorOf(value m) string { return str2(value["error"]) }

// test_save_body_errors_name_stdin_and_sizes
func TestSaveBodyErrorsNameStdinAndSizes(t *testing.T) {
	p := newPkg(t)
	p.installFixture()
	args := []string{"save", "--title", "fixture", "--topic", "fixture/topic", "--evidence", "Synthetic request"}
	for _, confirm := range [][]string{{}, {"--confirm"}} {
		message := errorOf(p.invoke(p.a, "", false, append(append([]string{}, args...), confirm...)...))
		if !contains(message, "Missing note text", "--evidence is only its source") {
			t.Fatalf("empty body: %q", message)
		}
	}
	confirmed := append(append([]string{}, args...), "--confirm")
	if message := errorOf(p.invoke(p.a, strings.Repeat("x", 4001), false, confirmed...)); !strings.Contains(message, "got 4001 bytes") {
		t.Fatalf("oversized: %q", message)
	}
	note := filepath.Join(p.base, "note.txt")
	write(t, note, "note from file")
	if result := p.invoke(p.a, "", true, append(confirmed, "--text-file", note)...); !strings.Contains(str2(result["result"]), "Memory saved") {
		t.Fatalf("text file: %v", result)
	}
	dash := []string{"save", "--title", "fixture dash", "--topic", "fixture/dash", "--evidence", "Synthetic request", "--confirm",
		"--text-file", "-"}
	if result := p.invoke(p.a, "note from stdin dash", true, dash...); !strings.Contains(str2(result["result"]), "Memory saved") {
		t.Fatalf("dash: %v", result)
	}
	missing := errorOf(p.invoke(p.a, "", false, append(confirmed, "--text-file", filepath.Join(p.base, "missing.txt"))...))
	if !strings.Contains(missing, "Cannot read --text-file") {
		t.Fatalf("missing file: %q", missing)
	}
	help := p.run(p.a, "", "save", "--help").stdout
	if !strings.Contains(help, "read from stdin") || !strings.Contains(strings.Join(strings.Fields(help), " "), "not the note body") {
		t.Fatalf("help: %s", help)
	}
}

// test_non_git_and_unregistered_operations_have_no_side_effect
func TestNonGitAndUnregisteredOperationsHaveNoSideEffect(t *testing.T) {
	p := newPkg(t)
	status := p.invoke(p.base, "", true, "status")
	if status["enabled"] != false || status["repository"] != nil {
		t.Fatalf("status: %v", status)
	}
	for _, command := range [][]string{{"search", "test"}, {"context"}, {"read", "personal:1"}, {"enable", "--confirm"}} {
		p.invoke(p.base, "", false, command...)
	}
	write(t, filepath.Join(p.a, ".engram/config.json"), `{"enabled":true}`)
	p.invoke(p.a, "", false, "search", "test")
	p.invoke(p.a, "", false, "enable")
	if exists(p.root) {
		t.Fatal("the memory home was created")
	}
}

// test_on_by_default_silent_outside_git_before_install_and_when_disabled
func TestOnByDefaultSilentOutsideGitBeforeInstallAndWhenDisabled(t *testing.T) {
	p := newPkg(t)
	for _, cwd := range []string{p.base, p.a} {
		if value := p.invoke(cwd, "", true, "recall"); len(value) != 1 || value["enabled"] != false {
			t.Fatalf("recall in %s: %v", cwd, value)
		}
		if value := p.invoke(cwd, "## Goal\nx", true, "checkpoint"); len(value) != 1 || value["enabled"] != false {
			t.Fatalf("checkpoint in %s: %v", cwd, value)
		}
	}
	if exists(p.root) {
		t.Fatal("the memory home was created")
	}
	p.installFixture()
	if value := p.invoke(p.base, "", true, "recall"); value["enabled"] != false {
		t.Fatalf("recall outside Git: %v", value)
	}
	if p.invoke(p.a, "", true, "status")["enabled"] != true || p.invoke(p.a, "", true, "recall")["enabled"] != true {
		t.Fatal("memory is not on by default")
	}
	p.invoke(p.a, "", true, "disable", "--confirm")
	if value := p.invoke(p.a, "", true, "recall"); len(value) != 1 || value["enabled"] != false {
		t.Fatalf("recall disabled: %v", value)
	}
	if value := p.invoke(p.a, "## Goal\nx", true, "checkpoint"); len(value) != 1 || value["enabled"] != false {
		t.Fatalf("checkpoint disabled: %v", value)
	}
	p.invoke(p.a, "", false, "search", "x")
	if p.invoke(p.b, "", true, "recall")["enabled"] != true { // opt-out is per repository
		t.Fatal("disabling one repository disabled another")
	}
}

// test_recall_context_is_protocol_plus_digest_or_empty_fallback
func TestRecallContextIsProtocolPlusDigestOrEmptyFallback(t *testing.T) {
	p := newPkg(t)
	p.installFixture()
	empty := p.invoke(p.a, "", true, "recall")
	if strings.Split(Protocol, "\n")[0] != "Engram project memory is active here (rules: skill `engram-memory`)." ||
		!contains(Protocol, "run `loomem search \"<terms>\"`", "save it to project scope without being asked.",
			"- Verify the paths, commands and state a note names before relying on it.") || strings.Contains(Protocol, "pi-memory") ||
		strings.Contains(Protocol, "agent-memory") {
		t.Fatalf("protocol: %s", Protocol)
	}
	if empty["notes"] != 0.0 || empty["text"] != "" || empty["context"] != Protocol+"\n\nNo notes saved yet for this repository." ||
		EmptyRecall != "No notes saved yet for this repository." {
		t.Fatalf("empty recall: %v", empty)
	}
	p.save(p.a, "context fact", "context marker", "project", true, "topic", "context/fact")
	result := p.invoke(p.a, "", true, "recall")
	if !strings.Contains(result["text"].(string), "context fact (project:1") ||
		result["context"] != Protocol+"\n\n"+strings.TrimSpace(result["text"].(string)) {
		t.Fatalf("recall: %v", result)
	}
}

// test_errors_name_the_agent_memory_command, the command loomem since #334 (no former name)
func TestErrorsNameTheLoomemCommand(t *testing.T) {
	p := newPkg(t)
	if message := errorOf(p.invoke(p.a, "", false, "search", "x")); !strings.Contains(message, "`loomem install`") {
		t.Fatalf("not installed: %q", message)
	}
	p.installFixture()
	p.invoke(p.a, "", true, "disable", "--confirm")
	message := errorOf(p.invoke(p.a, "", false, "search", "x"))
	if !strings.Contains(message, "`loomem enable --confirm`") || strings.Contains(message, "pi-memory") ||
		strings.Contains(message, "agent-memory") {
		t.Fatalf("disabled: %q", message)
	}
}

// test_checkpoint_condenses_redacts_and_upserts_per_branch
func TestCheckpointCondensesRedactsAndUpsertsPerBranch(t *testing.T) {
	p := newPkg(t)
	p.installFixture()
	p.invoke(p.a, "", true, "enable", "--confirm")
	p.git(p.a, "checkout", "-q", "-b", "Feat/Branch_X.1")
	summary := "## Goal\nShip the feature.\n\n## Key Decisions\n- Use native compaction.\n\n## Noise\n" +
		strings.Repeat("irrelevant ", 2000) + "\n\n## Next Steps\n1. token=abcdefgh12345678 then test\n" // gitleaks:allow (synthetic test value)
	first := p.invoke(p.a, summary, true, "checkpoint")
	if first["topic"] != "sessions/feat/branch_x-1" || first["replaced"] != false {
		t.Fatalf("first: %v", first)
	}
	if second := p.invoke(p.a, strings.Replace(summary, "Ship", "Finish", 1), true, "checkpoint"); second["replaced"] != true {
		t.Fatalf("second: %v", second)
	}
	note := p.invoke(p.a, "", true, "read", "--topic", "sessions/feat/branch_x-1")["observation"].(m)
	content := note["content"].(string)
	if note["type"] != "session_summary" || note["id"] != 2.0 {
		t.Fatalf("note: %v", note) // a new observation: an in-place update would not reach other machines
	}
	if !contains(content, "Finish the feature", "Use native compaction", "[redacted]") ||
		strings.Contains(content, "irrelevant") || strings.Contains(content, "abcdefgh12345678") ||
		len(content) > CheckpointLimit+400 {
		t.Fatalf("content: %q", content)
	}
	// Model-written checkpoints (Codex) use the short headings from the skill.
	p.invoke(p.a, "## Goal\nG\n\n## Decisions\nshort-decision\n\n## Constraints\nshort-constraint\n", true, "checkpoint")
	content = p.invoke(p.a, "", true, "read", "--topic", "sessions/feat/branch_x-1")["observation"].(m)["content"].(string)
	if !contains(content, "short-decision", "short-constraint") || strings.Contains(content, "Pi compaction") {
		t.Fatalf("short headings: %q", content)
	}
	p.invoke(p.a, "## Goal\n"+strings.Repeat("y", 50000), true, "checkpoint")
	content = p.invoke(p.a, "", true, "read", "--topic", "sessions/feat/branch_x-1")["observation"].(m)["content"].(string)
	if len(content) > CheckpointLimit+400 {
		t.Fatalf("long checkpoint: %d bytes", len(content))
	}
	// Ordinary saves cannot write into the reserved checkpoint namespace.
	p.save(p.a, "project fact", "project-only marker", "project", false, "topic", "sessions/feat/branch_x-1")
}

// test_registry_opt_out_and_personal_visibility
func TestRegistryOptOutAndPersonalVisibility(t *testing.T) {
	p := newPkg(t)
	p.installFixture()
	p.invoke(p.a, "", true, "enable", "--confirm")
	p.save(p.a, "project fact", "project-only marker", "project", true)
	p.save(p.a, "personal fact", "personal-only marker", "personal", true)
	text := str2(p.invoke(p.a, "", true, "search", "marker"))
	if !contains(text, "project-only marker", "personal-only marker") {
		t.Fatalf("search: %s", text)
	}
	if p.invoke(p.a, "", true, "read", "personal:1")["observation"].(m)["title"] != "personal fact" {
		t.Fatal("personal read")
	}
	other := str2(p.invoke(p.b, "", true, "search", "marker"))
	if strings.Contains(other, "project-only marker") || !strings.Contains(other, "personal-only marker") {
		t.Fatalf("other repository: %s", other)
	}
	p.invoke(p.b, "", false, "read", "project:1")
	p.invoke(p.a, "", true, "disable", "--confirm")
	p.invoke(p.a, "", false, "read", "personal:1")
	p.invoke(p.a, "", true, "enable", "--confirm")
	if p.invoke(p.a, "", true, "read", "project:1")["observation"].(m)["title"] != "project fact" {
		t.Fatal("project read")
	}
	personal := p.invoke(p.a, "", true, "read", "personal:1")["observation"].(m)["content"].(string)
	if strings.Contains(personal, p.a) || strings.Contains(personal, "Branch:") || strings.Contains(personal, "Repository:") {
		t.Fatalf("personal provenance: %q", personal)
	}
}
