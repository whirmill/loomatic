package lane

import "testing"

// The managed Pi shim's own command line (tools/installer/internal/app/npm.go): its script is named cli.js.
const managedPi = "/home/u/.local/share/mise/installs/node/26.15.1/bin/node /home/u/.local/share/mise/installs/" +
	"npm-earendil-works-pi-coding-agent/1.12.0/node_modules/@earendil-works/pi-coding-agent/dist/bundle/cli.js --model x"

func TestTheHarnessOfACommandLine(t *testing.T) {
	for command, want := range map[string]string{
		managedPi: "pi", "pi --model x": "pi", "node --no-warnings /opt/bin/pi": "pi",
		"node --require /x/hook.js --max-old-space-size=8192 /n/pi-coding-agent/dist/bundle/cli.js": "pi",
		"bun run /n/pi-coding-agent/dist/bundle/cli.js":                                             "pi",
		"/home/u/.local/bin/claude --model y":                                                       "claude",
		"/home/u/.local/share/claude/versions/2.1.358":                                              "claude",
		"node --expose-gc /n/lib/node_modules/@anthropic-ai/claude-code/cli.js":                     "claude",
		"codex --no-daemon": "codex", "node --no-warnings /n/@openai/codex/bin/codex.js": "codex",
		"/home/u/.local/bin/agy --x": "agy", "antigravity": "agy",
		"": "", "-zsh": "", "node": "", "node --version": "", "node /srv/app/cli.js": "", "vim /n/pi-coding-agent/README.md": "",
		"node build.js /n/pi-coding-agent/dist": "", "/bin/bash -c pi": "",
		`node -e import("/n/pi-coding-agent/dist/x")`: "", "node --no-warnings --eval pi": "", "node -p claude": "",
		"node --print codex": "", "node -pe agy": "", "bun -e pi": "", "node --eval=1; pi": "", "node - pi": "",
		"node --env-file-if-exists .env /opt/bin/pi": "pi", "node --input-type module /opt/bin/pi": "pi",
		"/home/u/Sources/pi-coding-agent/dist/tool": "", "/n/@anthropic-ai/claude-code/vendor/rg": "",
		"node /home/u/Sources/pi-coding-agent/scripts/build.js": "", "node /opt/bin/claude.js": "claude",
	} {
		if got := harnessOf(command); got != want {
			t.Errorf("%q: %q, want %q", command, got, want)
		}
	}
}
