package checks

// `check check_browser_runtime.py` (the former installer/checks/check_browser_runtime.py, #311): the installed
// Playwright CLI's config resolver keeps browser-session's owned configuration isolated from hostile project, global
// and environment settings, without launching a browser (docs/browser-tools-and-process-lifecycle.md). It runs the
// resolver of the playwright-core the installed CLI resolves with node, on the configuration browser-session embeds
// (tools/helpers/internal/browsersession/owned-browser.json).

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/whirmill/loomatic/tools/installer/internal/paths"
)

const (
	// BrowserConfig is the configuration browser-session embeds and writes before an open.
	BrowserConfig = "tools/helpers/internal/browsersession/owned-browser.json"
	// PlaywrightCLIVersion is the pinned CLI whose resolver this probe calls.
	PlaywrightCLIVersion = "0.1.25"
	browserInstall       = "installer/sync install --yes --components browser-debug"
	browserPrefix        = "[check_browser_runtime] "
	// browserResolve is the resolver call: hostile settings must not reach the owned configuration.
	browserResolve = `const {tools}=require(process.argv[1]); (async()=>{let c=await tools.resolveCLIConfigForCLI(` +
		`process.argv[2],"adversarial",{browser:"chrome",idleTimeout:600000,config:process.argv[3]},process.env);` +
		`if(!c.browser.isolated||c.browser.cdpEndpoint||c.browser.remoteEndpoint||c.browser.userDataDir||c.extension||` +
		`c.browser.initScript||c.browser.initPage||c.timeouts.idle!==600000||c.browser.launchOptions.channel!=="chrome")` +
		`throw Error("ambient config escaped");console.log(JSON.stringify({isolated:c.browser.isolated,idleTimeout:` +
		`c.timeouts.idle,channel:c.browser.launchOptions.channel}));})().catch(e=>{console.error(e.message);` +
		`process.exit(1)});`
)

// ownedEnvironment is browser-session's OwnedEnvironment: without the Playwright MCP and test variables and the
// shared session name, its global config root isolated.
func ownedEnvironment(environ []string, globalRoot string) []string {
	var out []string
	for _, entry := range environ {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "PLAYWRIGHT_MCP_") || strings.HasPrefix(name, "PWTEST_") ||
			name == "PLAYWRIGHT_CLI_SESSION" {
			continue
		}
		out = append(out, entry)
	}
	return append(out, "PWTEST_CLI_GLOBAL_CONFIG="+globalRoot)
}

// BrowserRuntime is `check check_browser_runtime.py`.
func BrowserRuntime(_ []string, deps Deps) int {
	failf := func(format string, args ...any) int {
		fmt.Fprintf(deps.Stderr, browserPrefix+format+"\n", args...)
		return 1
	}
	if deps.which("browser-session") == "" {
		return failf("Install the browser-debug component first: %s", browserInstall)
	}
	cli := deps.which("playwright-cli")
	if cli == "" {
		return failf("Install the browser-debug component first: %s", browserInstall)
	}
	env := deps.environ()
	version := run([]string{cli, "--version"}, env, "", 60*time.Second)
	if strings.TrimSpace(version.Stdout) != PlaywrightCLIVersion {
		return failf("playwright-cli %s is not the pinned %s: verify adapter compatibility before upgrading the CLI",
			strings.TrimSpace(version.Stdout), PlaywrightCLIVersion)
	}
	node := deps.which("node")
	entry, err := filepath.EvalSymlinks(cli)
	if err != nil {
		return failf("%v", err)
	}
	if script, err := os.ReadFile(entry); err == nil && paths.IsManagedShim(string(script), "browser") {
		lines := strings.Split(strings.TrimRight(string(script), "\n"), "\n")
		if tokens := shellWords(lines[len(lines)-1]); len(tokens) >= 3 {
			node, entry = tokens[1], tokens[2]
		}
	}
	if node == "" {
		return failf("Node executable is unavailable; install the browser-debug component first")
	}
	core := ""
	for directory := filepath.Dir(entry); ; directory = filepath.Dir(directory) {
		candidate := filepath.Join(directory, "node_modules/playwright-core/lib/coreBundle.js")
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() {
			core = candidate
			break
		}
		if directory == filepath.Dir(directory) {
			break
		}
	}
	if core == "" {
		return failf("playwright-core is not resolvable from %s", entry)
	}
	scratch, err := os.MkdirTemp("", "check-browser-runtime-")
	if err != nil {
		return failf("%v", err)
	}
	defer os.RemoveAll(scratch)
	project, unsafe, safe := filepath.Join(scratch, "project"), filepath.Join(scratch, "global"),
		filepath.Join(scratch, "safe")
	bad, _ := json.Marshal(map[string]any{"browser": map[string]any{"cdpEndpoint": "http://127.0.0.1:54321",
		"userDataDir": "/tmp/not-owned"}, "extension": true})
	for _, directory := range []string{project, unsafe} {
		if err := os.MkdirAll(filepath.Join(directory, ".playwright"), 0o755); err != nil {
			return failf("%v", err)
		}
		if err := os.WriteFile(filepath.Join(directory, ".playwright/cli.config.json"), bad, 0o644); err != nil {
			return failf("%v", err)
		}
	}
	if err := os.Mkdir(safe, 0o755); err != nil {
		return failf("%v", err)
	}
	hostile := append(append([]string{}, env...), "PLAYWRIGHT_MCP_CDP_ENDPOINT=http://127.0.0.1:54322",
		"PLAYWRIGHT_MCP_USER_DATA_DIR=/tmp/not-owned", "PWTEST_CLI_GLOBAL_CONFIG="+unsafe)
	done := run([]string{node, "-e", browserResolve, core, filepath.Join(scratch, "daemon"),
		filepath.Join(deps.Root, BrowserConfig)}, ownedEnvironment(hostile, safe), project, 120*time.Second)
	if done.Err != nil || done.TimedOut || done.Code != 0 {
		return failf("the resolver let ambient configuration through: %s", truncate(strings.TrimSpace(done.Stderr), 300))
	}
	fmt.Fprintln(deps.Stdout, strings.TrimSpace(done.Stdout))
	return 0
}

// shellWords splits a shim's exec line into words, honoring single and double quotes (shlex.split for the forms the
// installer writes).
func shellWords(line string) []string {
	var words []string
	var current strings.Builder
	inWord, quote := false, rune(0)
	for _, r := range line {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				current.WriteRune(r)
			}
		case r == '\'' || r == '"':
			quote, inWord = r, true
		case r == ' ' || r == '\t':
			if inWord {
				words = append(words, current.String())
				current.Reset()
				inWord = false
			}
		default:
			current.WriteRune(r)
			inWord = true
		}
	}
	if inWord {
		words = append(words, current.String())
	}
	return words
}
