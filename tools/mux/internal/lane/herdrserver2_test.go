package lane

// FAKE_HERDR_SERVER's trust starts, waits, dialogs and keys (herdrserver_test.go holds the rest).

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func realPath(path string) string {
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	return path
}

// trustStart is agy 1.5.25 or Codex 0.174.0 starting: trusted by its session's flag (unless FAKE_*_IGNORE_*) or its
// saved settings, else on its trust dialog, the trusting option first and selected.
func (s *herdrServer) trustStart(start string) int {
	pane := s.pane(s.option("--pane"))
	home, _ := os.UserHomeDir()
	granted := map[string]bool{}
	if start == "agy-trust" {
		saved := map[string]any{}
		json.Unmarshal([]byte(fileText(filepath.Join(home, ".gemini/antigravity-cli/settings.json"))), &saved)
		for _, path := range stringsOf(saved["trustedWorkspaces"]) {
			granted[path] = true
		}
		if os.Getenv("FAKE_AGY_IGNORE_SETTINGS") == "" && s.has("--settings") {
			settings := map[string]any{}
			json.Unmarshal([]byte(s.option("--settings")), &settings)
			for _, path := range stringsOf(settings["trustedWorkspaces"]) {
				granted[path] = true
			}
		}
	} else {
		lines := strings.Split(fileText(filepath.Join(home, ".codex/config.toml")), "\n")
		for index, line := range lines[:max(0, len(lines)-1)] {
			if strings.HasPrefix(line, `[projects."`) && lines[index+1] == `trust_level = "trusted"` {
				granted[strings.TrimSuffix(strings.TrimPrefix(line, `[projects."`), `"]`)] = true
			}
		}
		harness := s.args[indexOf(s.args, "--")+1:]
		if os.Getenv("FAKE_CODEX_IGNORE_OVERRIDE") == "" {
			for index, word := range harness[:max(0, len(harness)-1)] {
				if word == "-c" && strings.HasPrefix(harness[index+1], "projects=") {
					for at, token := range strings.Split(harness[index+1], `"`) {
						if at%2 == 1 && token != "trusted" {
							granted[token] = true
						}
					}
				}
			}
		}
	}
	pane["agent"] = s.args[2]
	cwd, _ := pane["cwd"].(string)
	if granted[cwd] || granted[realPath(cwd)] {
		pane["status"] = "idle"
		return s.out(map[string]any{"agent": map[string]any{"name": s.args[2], "pane_id": pane["pane_id"]}})
	}
	pane["status"], pane["dialog"] = "blocked", 0.0
	if start == "agy-trust" {
		var cursor float64
		fmt.Sscan(orDefault(os.Getenv("FAKE_AGY_CURSOR"), "0"), &cursor)
		pane["dialog"], pane["agy"] = cursor, true
	} else {
		pane["codex"] = true
	}
	s.save()
	return s.fail("agent_not_ready")
}

func (s *herdrServer) wait() int {
	var pane map[string]any
	for _, candidate := range s.panes() {
		if agent, _ := candidate["agent"].(string); agent != "" && (s.args[2] == agent || s.args[2] == candidate["pane_id"]) {
			pane = candidate
			break
		}
	}
	if pane == nil {
		return s.fail("agent_not_found")
	}
	status, _ := pane["status"].(string)
	switch {
	case s.has("working"):
		return s.out(map[string]any{"agent": map[string]any{"agent_status": "working"}})
	case !s.has("idle"): // a result-file poll: it never blocks
		if os.Getenv("FAKE_SETTLES_TO") == "unknown" && status == "working" {
			pane["status"] = "unknown"
			s.save()
		}
		if os.Getenv("FAKE_RECORD_HOOK") == "file-wait:replace" && !exists(os.Getenv("FAKE_RESULT_PATH")) {
			s.mutateRecord("file-wait")
			os.WriteFile(os.Getenv("FAKE_RESULT_PATH"), []byte("RESULT: done\n"), 0o644)
		}
		return s.fail("timeout")
	case os.Getenv("FAKE_SETTLE") == "timeout" && status == "working":
		return s.fail("timeout")
	case status == "unknown" && !s.has("unknown"):
		if os.Getenv("FAKE_UNKNOWN_SETTLES") == "" {
			return s.fail("timeout")
		}
		pane["status"] = os.Getenv("FAKE_UNKNOWN_SETTLES")
		return s.out(map[string]any{"agent": map[string]any{"agent_status": pane["status"]}})
	case status == "blocked" && !s.has("blocked"):
		return s.fail("timeout")
	}
	s.mutateRecord("wait")
	if os.Getenv("FAKE_SETTLE") == "move" {
		pane["pane_id"] = "w2:p4"
	}
	if status == "working" {
		pane["status"] = orDefault(os.Getenv("FAKE_SETTLES_TO"), "idle")
	}
	return s.out(map[string]any{"agent": map[string]any{"agent_status": pane["status"]}})
}

func (s *herdrServer) dialogPane() map[string]any {
	for _, pane := range s.panes() {
		if _, ok := pane["dialog"]; ok {
			return pane
		}
	}
	return nil
}

func dialogAt(pane map[string]any) int {
	cursor, _ := pane["dialog"].(float64)
	return int(cursor)
}

func (s *herdrServer) printDialog(pane map[string]any) {
	cwd, _ := pane["cwd"].(string)
	var lines []string
	switch {
	case pyTruthy(pane["codex"]):
		lines = []string{"", "  Folder access", "  " + cwd, "",
			"  Trust this folder? Codex can read, edit, and run files here, subject to your", "  decision will be saved.", ""}
		for n, option := range []string{"1. Trust and continue", "2. Back to Agent Command Center"} {
			lines = append(lines, map[bool]string{true: "› ", false: "  "}[n == dialogAt(pane)]+option)
		}
		lines = append(lines, "", "  enter continue · esc back · ⌃c quit")
	case pyTruthy(pane["agy"]):
		lines = []string{" Accessing workspace:", " " + cwd, " Do you trust the contents of this project?",
			" Antigravity CLI requires permission to read, edit, and execute files here."}
		for n, option := range []string{"Yes, I trust this folder", "No, exit"} {
			lines = append(lines, map[bool]string{true: " > ", false: "   "}[n == dialogAt(pane)]+option)
		}
		lines = append(lines, "   ↑/↓ Navigate · enter Confirm", strings.Repeat(" ", 80)+"Gemini 4 Neon · low")
	case os.Getenv("FAKE_START") == "trust":
		if cwd == "" {
			cwd = "/somewhere"
		}
		lines = []string{"❯ claude --permission-mode bypassPermissions", strings.Repeat("─", 40), " Accessing workspace:",
			" " + cwd, " Quick safety check: Is this a project you created or one you trust? (Like your own " +
				"code, a well-known open source project, or work from your team).", " Security guide"}
		for n, option := range []string{"No, exit", "Yes, I trust this folder"} {
			lines = append(lines, map[bool]string{true: " ❯ ", false: "   "}[n == dialogAt(pane)]+option+strings.Repeat(" ", 30))
		}
		lines = append(lines, " Enter to confirm · Esc to cancel")
	default:
		lines = []string{" Do you want to use this API key?", " ❯ 1. Yes", "   2. No", " Enter to confirm · Esc to cancel"}
	}
	fmt.Println(strings.Join(lines, "\n"))
}

func (s *herdrServer) sendKeys() int {
	var pane map[string]any
	for _, candidate := range s.panes() {
		if candidate["agent"] == s.args[2] {
			pane = candidate
		}
	}
	home, _ := os.UserHomeDir()
	for _, key := range s.args[3:] {
		_, hasDialog := pane["dialog"]
		trusting := 1
		if pyTruthy(pane["agy"]) || pyTruthy(pane["codex"]) {
			trusting = 0
		}
		switch {
		case (key == "down" || key == "up") && os.Getenv("FAKE_STUCK") == "":
			step := -1
			if key == "down" {
				step = 1
			}
			pane["dialog"] = float64(max(0, min(1, dialogAt(pane)+step)))
		case key == "enter" && hasDialog && dialogAt(pane) == trusting:
			delete(pane, "dialog")
			pane["status"] = orDefault(os.Getenv("FAKE_AFTER"), "idle")
			s.state["trusted"] = true
			cwd, _ := pane["cwd"].(string)
			if pyTruthy(pane["codex"]) {
				delete(pane, "codex")
				config := filepath.Join(home, ".codex/config.toml")
				os.MkdirAll(filepath.Dir(config), 0o755)
				appendText(config, "\n[projects.\""+realPath(cwd)+"\"]\ntrust_level = \"trusted\"\n")
			}
			if pyTruthy(pane["agy"]) {
				delete(pane, "agy")
				path := filepath.Join(home, ".gemini/antigravity-cli/settings.json")
				saved := map[string]any{}
				json.Unmarshal([]byte(fileText(path)), &saved)
				saved["trustedWorkspaces"] = append(anyList(saved["trustedWorkspaces"]), realPath(cwd))
				os.MkdirAll(filepath.Dir(path), 0o755)
				data, _ := json.MarshalIndent(saved, "", "  ")
				os.WriteFile(path, data, 0o644)
			}
		}
	}
	return s.out(map[string]any{"type": "ok"})
}

func (s *herdrServer) bannerHere() bool {
	kind := os.Getenv("FAKE_BANNER_KIND")
	if kind == "" {
		return true
	}
	for _, pane := range s.panes() {
		if pane["agent"] == s.args[2] || pane["pane_id"] == s.args[2] {
			return pane["kind"] == kind
		}
	}
	return false
}

func appendText(path, text string) {
	handle, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err == nil {
		handle.WriteString(text)
		handle.Close()
	}
}
