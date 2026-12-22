package memory

// The origin key Engram derived before #428, frozen: only to find a store an existing repository already has under it.
// Engram's origin is normalizeRemote (the root clones package's, which lane and forge-task match by too); where that
// gives another key than this did (an scp-like numeric first segment, read here as a port; a remote helper's or an
// ftp scheme; a host or user that starts with "-" or "_"; Python's wider whitespace and digits), storeInfo keeps the
// store a repository with a current origin already has under this key while it has none under the new one (status and
// the doctor name the rekey); a remote the normalization refuses never gets this key. Never use it to match origins.

import (
	"regexp"
	"strings"
)

var (
	legacyRemotePattern = regexp.MustCompile(`^(?:` + ciRange + `[a-zA-Z0-9+.\-\x{130}\x{131}\x{17f}\x{212a}]*://)?(?:[^@/` +
		spaceClass + `]+@)?([^/:` + spaceClass + `]+)(?::` + digitClass + `+)?[:/](.+?)(?:\.[gG][iIİı][tT])?/*$`)
	legacyRemoteName = regexp.MustCompile(`^[a-z0-9._-]+(/[a-z0-9._-]+)+$`)
)

// ciRange is [a-z] under re.IGNORECASE: the 52 ASCII letters and İ, ı, ſ, K.
const ciRange = `[a-zA-Z\x{130}\x{131}\x{17f}\x{212a}]`

// legacyOrigin is the pre-#428 `host/owner/repo` key (the former Python normalize_remote), lowercase, for a network
// remote; "" (None) for a local path or file URL.
func legacyOrigin(url string) string {
	raw := strip(url)
	low := lower(raw)
	if raw == "" || strings.HasPrefix(low, "file:") || strings.HasPrefix(low, "/") || strings.HasPrefix(low, ".") {
		return ""
	}
	match := legacyRemotePattern.FindStringSubmatch(raw)
	if match == nil {
		return ""
	}
	name := lower(match[1] + "/" + match[2])
	if !legacyRemoteName.MatchString(name) || strings.Contains(name, "..") {
		return ""
	}
	for _, part := range strings.Split(name, "/") {
		if part == "." {
			return ""
		}
	}
	return name
}
