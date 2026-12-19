package checks

// `check check_browser_runtime.py` (#311: a Go port of a probe the Python installer had no test for) on a fake
// Playwright CLI whose playwright-core resolver is a stand-in: the probe passes an isolated resolution, strips the
// hostile Playwright variables before the resolver sees them, and fails on an escape, a wrong pin or a missing
// component.

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/whirmill/loomatic/tests/gokit"
)

// fakeResolver resolves as playwright-core's does for an owned configuration, and lets ambient settings through
// where a real regression would: the Playwright MCP variables it is given, and (FAKE_READS_PROJECT) the project's
// .playwright/cli.config.json.
const fakeResolver = `exports.tools = {async resolveCLIConfigForCLI(daemon, name, options, env) {
  const fs = require("fs");
  const c = {browser: {isolated: true, launchOptions: {channel: options.browser}}, timeouts: {idle: options.idleTimeout}};
  if (env.PLAYWRIGHT_MCP_CDP_ENDPOINT) c.browser.cdpEndpoint = env.PLAYWRIGHT_MCP_CDP_ENDPOINT;
  if (env.FAKE_READS_PROJECT && fs.existsSync(".playwright/cli.config.json"))
    Object.assign(c.browser, JSON.parse(fs.readFileSync(".playwright/cli.config.json", "utf8")).browser);
  return c;
}};
`

func browserFixture(t *testing.T, version string, session bool) (Deps, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node on PATH")
	}
	base := t.TempDir()
	bin := filepath.Join(base, "bin")
	pkg := filepath.Join(base, "lib/playwright-cli")
	for _, directory := range []string{bin, filepath.Join(pkg, "bin"), filepath.Join(pkg, "node_modules/playwright-core/lib")} {
		if err := os.MkdirAll(directory, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, text string, mode os.FileMode) {
		if err := os.WriteFile(path, []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(pkg, "bin/playwright-cli"), "#!/bin/sh\necho "+version+"\n", 0o755)
	write(filepath.Join(pkg, "node_modules/playwright-core/lib/coreBundle.js"), fakeResolver, 0o644)
	if err := os.Symlink(filepath.Join(pkg, "bin/playwright-cli"), filepath.Join(bin, "playwright-cli")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(node, filepath.Join(bin, "node")); err != nil {
		t.Fatal(err)
	}
	if session {
		write(filepath.Join(bin, "browser-session"), "#!/bin/sh\nexit 0\n", 0o755)
	}
	var stdout, stderr bytes.Buffer
	env := gokit.Env(t, "PATH="+bin+string(os.PathListSeparator)+gokit.SystemPath())
	return Deps{Root: gokit.RepoPath(t, "."), Stdout: &stdout, Stderr: &stderr, Environ: env}, &stdout, &stderr
}

func TestTheBrowserProbePassesAnIsolatedResolutionWithoutTheHostileVariables(t *testing.T) {
	deps, stdout, stderr := browserFixture(t, PlaywrightCLIVersion, true)
	// The caller's own hostile variable never reaches the resolver either.
	deps.Environ = append(deps.Environ, "PLAYWRIGHT_MCP_CDP_ENDPOINT=http://127.0.0.1:1")
	if code := BrowserRuntime(nil, deps); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if got := strings.TrimSpace(stdout.String()); got != `{"isolated":true,"idleTimeout":600000,"channel":"chrome"}` {
		t.Fatalf("stdout %q", got)
	}
}

func TestTheBrowserProbeFailsWhenAmbientConfigurationEscapes(t *testing.T) {
	deps, _, stderr := browserFixture(t, PlaywrightCLIVersion, true)
	deps.Environ = append(deps.Environ, "FAKE_READS_PROJECT=1")
	if code := BrowserRuntime(nil, deps); code != 1 || !strings.Contains(stderr.String(), "ambient configuration") {
		t.Fatalf("exit %d: %s", code, stderr)
	}
}

func TestTheBrowserProbeNamesThePinAndTheComponent(t *testing.T) {
	deps, _, stderr := browserFixture(t, "0.0.1", true)
	if code := BrowserRuntime(nil, deps); code != 1 || !strings.Contains(stderr.String(),
		"playwright-cli 0.0.1 is not the pinned "+PlaywrightCLIVersion) {
		t.Fatalf("a wrong pin: %d %s", code, stderr)
	}
	deps, _, stderr = browserFixture(t, PlaywrightCLIVersion, false)
	if code := BrowserRuntime(nil, deps); code != 1 || !strings.Contains(stderr.String(), browserInstall) {
		t.Fatalf("no browser-session: %d %s", code, stderr)
	}
}
