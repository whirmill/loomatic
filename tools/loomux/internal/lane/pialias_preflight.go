package lane

// The login check of a Pi subscription route on an alias or a declared OAuth provider (#644): `pi auth check` loads no
// extension, so it cannot resolve a provider pi-loomatic-core registers, and for openai it would pass on an API key
// (metered). For such a route the check reads only the `type` of that provider's credential in
// the auth.json of Pi's agent dir: oauth passes, a missing file or entry is login_failed (the one skippable case), and
// anything else is a configuration refusal. It refreshes no token, takes no lock and writes nothing; its errors name
// the file and the case, never a byte of the file. An expired or revoked token is seen only when the lane starts.

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// piAuthTries and piAuthPause bound the re-reads of an auth.json Pi is rewriting (it writes in place under
// auth.json.lock, never by rename): about 5 tries over 1 s.
const piAuthTries = 5

var piAuthPause = func() { time.Sleep(200 * time.Millisecond) } // a seam: the tests do not sleep

// PiAgentDir is Pi's agent dir: $PI_CODING_AGENT_DIR (a leading ~ expanded) when set and non-empty, else ~/.pi/agent.
func PiAgentDir() string {
	if dir := os.Getenv("PI_CODING_AGENT_DIR"); dir != "" {
		home, _ := os.UserHomeDir()
		switch {
		case dir == "~":
			dir = home
		case strings.HasPrefix(dir, "~/"):
			dir = filepath.Join(home, dir[2:])
		}
		if absolute, err := filepath.Abs(dir); err == nil {
			return absolute
		}
		return dir
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".pi", "agent")
}

// piAliasLogin is the login check of alias provider's route on this machine.
func piAliasLogin(provider string) (string, error) {
	path := filepath.Join(PiAgentDir(), "auth.json")
	remedy := "sign in once on this machine with /login " + provider + " inside an interactive Pi session (pi-loomatic-core " +
		"registers the aliases there; over SSH, its manual or device sign-in). Login belongs to the user."
	if !PIAliasKey.MatchString(provider) {
		remedy = "sign in once on this machine with /login " + provider + " inside an interactive Pi session, choosing " +
			"its subscription sign-in (\"Sign in with ChatGPT\"; over SSH, its manual or device path), never an API key. " +
			"Login belongs to the user."
	}
	refusal := func(why string) error {
		return Fail("pi: subscription provider %s: %s: %s; nothing was started (a configuration refusal: fix it, the chain "+
			"is not walked on)", provider, path, why)
	}
	for attempt := 1; ; attempt++ {
		kind, state := piCredentialType(path, provider)
		_, lockErr := os.Lstat(path + ".lock")
		locked := lockErr == nil
		last := attempt >= piAuthTries
		switch {
		case state == piAuthMissingFile && locked && !last: // Pi rewriting it under its lock (PR #661 review N4)
			piAuthPause()
			continue
		case state == piAuthMissingFile:
			return "", LoginFailed("pi is not logged in for subscription provider " + provider + ": " + path + " does not " +
				"exist; " + remedy)
		case state == piAuthNotRegular:
			return "", refusal("not a regular file (a symlink is followed only to one)")
		case state == piAuthUnreadable:
			return "", refusal("unreadable")
		case state == piAuthBadParse && !last, state == piAuthParsed && locked && !last:
			piAuthPause()
			continue
		case state == piAuthBadParse:
			return "", refusal("not a JSON object of credentials by provider (its content is not shown)")
		case kind == "":
			return "", LoginFailed("pi is not logged in for subscription provider " + provider + ": " + path + " holds no " +
				"credential for it; " + remedy)
		case kind != "oauth":
			return "", refusal("its credential is no OAuth sign-in (a subscription route logs in with the subscription's " +
				"OAuth only, never an API key: that one is metered)")
		}
		return "login ok (pi " + provider + ": an OAuth credential in " + path + "; its token is not refreshed or " +
			"checked here)", nil
	}
}

type piAuthState int

const (
	piAuthParsed piAuthState = iota
	piAuthMissingFile
	piAuthNotRegular
	piAuthUnreadable
	piAuthBadParse
)

// piCredentialType is the `type` of provider's credential in the auth.json at path ("" for no entry; "?" for an
// entry with no string type), read once: a symlink is followed to a regular file, a UTF-8 BOM stripped. Nothing of
// the file leaves this function but that type and the state.
func piCredentialType(path, provider string) (string, piAuthState) {
	info, err := os.Stat(path)
	if err != nil {
		if _, linkErr := os.Lstat(path); linkErr == nil {
			return "", piAuthNotRegular // a dangling symlink
		}
		if errors.Is(err, fs.ErrNotExist) {
			return "", piAuthMissingFile
		}
		return "", piAuthUnreadable
	}
	if !info.Mode().IsRegular() {
		return "", piAuthNotRegular
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", piAuthUnreadable
	}
	raw = []byte(strings.TrimPrefix(string(raw), "\ufeff"))
	var entries map[string]json.RawMessage
	if json.Unmarshal(raw, &entries) != nil || entries == nil {
		return "", piAuthBadParse
	}
	entry, found := entries[provider]
	if !found {
		return "", piAuthParsed
	}
	var credential map[string]json.RawMessage
	if json.Unmarshal(entry, &credential) != nil || credential == nil {
		return "", piAuthBadParse
	}
	var kind string
	if json.Unmarshal(credential["type"], &kind) != nil || kind == "" {
		return "?", piAuthParsed
	}
	return kind, piAuthParsed
}
