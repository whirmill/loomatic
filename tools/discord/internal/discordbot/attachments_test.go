package discordbot

// Attachments (the former Python suite test_discord_cli.py, one test each).

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	return names
}

func TestAttachmentsAreDownloadedFromTheCDNWithoutTheToken(t *testing.T) {
	s := newSuite(t)
	png, dup, evil := attachmentFixture(1, "shot.png", 6, "", ""), attachmentFixture(2, "../../shot.png", 5, "", ""),
		attachmentFixture(3, "..\\.bashrc", 3, "text/plain", "")
	s.fake.route("GET", "/channels/"+ops+"/messages/"+messageOne, ok(m{"id": messageOne, "attachments": []any{png, dup, evil}}))
	s.fake.cdn(png["url"].(string), response{status: 503},
		response{status: 200, headers: map[string]string{"content-length": "6"}, chunks: [][]byte{[]byte("PNG"), []byte("abc")}})
	s.fake.cdn(dup["url"].(string), response{status: 429, headers: map[string]string{"retry-after": "2"}},
		response{status: 200, chunks: [][]byte{[]byte("12345")}})
	s.fake.cdn(evil["url"].(string), response{status: 200, chunks: [][]byte{[]byte("rc!")}})
	outDir := filepath.Join(s.home, "downloads/discord")
	status, stdout, stderr := s.run("--json", "attachments", "#ops", messageOne, "--out", outDir)
	code(t, status, 0, stderr)
	var result struct {
		Attachments []struct {
			Path   string
			Size   int
			Status string
		}
	}
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatal(err)
	}
	var saved []string
	for _, a := range result.Attachments {
		saved = append(saved, filepath.Base(a.Path)+" "+a.Status)
		if a.Status == "saved" && a.Size == 0 {
			t.Errorf("no size for %s", a.Path)
		}
	}
	equal(t, saved, []string{"shot.png saved", "shot (2).png saved", "bashrc saved"})
	equal(t, []int{result.Attachments[0].Size, result.Attachments[1].Size, result.Attachments[2].Size}, []int{6, 5, 3})
	equal(t, dirNames(t, outDir), []string{"bashrc", "shot (2).png", "shot.png"})
	data, _ := os.ReadFile(filepath.Join(outDir, "shot.png"))
	equal(t, string(data), "PNGabc")
	info, _ := os.Stat(outDir)
	equal(t, info.Mode().Perm(), os.FileMode(0o700))
	equal(t, s.clock.sleeps, []float64{2, 2}) // one 5xx backoff, one Retry-After
	for _, c := range s.fake.cdnCalls {
		equal(t, c.Headers.Get("Authorization"), "")
		headers, _ := json.Marshal(c.Headers)
		lacks(t, string(headers), token)
		equal(t, c.Headers.Get("User-Agent"), UserAgent)
	}
	lacks(t, stdout+stderr, "SIGNED") // signed URLs only with --show-url
	// A non-empty directory is refused before any request; a file is not a directory.
	s.fake.clear()
	status, _, stderr = s.run("attachments", "#ops", messageOne, "--out", outDir)
	code(t, status, 2)
	contains(t, stderr, "is not empty")
	equal(t, len(s.fake.all()), 0)
	status, _, _ = s.run("attachments", "#ops", messageOne, "--out", filepath.Join(outDir, "shot.png"))
	code(t, status, 2)
	// --show-url prints the signed URLs, in human output too.
	status, stdout, _ = s.run("attachments", "#ops", messageOne, "--out", filepath.Join(s.home, "b"), "--show-url")
	code(t, status, 0)
	contains(t, stdout, "url: "+png["url"].(string))
	contains(t, stdout, "proxy_url: https://media.discordapp.net/")
}

func TestAttachmentsRefuseOtherHostsAndOversizedFilesAndFilterTypes(t *testing.T) {
	s := newSuite(t)
	big := attachmentFixture(1, "big.zip", 50, "application/zip", "")
	foreign := attachmentFixture(2, "x.png", 3, "", "evil.example")
	text := attachmentFixture(3, "notes.txt", 3, "text/plain; charset=utf-8", "")
	okFile, liar := attachmentFixture(4, "ok.png", 3, "", ""), attachmentFixture(5, "liar.png", 2, "", "")
	foreign["proxy_url"] = "http://media.discordapp.net/x.png" // not https either
	s.fake.route("GET", "/channels/"+ops+"/messages/"+messageOne, ok(m{"id": messageOne, "attachments": []any{big, foreign, text}}))
	s.fake.route("GET", "/channels/"+ops+"/messages/"+messageTwo, ok(m{"id": messageTwo, "attachments": []any{okFile, liar}}))
	s.fake.cdn(okFile["url"].(string), response{status: 200, chunks: [][]byte{[]byte("abc")}})
	s.fake.cdn(liar["url"].(string), response{status: 200, chunks: [][]byte{[]byte("0123456789"), []byte("0123456789")}}) // says 2 bytes, streams 20
	outDir := filepath.Join(s.home, "a")
	status, stdout, stderr := s.run("--json", "attachments", "#ops", messageOne, messageTwo, "--out", outDir,
		"--max-bytes", "10", "--type", "image/*")
	code(t, status, 1) // something was not saved
	var result struct{ Attachments []map[string]any }
	if err := json.Unmarshal([]byte(stdout), &result); err != nil {
		t.Fatal(err)
	}
	statuses := map[string]any{}
	for _, a := range result.Attachments {
		statuses[a["filename"].(string)] = a["status"]
	}
	equal(t, statuses, map[string]any{"big.zip": "skipped", "x.png": "refused", "notes.txt": "skipped",
		"ok.png": "saved", "liar.png": "failed"})
	contains(t, stderr, "2 attachment(s) not saved")
	contains(t, stderr, "past --max-bytes 10")
	equal(t, dirNames(t, outDir), []string{"ok.png"}) // no partial or temp file left
	var fetched []string
	for _, c := range s.fake.cdnCalls {
		fetched = append(fetched, c.URL)
	}
	equal(t, fetched, []string{okFile["url"].(string), liar["url"].(string)}) // never the foreign host
	// Without --type, the size limit refuses from the metadata before downloading; text/plain matches its type.
	s.fake.clear()
	status, stdout, _ = s.run("attachments", "#ops", messageOne, "--out", filepath.Join(s.home, "c"), "--max-bytes", "10",
		"--type", "text/plain")
	contains(t, stdout, "skipped big.zip")
	code(t, status, 1) // x.png is filtered out, but notes.txt has no CDN route (404)
	contains(t, stdout, "CDN HTTP 404")
	_, stdout, _ = s.run("attachments", "#ops", messageOne, "--out", filepath.Join(s.home, "d"), "--max-bytes", "10")
	contains(t, stdout, "refused big.zip  50 bytes")
	for _, c := range s.fake.cdnCalls {
		if strings.Contains(c.URL, "big.zip") {
			t.Errorf("big.zip was fetched: %s", c.URL)
		}
	}
	// --dry-run lists what would be saved, downloads nothing, creates no directory; no --yes needed.
	s.fake.clear()
	dry := filepath.Join(s.home, "dry")
	status, stdout, _ = s.run("--dry-run", "attachments", "#ops", messageTwo, "--out", dry)
	code(t, status, 0, stdout)
	contains(t, stdout, "would save "+filepath.Join(dry, "ok.png")+"  3 bytes  image/png  message "+messageTwo)
	equal(t, len(s.fake.cdnCalls), 0)
	if _, err := os.Stat(dry); err == nil {
		t.Errorf("--dry-run created %s", dry)
	}
	status, _, _ = s.run("attachments", "#ops", "not-an-id", "--out", dry)
	code(t, status, 2)
}

func TestSafeFilenames(t *testing.T) {
	equal(t, safeFilename("a/b\\c.txt", "f"), "c.txt")
	equal(t, safeFilename(". .hidden", "f"), "hidden")
	equal(t, safeFilename("..", "attachment-1"), "attachment-1")
	equal(t, safeFilename("bad\x00name\n.png", "f"), "badname.png")
	long := safeFilename(strings.Repeat("x", 300)+".jpeg", "f")
	equal(t, []any{len([]rune(long)), long[len(long)-5:]}, []any{maxFilename, ".jpeg"})
	taken := map[string]bool{}
	var names []string
	for _, name := range []string{"a.png", "A.png", "a.png", "README"} {
		names = append(names, uniqueFilename(name, taken))
	}
	equal(t, names, []string{"a.png", "A (2).png", "a (3).png", "README"})
}

func TestReadHidesSignedAttachmentURLsUnlessAsked(t *testing.T) {
	s := newSuite(t)
	reply := m{"id": messageOne, "author": m{"id": user, "username": "mallory"}, "content": "see",
		"attachments": []any{attachmentFixture(1, "a.png", 3, "", "")}}
	message := m{}
	for k, v := range reply {
		message[k] = v
	}
	message["id"], message["referenced_message"] = messageTwo, reply
	s.fake.route("GET", "/channels/"+ops+"/messages", ok([]any{message}))
	status, stdout, _ := s.run("--json", "read", "#ops")
	code(t, status, 0)
	lacks(t, stdout, "SIGNED")
	read := jsonValue(t, stdout).([]any)[0].(map[string]any)
	equal(t, read["attachments"].([]any)[0].(map[string]any)["filename"], "a.png") // metadata stays
	if _, has := read["referenced_message"].(map[string]any)["attachments"].([]any)[0].(map[string]any)["url"]; has {
		t.Errorf("the replied-to message keeps its URL")
	}
	_, stdout, _ = s.run("--json", "read", "#ops", "--show-url")
	contains(t, stdout, "SIGNED1")
	status, stdout, _ = s.run("--json", "wait", "#ops", "--after", "400000000000000000")
	code(t, status, 0)
	lacks(t, stdout, "SIGNED")
}

func TestCDNURLAllowlist(t *testing.T) {
	for _, link := range []string{"https://cdn.discordapp.com/a", "https://media.discordapp.net:443/a"} {
		equal(t, cdnURLAllowed(link), true, link)
	}
	for _, link := range []string{"http://cdn.discordapp.com/a", "https://cdn.discordapp.com.evil.example/a",
		"https://user@cdn.discordapp.com/a", "https://cdn.discordapp.com:8443/a", "https://discord.com/api/v10/x", "",
		"https://[::1/a"} {
		equal(t, cdnURLAllowed(link), false, link)
	}
}

// A CDN that stops sending fails the download after the idle timeout (the Python's 30 s socket timeout), leaving
// no partial file: the command never hangs on it.
func TestADownloadThatStallsTimesOut(t *testing.T) {
	previous := fetchIdleTimeout
	fetchIdleTimeout = 300 * time.Millisecond
	t.Cleanup(func() { fetchIdleTimeout = previous })
	s := newSuite(t)
	slow := attachmentFixture(1, "slow.png", 6, "", "")
	s.fake.route("GET", "/channels/"+ops+"/messages/"+messageOne, ok(m{"id": messageOne, "attachments": []any{slow}}))
	s.fake.cdn(slow["url"].(string), response{status: 200, chunks: [][]byte{[]byte("PNG")}, stall: 5 * time.Second})
	out := filepath.Join(s.home, "out")
	started := time.Now()
	status, stdout, stderr := s.run("attachments", "#ops", messageOne, "--out", out)
	code(t, status, 1, stdout, stderr)
	contains(t, stdout, "failed slow.png  6 bytes  image/png  message "+messageOne+": download failed: timed out")
	contains(t, stderr, "1 attachment(s) not saved: slow.png: download failed: timed out")
	equal(t, dirNames(t, out), []string(nil))
	if elapsed := time.Since(started); elapsed > 4*time.Second {
		t.Errorf("the stalled download held the command %v", elapsed)
	}
}

// fnmatchCase against Python 3.14's fnmatch.fnmatchcase: which of the names each pattern matches (recorded; "[^"
// is no negation, "\\" and "/" are ordinary characters, hyphens and empty ranges as translate reads them).
func TestContentTypePatternsMatchLikeFnmatch(t *testing.T) {
	names := []string{"image/png", "text/plain", "b", "a", "^", "-", "c", "e", "d", "z", "]", "[", "\\", "a\\b", "ab", "a\\c", "a*", "/", "image/jpeg", "image/gif", "[a", "x[", "a/b", "0", "/x", "%", "+", ","}
	recorded := []struct {
		pattern string
		matches []string
	}{
		{"image/*", []string{"image/png", "image/jpeg", "image/gif"}},
		{"text/plain", []string{"text/plain"}},
		{"[^a]", []string{"a", "^"}},
		{"[^a]*", []string{"a", "^", "a\\b", "ab", "a\\c", "a*", "a/b"}},
		{"[!a]", []string{"b", "^", "-", "c", "e", "d", "z", "]", "[", "\\", "/", "0", "%", "+", ","}},
		{"[!a]*", []string{"image/png", "text/plain", "b", "^", "-", "c", "e", "d", "z", "]", "[", "\\", "/", "image/jpeg", "image/gif", "[a", "x[", "0", "/x", "%", "+", ","}},
		{"[a-c]", []string{"b", "a", "c"}},
		{"[!a-c]", []string{"^", "-", "e", "d", "z", "]", "[", "\\", "/", "0", "%", "+", ","}},
		{"[z-a]", []string{}},
		{"[!z-a]", []string{"b", "a", "^", "-", "c", "e", "d", "z", "]", "[", "\\", "/", "0", "%", "+", ","}},
		{"[a-]", []string{"a", "-"}},
		{"[-a]", []string{"a", "-"}},
		{"[!-a]", []string{"b", "^", "c", "e", "d", "z", "]", "[", "\\", "/", "0", "%", "+", ","}},
		{"[a-c-e]", []string{"b", "a", "-", "c", "e"}},
		{"[a-bc-d]", []string{"b", "a", "c", "d"}},
		{"[\\]", []string{"\\"}},
		{"a\\b", []string{"a\\b"}},
		{"a\\*", []string{"a\\b", "a\\c"}},
		{"[a/]", []string{"a", "/"}},
		{"image/[pj]*", []string{"image/png", "image/jpeg"}},
		{"[]]", []string{"]"}},
		{"[!]]", []string{"b", "a", "^", "-", "c", "e", "d", "z", "[", "\\", "/", "0", "%", "+", ","}},
		{"[", []string{"["}},
		{"[a", []string{"[a"}},
		{"*[", []string{"[", "x["}},
		{"[[]", []string{"["}},
		{"[a[b]", []string{"b", "a", "["}},
		{"[^^]", []string{"^"}},
		{"?/*", []string{"a/b"}},
		{"[--0]", []string{"-", "/", "0"}},
		{"[a-c-]", []string{"b", "a", "-", "c"}},
		{"[%--]", []string{"-", "%", "+", ","}},
	}
	for _, c := range recorded {
		var matches []string
		for _, name := range names {
			if fnmatchCase(name, c.pattern) {
				matches = append(matches, name)
			}
		}
		equal(t, matches, append([]string(nil), c.matches...), c.pattern)
	}
}
