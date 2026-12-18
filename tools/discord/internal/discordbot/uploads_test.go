package discordbot

// Uploads (send --attach) (the former Python suite test_discord_cli.py, one test each).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"mime/multipart"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// files writes files in the suite's home, named by key; it returns their paths in order.
func (s *suite) files(names []string, contents ...[]byte) []string {
	s.t.Helper()
	var paths []string
	for index, name := range names {
		path := filepath.Join(s.home, name)
		if err := os.WriteFile(path, contents[index], 0o600); err != nil {
			s.t.Fatal(err)
		}
		paths = append(paths, path)
	}
	return paths
}

func attachmentFixture(n int, filename string, size int, contentType, host string) m {
	if contentType == "" {
		contentType = "image/png"
	}
	if host == "" {
		host = "cdn.discordapp.com"
	}
	link := fmt.Sprintf("https://%s/attachments/%s/80000000000000000%d/x?ex=1&is=2&hm=SIGNED%d", host, ops, n, n)
	return m{"id": fmt.Sprintf("80000000000000000%d", n), "filename": filename, "size": size,
		"content_type": contentType, "url": link,
		"proxy_url": strings.Replace(link, "cdn.discordapp.com", "media.discordapp.net", 1)}
}

func TestMultipartBodyHasPayloadJSONThenEachFile(t *testing.T) {
	uploads := []Upload{newUpload("report.pdf", []byte("%PDF-1.7 binary \x00\xff")),
		newUpload("Notes Q3.docx", []byte("PK\x03\x04")), newUpload("odd\"name\r\n.bin", []byte{}),
		newUpload("blob.unknownext", []byte("x"))}
	contentType, body, err := multipartBody(newObject("content", "here"), uploads)
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`^multipart/form-data; boundary=(discord-cli-[0-9a-f]{32})$`).FindStringSubmatch(contentType)
	if match == nil {
		t.Fatalf("content type %q", contentType)
	}
	boundary := match[1]
	equal(t, bytes.HasPrefix(body, []byte("--"+boundary+"\r\n")), true, "starts with the boundary")
	equal(t, bytes.HasSuffix(body, []byte("\r\n--"+boundary+"--\r\n")), true, "ends with the closing boundary")
	equal(t, bytes.Count(body, []byte("--"+boundary+"\r\n")), 5, "payload_json + 4 files")
	contains(t, string(body), "name=\"files[2]\"; filename=\"odd%22name%0D%0A.bin\"\r\n")
	reader := multipart.NewReader(bytes.NewReader(body), boundary)
	var parts []*multipart.Part
	var datas [][]byte
	for {
		p, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatalf("not a clean multipart body: %v", err)
		}
		data, _ := io.ReadAll(p)
		parts, datas = append(parts, p), append(datas, data)
	}
	var names []string
	for _, p := range parts {
		names = append(names, p.FormName())
	}
	equal(t, names, []string{"payload_json", "files[0]", "files[1]", "files[2]", "files[3]"})
	equal(t, jsonValue(t, string(datas[0])), jsonValue(t, `{"content": "here", "attachments": [
		{"id": 0, "filename": "report.pdf"}, {"id": 1, "filename": "Notes Q3.docx"},
		{"id": 2, "filename": "odd\"name\r\n.bin"}, {"id": 3, "filename": "blob.unknownext"}]}`))
	equal(t, parts[0].Header.Get("Content-Type"), "application/json")
	equal(t, []string{parts[1].FileName(), parts[1].Header.Get("Content-Type"), string(datas[1]),
		parts[2].FileName(), parts[2].Header.Get("Content-Type"), string(datas[2])},
		[]string{"report.pdf", "application/pdf", "%PDF-1.7 binary \x00\xff", "Notes Q3.docx",
			"application/vnd.openxmlformats-officedocument.wordprocessingml.document", "PK\x03\x04"})
	equal(t, []string{uploads[2].ContentType, uploads[3].ContentType},
		[]string{"application/octet-stream", "application/octet-stream"})
	equal(t, asJSON(t, uploads[0].describe()), jsonValue(t, `{"filename": "report.pdf", "size": 18, "content_type": "application/pdf"}`))
}

func TestSendAttachesFilesInOneMultipartMessage(t *testing.T) {
	s := newSuite(t)
	paths := s.files([]string{"report.pdf", "notes.docx"}, []byte("%PDF-1.7\n\x00\x01"), []byte("PK\x03\x04docx"))
	pdf, docx := paths[0], paths[1]
	sent := m{"id": "400000000000000050", "content": "here", "attachments": []any{
		attachmentFixture(1, "report.pdf", 11, "application/pdf", ""),
		attachmentFixture(2, "notes.docx", 8, "application/zip", "")}}
	s.fake.route("POST", "/channels/"+ops+"/messages", ok(sent))
	status, stdout, stderr := s.run("send", "#ops", "here", "--attach", pdf, "--attach", docx, "--reply-to", messageX9)
	code(t, status, 0, stderr)
	equal(t, strings.TrimSpace(stdout), "sent 400000000000000050 to #ops ("+ops+") with report.pdf (11 bytes), notes.docx (8 bytes)")
	equal(t, s.fake.mutations(), []string{"POST /channels/" + ops + "/messages"})
	last := s.fake.last()
	equal(t, last.Headers.Get("Authorization"), "Bot "+token)
	equal(t, last.Body, jsonValue(t, `{"content": "here", "allowed_mentions": {"parse": ["users", "roles"], "replied_user": true},
		"message_reference": {"message_id": "`+messageX9+`", "fail_if_not_exists": false},
		"attachments": [{"id": 0, "filename": "report.pdf"}, {"id": 1, "filename": "notes.docx"}]}`))
	equal(t, last.Parts[1:], []part{
		{"files[0]", "report.pdf", "application/pdf", []byte("%PDF-1.7\n\x00\x01")},
		{"files[1]", "notes.docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
			[]byte("PK\x03\x04docx")}})
	// --json: the message id and each file's name and size, never the signed URLs unless --show-url.
	status, stdout, _ = s.run("--json", "send", "#ops", "--attach", pdf)
	code(t, status, 0)
	lacks(t, stdout, "SIGNED")
	result := jsonValue(t, stdout).(map[string]any)
	equal(t, result["id"], "400000000000000050")
	var files []string
	for _, a := range result["attachments"].([]any) {
		files = append(files, fmt.Sprint(a.(map[string]any)["filename"], a.(map[string]any)["size"]))
	}
	equal(t, files, []string{"report.pdf11", "notes.docx8"})
	if _, has := s.fake.last().Body.(map[string]any)["content"]; has {
		t.Errorf("no text: the files alone, got %v", s.fake.last().Body)
	}
	_, stdout, _ = s.run("--json", "send", "#ops", "--attach", pdf, "--show-url")
	contains(t, stdout, "SIGNED1")
	// A thread id is a target as for text; a 403 names the thread permissions, Attach Files included.
	thread := m{"id": threadID, "name": "daily", "type": 11, "parent_id": ops, "guild_id": alpha}
	s.fake.route("GET", "/channels/"+threadID, ok(thread))
	status, _, _ = s.run("send", threadID, "--attach", pdf)
	code(t, status, 0)
	mutations := s.fake.mutations()
	equal(t, mutations[len(mutations)-1], "POST /channels/"+threadID+"/messages")
	s.fake.route("POST", "/channels/"+threadID+"/messages", response{status: 403, body: m{"message": "Missing Permissions", "code": 50013}})
	status, _, stderr = s.run("send", threadID, "--attach", pdf)
	code(t, status, 1)
	contains(t, stderr, "Send Messages in Threads and Attach Files")
	lacks(t, stderr, token)
}

func TestAttachmentsAreCheckedBeforeAnyRequest(t *testing.T) {
	s := newSuite(t)
	paths := s.files([]string{"report.pdf", "big.bin"}, bytes.Repeat([]byte("x"), 600), bytes.Repeat([]byte("y"), 1200))
	pdf, big := paths[0], paths[1]
	os.Mkdir(filepath.Join(s.home, "dir"), 0o700)
	type check struct {
		extra   []string
		message string // "": accepted
	}
	var eleven []string
	for range 11 {
		eleven = append(eleven, "--attach", pdf)
	}
	cases := []check{
		{[]string{"--attach", filepath.Join(s.home, "missing.pdf")}, "missing.pdf: no such file"},
		{[]string{"--attach", filepath.Join(s.home, "dir")}, "dir: not a regular file"},
		{eleven, "11 attachments; Discord allows 10 per message"},
		{[]string{"--attach", pdf, "--attach", big, "--max-bytes", "1k"}, "big.bin: 1200 bytes, over --max-bytes 1024"},
		{[]string{"--attach", pdf, "", "--attach", pdf}, ""}, // an empty text with files is no text, not an error
	}
	if os.Geteuid() != 0 { // root reads anything
		locked := s.files([]string{"locked.txt"}, []byte("secret"))[0]
		os.Chmod(locked, 0)
		t.Cleanup(func() { os.Chmod(locked, 0o600) })
		cases = append(cases, check{[]string{"--attach", locked}, "locked.txt: not readable"})
	}
	for _, c := range cases {
		s.fake.clear()
		status, _, stderr := s.run(append(append([]string{"send", "#ops"}, c.extra...), "--dry-run")...)
		if c.message == "" {
			code(t, status, 0, stderr)
			continue
		}
		code(t, status, 2, stderr)
		contains(t, stderr, c.message)
		equal(t, len(s.fake.all()), 0, "nothing is requested, not even the channel lookup")
	}
	// The limit is per file (two files may exceed it together) ...
	status, _, _ := s.run("send", "#ops", "--attach", pdf, "--attach", pdf, "--max-bytes", "1k", "--dry-run")
	code(t, status, 0)
	// ... and by default the server's, from its boost tier: 20 MiB without boosts, 50 MiB at tier 2.
	// A sparse file uses no disk space; only GET lookups run before the refusal.
	const mib = 1024 * 1024
	os.Truncate(big, 20*mib+1)
	s.fake.route("GET", "/guilds/"+alpha, ok(m{"id": alpha, "name": "Alpha", "premium_tier": 0}))
	status, _, stderr := s.run("send", "#ops", "--attach", big)
	code(t, status, 2)
	contains(t, stderr, fmt.Sprintf("big.bin: %d bytes, over 20 MiB, the per-file upload limit of Alpha (boost tier 0;", 20*mib+1))
	equal(t, s.fake.last().Path, "/guilds/"+alpha)
	s.fake.route("GET", "/guilds/"+alpha, ok(m{"id": alpha, "name": "Alpha", "premium_tier": 2}))
	status, _, _ = s.run("send", "#ops", "--attach", big, "--dry-run")
	code(t, status, 0)
	os.Truncate(big, 50*mib+1)
	_, _, stderr = s.run("send", "#ops", "--attach", big)
	contains(t, stderr, "over 50 MiB, the per-file upload limit of Alpha (boost tier 2;")
	status, _, _ = s.run("send", "#ops", "--attach", big, "--max-bytes", "60m", "--dry-run")
	code(t, status, 0)
	status, _, _ = s.run("send", "#ops", "--attach", big, "--max-bytes", "lots") // argparse's usage error
	code(t, status, 2)
	equal(t, s.fake.mutations(), []string(nil))
}

func TestSendAttachDryRunListsEachFileAndSendsNothing(t *testing.T) {
	s := newSuite(t)
	paths := s.files([]string{"report.pdf", "data.xyz"}, bytes.Repeat([]byte("%PDF"), 3), make([]byte, 5))
	pdf, blob := paths[0], paths[1]
	status, stdout, _ := s.run("--dry-run", "send", "#ops", "see attached", "--attach", pdf, "--attach", blob)
	code(t, status, 0)
	contains(t, stdout, "dry run: would send a message with 2 attachments to #ops ("+ops+")")
	contains(t, stdout, `"content": "see attached"`)
	contains(t, stdout, "  attach: report.pdf  12 bytes  application/pdf")
	contains(t, stdout, "  attach: data.xyz  5 bytes  application/octet-stream")
	_, stdout, _ = s.run("--dry-run", "--json", "send", "#ops", "--attach", pdf)
	var plan map[string]any
	if err := json.Unmarshal([]byte(stdout), &plan); err != nil {
		t.Fatal(err)
	}
	equal(t, plan["attachments"], jsonValue(t, `[{"filename": "report.pdf", "size": 12, "content_type": "application/pdf"}]`))
	if _, has := plan["body"].(map[string]any)["content"]; has {
		t.Errorf("no content without text: %v", plan["body"])
	}
	equal(t, s.fake.mutations(), []string(nil))
	lacks(t, stdout, token)
}

func TestTooLargeUploadsGetAReadableError(t *testing.T) {
	s := newSuite(t)
	pdf := s.files([]string{"report.pdf"}, []byte("%PDF"))[0]
	for _, answer := range []response{{status: 413, body: []byte("<html>413 Request Entity Too Large</html>")},
		{status: 400, body: m{"message": "Request entity too large", "code": 40005}}} {
		s.fake.route("POST", "/channels/"+ops+"/messages", answer)
		status, _, stderr := s.run("send", "#ops", "--attach", pdf)
		code(t, status, 1)
		contains(t, stderr, fmt.Sprintf("HTTP %d: an attachment is over Discord's upload limit for this server", answer.status))
	}
}

// A --max-bytes past int64 limits nothing, as the Python's unbounded int: it neither wraps to a small or negative
// limit (17179869184g is 2**64 bytes, 0 once wrapped) nor is a bad size.
func TestAHugeMaxBytesLimitsNothing(t *testing.T) {
	for _, text := range []string{"17179869184g", "9223372036854775807k", "99999999999999999999", "8796093022209m"} {
		size, err := parseSize(text)
		equal(t, []any{size, err}, []any{int64(math.MaxInt64), error(nil)}, text)
	}
	equal(t, func() int64 { size, _ := parseSize("8589934591g"); return size }(), int64(8589934591<<30))
	s := newSuite(t)
	pdf := s.files([]string{"report.pdf"}, []byte("%PDF"))[0]
	for _, text := range []string{"17179869184g", "99999999999999999999"} {
		status, _, stderr := s.run("send", "#ops", "--attach", pdf, "--max-bytes", text, "--dry-run")
		code(t, status, 0, stderr)
	}
	equal(t, s.fake.mutations(), []string(nil))
}
