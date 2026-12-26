package pitestkit

// The port of test_pi_sdk_resolve.py (#312): pi_sdk.mjs follows the Pi launcher's exec line however its paths are
// quoted; fake shims and SDK in a temporary directory.

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	piPackage = "@earendil-works/pi-coding-agent"
	shimHead  = "#!/usr/bin/env bash\n# Managed Pi CLI shim by loomatic bootstrap.\nexport PI_SKIP_VERSION_CHECK=1\n"
	resolve   = "const {resolvePiSdk, shellWords} = await import(process.argv[1]);" +
		"if (process.argv[2]) { console.log(JSON.stringify(shellWords(process.argv[2]))); process.exit(0); }" +
		"try { console.log(resolvePiSdk()); } catch (error) { console.error(error.message); process.exit(3); }"
)

func sdkModule(t *testing.T) string {
	return (&url.URL{Scheme: "file", Path: filepath.Join(here(t), "pi_sdk.mjs")}).String()
}

// sdk is a fake Pi SDK package under root (version in its package.json) and its CLI.
func sdk(t *testing.T, root, version string) (string, string) {
	pkg := filepath.Join(root, "lib/node_modules", piPackage)
	manifest, _ := json.Marshal(map[string]string{"name": piPackage, "version": version})
	executable(t, filepath.Join(pkg, "package.json"), string(manifest))
	executable(t, filepath.Join(pkg, "dist/index.js"), "// fixture\n")
	return pkg, executable(t, filepath.Join(pkg, "dist/bundle/cli.js"), "#!/usr/bin/env node\n// fixture\n")
}

// resolveFrom runs resolvePiSdk with PATH holding only the fake launcher: no real pi, and no npm for the
// `npm root -g` fallback.
func resolveFrom(t *testing.T, bin string) result {
	return runNode(t, []string{"PATH=" + bin, "HOME=" + filepath.Dir(bin)}, "", resolve, sdkModule(t))
}

func sameDirectory(t *testing.T, got, want string) bool {
	a, errA := filepath.EvalSymlinks(strings.TrimSpace(got))
	b, errB := filepath.EvalSymlinks(want)
	return errA == nil && errB == nil && a == b
}

func singleQuote(text string) string { return "'" + strings.ReplaceAll(text, "'", `'"'"'`) + "'" }

func TestExecLineQuotingForms(t *testing.T) {
	for _, check := range []struct {
		name, root string
		render     func(node, cli string) string
	}{
		{"unquoted (shlex.quote on a plain path)", "plain", func(node, cli string) string { return "exec " + node + " " + cli }},
		{"shlex.quote on a path with spaces", "with space", func(node, cli string) string {
			return "exec " + singleQuote(node) + " " + singleQuote(cli)
		}},
		{"double-quoted (Homebrew wrapper)", "with space", func(node, cli string) string {
			return `PI_SKIP_VERSION_CHECK="1" exec "` + node + `" "` + cli + `"`
		}},
		{"backslash-escaped space", "with space", func(node, cli string) string {
			return "exec " + strings.ReplaceAll(node, " ", `\ `) + " " + strings.ReplaceAll(cli, " ", `\ `)
		}},
	} {
		root := filepath.Join(tempRoot(t), check.root)
		pkg, cli := sdk(t, root, "1.12.0")
		node := executable(t, filepath.Join(root, "node/bin/node"), "#!/bin/sh\n")
		executable(t, filepath.Join(root, "bin/pi"), shimHead+check.render(node, cli)+" \"$@\"\n")
		done := resolveFrom(t, filepath.Join(root, "bin"))
		if done.code != 0 || !sameDirectory(t, done.stdout, pkg) {
			t.Errorf("%s: exit %d, %q, %s", check.name, done.code, done.stdout, done.stderr)
		}
	}
}

func TestSecondLauncherHop(t *testing.T) {
	// Homebrew-style: the wrapper execs a bin/pi symlink to the CLI inside the package.
	root := tempRoot(t)
	pkg, cli := sdk(t, filepath.Join(root, "libexec"), "1.12.0")
	launcher := filepath.Join(root, "libexec/bin/pi")
	if err := os.MkdirAll(filepath.Dir(launcher), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(cli, launcher); err != nil {
		t.Fatal(err)
	}
	executable(t, filepath.Join(root, "bin/pi"), "#!/bin/bash\nexec "+launcher+" \"$@\"\n")
	if done := resolveFrom(t, filepath.Join(root, "bin")); done.code != 0 || !sameDirectory(t, done.stdout, pkg) {
		t.Errorf("exit %d, %q, %s", done.code, done.stdout, done.stderr)
	}
}

func TestWrongVersionOrMissingCliIsNotFound(t *testing.T) {
	root := tempRoot(t)
	_, cli := sdk(t, filepath.Join(root, "old"), "1.5.0")
	executable(t, filepath.Join(root, "bin/pi"), shimHead+"exec /x/node "+cli+" \"$@\"\n")
	if done := resolveFrom(t, filepath.Join(root, "bin")); done.code != 3 || !strings.Contains(done.stderr, "Pi 1.12.0 SDK not found") {
		t.Errorf("an old SDK: exit %d, %s", done.code, done.stderr)
	}
	executable(t, filepath.Join(root, "bin/pi"), shimHead+"exec /x/node /missing/cli.js \"$@\"\n")
	if done := resolveFrom(t, filepath.Join(root, "bin")); done.code != 3 {
		t.Errorf("a missing CLI: exit %d", done.code)
	}
}

func TestShellWordsMatchShlex(t *testing.T) {
	// The expected words are Python's shlex.split(line, comments=True), recorded.
	for line, want := range map[string][]string{
		`exec /a/node /b/cli.js "$@"`:                                    {"exec", "/a/node", "/b/cli.js", "$@"},
		`exec '/a b/node' '/c d/cli.js' "$@"`:                            {"exec", "/a b/node", "/c d/cli.js", "$@"},
		`X="1" exec "/a b/node" "/c\"d/cli.js" "$@"  # trailing comment`: {"X=1", "exec", "/a b/node", `/c"d/cli.js`, "$@"},
		`exec /a\ b/node '/it'"'"'s/cli.js'`:                             {"exec", "/a b/node", "/it's/cli.js"},
		"exec\t/tab/node\t/tab/cli.js":                                   {"exec", "/tab/node", "/tab/cli.js"},
	} {
		done := runNode(t, os.Environ(), "", resolve, sdkModule(t), line)
		var got []string
		if err := json.Unmarshal([]byte(done.stdout), &got); done.code != 0 || err != nil || !slices.Equal(got, want) {
			t.Errorf("%q: exit %d, %q, want %q: %s", line, done.code, done.stdout, want, done.stderr)
		}
	}
}
