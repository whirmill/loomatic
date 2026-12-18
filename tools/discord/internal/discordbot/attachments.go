package discordbot

// Attachment downloads (the Python's attachments module).

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// expandUser is Path.expanduser(): a leading ~ or ~/ is the home directory.
func expandUser(name string) string {
	if name == "~" || strings.HasPrefix(name, "~/") {
		if home, ok := os.LookupEnv("HOME"); ok {
			return strings.TrimRight(home, "/") + name[1:]
		}
		if home, err := os.UserHomeDir(); err == nil {
			return home + name[1:]
		}
	}
	return name
}

// pathText is str(Path(name)): repeated and trailing slashes and "." parts dropped.
func pathText(name string) string {
	if name == "" {
		return "."
	}
	absolute := strings.HasPrefix(name, "/")
	var parts []string
	for _, part := range strings.Split(name, "/") {
		if part != "" && part != "." {
			parts = append(parts, part)
		}
	}
	text := strings.Join(parts, "/")
	switch {
	case absolute && strings.HasPrefix(name, "//") && !strings.HasPrefix(name, "///"):
		return "//" + text
	case absolute:
		return "/" + text
	case text == "":
		return "."
	}
	return text
}

// fnmatchCase is fnmatch.fnmatchcase (Python 3.14's translate): shell patterns (*, ?, [seq], [!seq]) on the whole
// name, case-sensitive; "/" and "\\" are ordinary characters, "[^" is no negation and a "[" without a closing "]" is
// literal.
func fnmatchCase(name, pattern string) bool { return fnmatchRunes([]rune(name), []rune(pattern)) }

func fnmatchRunes(name, pattern []rune) bool {
	for len(pattern) > 0 {
		switch pattern[0] {
		case '*':
			for index := 0; index <= len(name); index++ {
				if fnmatchRunes(name[index:], pattern[1:]) {
					return true
				}
			}
			return false
		case '?':
			if len(name) == 0 {
				return false
			}
			name, pattern = name[1:], pattern[1:]
		case '[':
			end := 1
			if end < len(pattern) && pattern[end] == '!' {
				end++
			}
			if end < len(pattern) && pattern[end] == ']' {
				end++
			}
			for end < len(pattern) && pattern[end] != ']' {
				end++
			}
			if end >= len(pattern) { // no closing bracket: a literal [
				if len(name) == 0 || name[0] != '[' {
					return false
				}
				name, pattern = name[1:], pattern[1:]
				continue
			}
			if len(name) == 0 || !classMatch(name[0], pattern[1:end]) {
				return false
			}
			name, pattern = name[1:], pattern[end+1:]
		default:
			if len(name) == 0 || name[0] != pattern[0] {
				return false
			}
			name, pattern = name[1:], pattern[1:]
		}
	}
	return len(name) == 0
}

// classMatch is whether r is in a bracket's contents as translate reads them: a leading "!" negates; with a "-",
// the contents split into chunks at the hyphens that make ranges (the one after a range's end is literal), a range
// whose start is past its end is dropped with its ends, and a chunk's other characters are literal ("[!]" left
// empty by that matches any character, an empty one none).
func classMatch(r rune, class []rune) bool {
	chunks := [][]rune{class}
	if slices.Contains(class, '-') {
		chunks = nil
		start, next := 0, 1
		if class[0] == '!' {
			next = 2
		}
		for next < len(class) {
			hyphen := slices.Index(class[next:], '-')
			if hyphen < 0 {
				break
			}
			chunks = append(chunks, class[start:next+hyphen])
			start, next = next+hyphen+1, next+hyphen+3
		}
		if start < len(class) {
			chunks = append(chunks, class[start:])
		} else {
			chunks[len(chunks)-1] = append(slices.Clone(chunks[len(chunks)-1]), '-')
		}
		for index := len(chunks) - 1; index > 0; index-- {
			before, after := chunks[index-1], chunks[index]
			if len(before) > 0 && len(after) > 0 && before[len(before)-1] > after[0] {
				chunks[index-1] = append(slices.Clone(before[:len(before)-1]), after[1:]...)
				chunks = slices.Delete(chunks, index, index+1)
			}
		}
	}
	switch {
	case len(chunks) == 1 && len(chunks[0]) == 0:
		return false
	case len(chunks) == 1 && string(chunks[0]) == "!":
		return true
	}
	negate := chunks[0][0] == '!'
	if negate {
		chunks[0] = chunks[0][1:]
	}
	// The regular expression's class: each chunk's characters, a range across each hyphen between two chunks.
	type item struct {
		char  rune
		joins bool // the hyphen between two chunks
	}
	var items []item
	for index, chunk := range chunks {
		if index > 0 {
			items = append(items, item{'-', true})
		}
		for _, char := range chunk {
			items = append(items, item{char, false})
		}
	}
	found := false
	for index := 0; index < len(items); index++ {
		low := items[index].char
		if index+2 < len(items) && items[index+1].joins && !items[index].joins {
			found = found || (low <= r && r <= items[index+2].char)
			index += 2
			continue
		}
		found = found || low == r
	}
	return found != negate
}

// cmdAttachments downloads messages' attachments into an empty --out directory (a read: no --yes; --dry-run lists
// them).
func (a *App) cmdAttachments() error {
	outDir := pathText(expandUser(a.args.Out))
	if info, err := os.Stat(outDir); err == nil {
		if !info.IsDir() {
			return usageError(fmt.Sprintf("--out %s exists and is not a directory", outDir))
		}
		entries, err := os.ReadDir(outDir)
		if err != nil {
			return &Unexpected{"PermissionError", fmt.Sprintf("[Errno 13] %s: %s", osErrorText(err), repr(outDir))}
		}
		if len(entries) > 0 {
			return usageError(fmt.Sprintf("--out %s is not empty; give a new or empty directory", outDir))
		}
	}
	var ids []string
	seenIDs := map[string]bool{}
	for _, id := range a.args.Messages {
		if !seenIDs[id] {
			seenIDs[id] = true
			ids = append(ids, id)
		}
	}
	var bad []string
	for _, id := range ids {
		if !snowflake.MatchString(id) {
			bad = append(bad, id)
		}
	}
	if len(bad) > 0 {
		return usageError("not a message id: " + strings.Join(bad, ", "))
	}
	channel, err := a.client.channel(a.args.Channel, a.args.Guild, messageChannelTypes, true)
	if err != nil {
		return err
	}
	var messages []any
	for _, id := range ids {
		message, err := a.client.request("GET", "/channels/"+itemStr(channel, "id")+"/messages/"+id, nil, nil, "", nil)
		if err != nil {
			return err
		}
		messages = append(messages, message)
	}
	var patterns []string
	for _, pattern := range a.args.Types {
		patterns = append(patterns, strings.ToLower(strip(pattern)))
	}
	maxBytes := a.args.AttachmentsMaxBytes
	entries := []object{}
	sources := map[int]string{}
	var order []int
	taken := map[string]bool{}
	allowed := strings.Join([]string{cdnHosts[0], cdnHosts[1]}, " or ")
	for _, message := range messages {
		for _, attachment := range orList(get(message, "attachments")) {
			contentType := strings.ToLower(strip(strings.SplitN(orStr(attachment, "content_type"), ";", 2)[0]))
			size := get(attachment, "size")
			var typeValue any
			if contentType != "" {
				typeValue = contentType
			}
			entry := newObject("message_id", item(message, "id"), "attachment_id", get(attachment, "id"),
				"filename", get(attachment, "filename"), "size", size, "content_type", typeValue, "path", nil)
			if a.args.ShowURL {
				entry.Set("url", get(attachment, "url")).Set("proxy_url", get(attachment, "proxy_url"))
			}
			source := ""
			for _, candidate := range []any{get(attachment, "url"), get(attachment, "proxy_url")} {
				if text, ok := candidate.(string); ok && cdnURLAllowed(text) {
					source = text
					break
				}
			}
			matchesType := len(patterns) == 0
			for _, pattern := range patterns {
				if fnmatchCase(contentType, pattern) {
					matchesType = true
					break
				}
			}
			sizeNumber, sizeIsInt := asInt(size)
			sizeIsInt = sizeIsInt && isNumber(size) && isIntValue(size)
			switch {
			case !matchesType:
				shown := contentType
				if shown == "" {
					shown = "unknown"
				}
				entry.Set("status", "skipped").Set("reason", fmt.Sprintf("content type %s does not match --type", shown))
			case sizeIsInt && sizeNumber > maxBytes:
				entry.Set("status", "refused").Set("reason", fmt.Sprintf("%d bytes is over --max-bytes %d", sizeNumber,
					maxBytes))
			case source == "":
				entry.Set("status", "refused").Set("reason", "not an https URL on "+allowed)
			default:
				name := uniqueFilename(safeFilename(orStr(attachment, "filename"),
					"attachment-"+str(get(attachment, "id"))), taken)
				status := "pending"
				if a.args.DryRun {
					status = "would save"
				}
				entry.Set("path", pathText(outDir+"/"+name)).Set("status", status)
				sources[len(entries)] = source
				order = append(order, len(entries))
			}
			entries = append(entries, entry)
		}
	}
	if !a.args.DryRun {
		// Path.mkdir(mode=0o700, parents=True, exist_ok=True): missing parents get the default mode.
		if err := os.MkdirAll(filepath.Dir(outDir), 0o777); err != nil {
			return &Unexpected{"OSError", osErrorText(err)}
		}
		if err := os.Mkdir(outDir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return &Unexpected{"OSError", osErrorText(err)}
		}
		root, err := filepath.Abs(outDir)
		if err == nil {
			root, err = filepath.EvalSymlinks(root)
		}
		if err != nil {
			return &Unexpected{"OSError", osErrorText(err)}
		}
		for _, index := range order {
			entry := entries[index]
			target := filepath.Join(root, path.Base(itemStr(entry, "path")))
			if filepath.Dir(target) != root { // safeFilename makes this impossible; never write outside --out
				return discordError("refusing to write outside " + root)
			}
			size, err := a.download(sources[index], target)
			var discord *DiscordError
			switch {
			case err == nil:
				entry.Set("size", size).Set("status", "saved").Set("path", target)
			case errors.As(err, &discord):
				entry.Set("status", "failed").Set("reason", discord.Message).Set("path", nil)
			default:
				return err
			}
		}
	}
	var lines []string
	for _, entry := range entries {
		typeText := orStr(entry, "content_type")
		if typeText == "" {
			typeText = "unknown type"
		}
		what := fmt.Sprintf("%s bytes  %s  message %s", str(get(entry, "size")), typeText, itemStr(entry, "message_id"))
		status := itemStr(entry, "status")
		if status == "saved" || status == "would save" {
			lines = append(lines, fmt.Sprintf("%s %s  %s", status, itemStr(entry, "path"), what))
		} else {
			lines = append(lines, fmt.Sprintf("%s %s  %s: %s", status, itemStr(entry, "filename"), what,
				itemStr(entry, "reason")))
		}
		for _, key := range []string{"url", "proxy_url"} {
			if value := get(entry, key); truthy(value) {
				lines = append(lines, fmt.Sprintf("  %s: %s", key, str(value)))
			}
		}
	}
	if len(lines) == 0 {
		lines = []string{"no attachments in message " + strings.Join(ids, ", ")}
	}
	data := make([]any, len(entries))
	for index, entry := range entries {
		data[index] = entry
	}
	a.emit(newObject("out_dir", outDir, "dry_run", a.args.DryRun, "attachments", data), lines...)
	var unsaved []string
	for _, entry := range entries {
		if status := itemStr(entry, "status"); status == "refused" || status == "failed" {
			unsaved = append(unsaved, fmt.Sprintf("%s: %s", str(get(entry, "filename")), itemStr(entry, "reason")))
		}
	}
	if len(unsaved) > 0 {
		return discordError(fmt.Sprintf("%d attachment(s) not saved: %s", len(unsaved), strings.Join(unsaved, "; ")))
	}
	return nil
}

func bigInt(value int64) *big.Int { return big.NewInt(value) }

// isIntValue reports a Python int (or bool): isinstance(size, int).
func isIntValue(value any) bool {
	switch v := value.(type) {
	case bool, int, int64:
		return true
	case interface{ IsInt() bool }:
		return v.IsInt()
	}
	return false
}

// download streams one CDN file to a temporary file in target's directory, then renames it. No bot token is sent.
func (a *App) download(source, target string) (int64, error) {
	limit := a.args.AttachmentsMaxBytes
	limited, server := 0, 0
	deadline := a.client.clock() + downloadDeadline
	for {
		status, headers, body, err := a.fetch(a.ctx, source, map[string]string{"User-Agent": UserAgent})
		if err != nil {
			return 0, err
		}
		closeBody := func() {
			if body != nil {
				body.Close()
			}
		}
		if status == 429 {
			closeBody()
			limited++
			retry, ok := pyFloat(headersGet(headers, "retry-after", "1"))
			if !ok {
				retry = 1
			}
			if limited > maxRateLimitRetries || retry > maxRateLimitWait {
				return 0, discordError(fmt.Sprintf("the CDN rate limited the download (retry after %s s)",
					formatFixed0(retry)))
			}
			if err := a.client.sleep(retry); err != nil {
				return 0, err
			}
			continue
		}
		if status >= 500 && server < maxServerRetries {
			closeBody()
			server++
			if err := a.client.sleep(math.Min(math.Pow(2, float64(server)), 8)); err != nil {
				return 0, err
			}
			continue
		}
		if status < 200 || status >= 300 {
			closeBody()
			hint := ""
			if status == 401 || status == 403 || status == 404 {
				hint = " (the signed URL may have expired)"
			}
			return 0, discordError(fmt.Sprintf("CDN HTTP %d%s", status, hint))
		}
		length := headers["content-length"]
		if isDigits(length) {
			if size, _ := parseDecimal(length); size.Cmp(bigInt(limit)) > 0 {
				closeBody()
				return 0, discordError(fmt.Sprintf("%s bytes is over --max-bytes %d", length, limit))
			}
		}
		defer closeBody()
		return a.stream(body, target, limit, deadline)
	}
}

// stream writes the body to a temporary file beside target, within limit bytes and the deadline, then renames it
// to target (never over an existing file); the partial file is always removed.
func (a *App) stream(body io.Reader, target string, limit int64, deadline float64) (int64, error) {
	file, err := os.CreateTemp(filepath.Dir(target), ".part-")
	if err != nil {
		return 0, discordError("download failed: " + osErrorText(err))
	}
	temp := file.Name()
	defer os.Remove(temp)
	total := int64(0)
	buffer := make([]byte, downloadChunk)
	for body != nil {
		count, readErr := body.Read(buffer)
		if count > 0 {
			total += int64(count)
			if total > limit {
				file.Close()
				return 0, discordError(fmt.Sprintf("stopped past --max-bytes %d; the partial file was deleted", limit))
			}
			if a.client.clock() > deadline {
				file.Close()
				return 0, discordError(fmt.Sprintf("the download took over %.0f s; the partial file was deleted",
					downloadDeadline))
			}
			if _, err := file.Write(buffer[:count]); err != nil {
				file.Close()
				return 0, discordError("download failed: " + osErrorText(err))
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			file.Close()
			if a.ctx.Err() != nil {
				return 0, a.ctx.Err()
			}
			var discord *DiscordError
			if errors.As(readErr, &discord) {
				return 0, discord
			}
			if errors.Is(readErr, errTimedOut) || errors.Is(readErr, context.DeadlineExceeded) {
				return 0, discordError("download failed: timed out")
			}
			return 0, discordError("download failed: " + readErr.Error())
		}
	}
	if err := file.Close(); err != nil {
		return 0, discordError("download failed: " + osErrorText(err))
	}
	if _, err := os.Lstat(target); err == nil {
		return 0, discordError(target + " appeared during the download; not overwritten")
	}
	if err := os.Rename(temp, target); err != nil {
		return 0, discordError("download failed: " + osErrorText(err))
	}
	return total, nil
}
