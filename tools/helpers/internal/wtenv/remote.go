package wtenv

// wt-env push and status (#411, delivery 2): this machine's primary checkout of a repository against the primary
// checkout of the same normalized origin on a saved machine, through `lane env-files --machine <label>` (the
// forwarding channel `lane` reaches a saved machine by: no remote shell of its own). The request goes to lane on
// stdin, never on a command line; the target checks and writes (internal/envfiles.Serve). This machine is the
// reference: nothing is pulled, and only states and key names come back.

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/whirmill/loomatic/internal/clones"
	"github.com/whirmill/loomatic/internal/envfiles"
	"github.com/whirmill/loomatic/tools/helpers/internal/py"
)

// ExitDiffers is status's exit when a file differs or is missing on one side.
const ExitDiffers = 3

// source is a repository to push or compare: its normalized origin and this machine's primary checkout of it.
type source struct{ origin, checkout string }

func (t *tool) getenv(key string) string {
	value, _ := py.Getenv(t.deps.Environ, key)
	return value
}

// originOf is the normalized origin of the checkout at dir ("" when it has no network origin): its own
// remote.origin.url, as the clone locator reads it on the other machine, never rewritten by this machine's insteadOf.
func (t *tool) originOf(dir string) string {
	url, code, err := t.git(dir, "config", "--local", "--get", "remote.origin.url")
	if err != nil || code != 0 {
		return ""
	}
	return clones.Normalize(strings.TrimSpace(url))
}

// sources are the repositories args name (default: the current one): a remote URL or host/owner/repo (this machine's
// one clone of it under the sources root, by the clone locator), or the path of a checkout (its primary checkout).
func (t *tool) sources(args []string) ([]source, error) {
	var found []source
	add := func(item source) {
		if !slices.ContainsFunc(found, func(other source) bool { return other.origin == item.origin }) {
			found = append(found, item)
		}
	}
	fromCheckout := func(dir string) error {
		repo, err := envfiles.Locate(t.git, dir)
		if err != nil {
			return refuse("%s: %s", dir, err)
		}
		origin := t.originOf(repo.Primary)
		if origin == "" {
			return refuse("%s has no network origin: its clone on the saved machine is matched by it", repo.Primary)
		}
		add(source{origin, repo.Primary})
		return nil
	}
	if len(args) == 0 {
		dir := t.deps.Dir
		if dir == "" {
			dir = "."
		}
		if err := fromCheckout(dir); err != nil {
			return nil, err
		}
		return found, nil
	}
	for _, text := range args {
		if strings.HasPrefix(text, "/") || strings.HasPrefix(text, ".") || strings.HasPrefix(text, "~") {
			dir := text
			if dir == "~" || strings.HasPrefix(dir, "~/") {
				dir = filepath.Join(t.home, strings.TrimPrefix(dir, "~"))
			} else if !filepath.IsAbs(dir) && t.deps.Dir != "" {
				dir = filepath.Join(t.deps.Dir, dir)
			}
			if err := fromCheckout(dir); err != nil {
				return nil, err
			}
			continue
		}
		origin := clones.Normalize(text)
		if origin == "" {
			return nil, refuse("%q is no network origin: give a remote URL, host/owner/repo or the path of a checkout",
				clones.Redact(text))
		}
		root, err := clones.SourcesRoot(t.getenv)
		if err != nil {
			return nil, err
		}
		paths, err := clones.Locate(root, origin)
		if err != nil {
			return nil, err
		}
		if len(paths) != 1 {
			return nil, refuse("%d clones of %s under %s here: give the path of the one to send from", len(paths),
				origin, root)
		}
		add(source{origin, paths[0]})
	}
	return found, nil
}

// notice says a line of push or status: on stdout, or on stderr with --json, whose stdout is only JSON (review
// finding 3).
func (t *tool) notice(asJSON bool, format string, args ...any) {
	if asJSON {
		fmt.Fprintf(t.deps.Stderr, "wt-env: "+format+"\n", args...)
		return
	}
	t.say(format, args...)
}

// shown is a string the target answered, its control characters escaped: a crafted answer never drives this
// terminal (review hardening note 1).
func shown(text string) string {
	var out strings.Builder
	for _, r := range text {
		if unicode.IsControl(r) || r == utf8.RuneError || unicode.Is(unicode.Cf, r) {
			quoted := strconv.QuoteRune(r)
			out.WriteString(quoted[1 : len(quoted)-1])
			continue
		}
		out.WriteRune(r)
	}
	return out.String()
}

func shownAll(texts []string) []string {
	out := make([]string, len(texts))
	for index, text := range texts {
		out[index] = shown(text)
	}
	return out
}

// selected are the checkout's files wt-env sends or compares, read confined to it; staging and production ones are
// named and left out.
func (t *tool) selected(checkout string, asJSON bool) ([]string, map[string][]byte, error) {
	files, err := envfiles.Candidates(t.git, checkout)
	if err != nil {
		return nil, nil, err
	}
	var paths []string
	data := map[string][]byte{}
	for _, file := range files {
		if file.Name.Restricted {
			t.notice(asJSON, "leaving out %s: it names staging or production", file.Path)
			continue
		}
		bytes, ok, err := envfiles.ReadFileMax(checkout, file.Path, envfiles.MaxFile)
		if err != nil {
			return nil, nil, fmt.Errorf("cannot read %s in %s: %w", file.Path, checkout, err)
		}
		if !ok {
			continue // gone or replaced by a link since Candidates
		}
		if len(bytes) > envfiles.MaxFile {
			return nil, nil, refuse("%s is above the %d-byte bound of a .env file; nothing was sent", file.Path,
				envfiles.MaxFile)
		}
		paths = append(paths, file.Path)
		data[file.Path] = bytes
	}
	return paths, data, nil
}

// laneEnvFiles sends a request to the saved machine through `lane env-files` (the request on its stdin): the answer
// and lane's exit code. lane's own messages go to stderr as they come.
func (t *tool) laneEnvFiles(machine string, request *envfiles.Request) (*envfiles.Response, int, error) {
	found := py.Which("lane", t.deps.Environ)
	if found == "" {
		return nil, 0, errors.New("lane is not on PATH (the mux component): it is how wt-env reaches a saved machine")
	}
	payload, err := json.Marshal(request)
	if err != nil {
		return nil, 0, err
	}
	command := exec.Command(found, "env-files", "--machine="+machine)
	command.Args[0] = "lane"
	command.Env = t.deps.Environ
	command.Stdin = bytes.NewReader(payload)
	var stdout bytes.Buffer
	command.Stdout, command.Stderr = &stdout, t.deps.Stderr
	err = command.Run()
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		return nil, 0, err
	}
	response := &envfiles.Response{}
	if stdout.Len() == 0 || json.Unmarshal(stdout.Bytes(), response) != nil || response.Op != request.Op {
		return nil, code, refuse("lane env-files on %s gave no answer (exit %d)", machine, code)
	}
	return response, code, nil
}

func keyList(label string, keys []string) string {
	if len(keys) == 0 {
		return ""
	}
	return "; " + label + ": " + strings.Join(shownAll(keys), ", ")
}

func keyChanges(outcome envfiles.Outcome) string {
	return keyList("keys only here", outcome.OnlyHere) + keyList("keys only there", outcome.OnlyThere) +
		keyList("changed keys", outcome.Changed)
}

func (t *tool) push(machine string, overwrite, asJSON bool, args []string) (int, error) {
	sources, err := t.sources(args)
	if err != nil {
		return 0, err
	}
	code := 0
	results := []*envfiles.Response{}
	for _, item := range sources {
		paths, data, err := t.selected(item.checkout, asJSON)
		if err != nil {
			return 0, err
		}
		if len(paths) == 0 {
			t.notice(asJSON, "nothing to send from %s", item.checkout)
			continue
		}
		request := &envfiles.Request{Op: envfiles.OpPush, Origin: item.origin, Overwrite: overwrite}
		for _, rel := range paths {
			request.Files = append(request.Files, envfiles.Outgoing{Path: rel, Data: data[rel]})
		}
		response, laneCode, err := t.laneEnvFiles(machine, request)
		if err != nil {
			return 0, err
		}
		if laneCode != 0 || response.Held() {
			code = ExitFail
		}
		results = append(results, response)
		if asJSON {
			continue
		}
		where := machine + ":" + shown(response.Clone)
		for _, file := range response.Files {
			rel := shown(file.Path)
			switch file.State {
			case envfiles.Written:
				t.say("sent %s to %s (%d keys)", rel, where, len(file.Keys))
			case envfiles.Same:
				t.say("%s: already the same in %s", rel, where)
			case envfiles.Differs:
				t.say("%s: differs in %s, not overwritten (--overwrite replaces it, keeping a backup there)%s",
					rel, where, keyChanges(file))
			case envfiles.Replaced:
				t.say("replaced %s in %s%s; its earlier bytes are kept there in %s", rel, where,
					keyChanges(file), shown(file.Backup))
			default:
				t.say("not sent %s to %s: %s", rel, where, shown(file.Reason))
			}
		}
	}
	if asJSON {
		return code, t.printJSON(map[string]any{"machine": machine, "results": results})
	}
	return code, nil
}

func (t *tool) status(machine string, asJSON bool, args []string) (int, error) {
	sources, err := t.sources(args)
	if err != nil {
		return 0, err
	}
	code := 0
	results := []*envfiles.Response{}
	for _, item := range sources {
		paths, data, err := t.selected(item.checkout, asJSON)
		if err != nil {
			return 0, err
		}
		key := make([]byte, 32) // one-time: the target compares with it and forgets it
		if _, err := rand.Read(key); err != nil {
			return 0, err
		}
		request := &envfiles.Request{Op: envfiles.OpStatus, Origin: item.origin, Key: key,
			Files: []envfiles.Outgoing{}}
		for _, rel := range paths {
			request.Files = append(request.Files, envfiles.Probe(key, rel, data[rel]))
		}
		response, laneCode, err := t.laneEnvFiles(machine, request)
		if err != nil {
			return 0, err
		}
		if laneCode != 0 {
			code = ExitFail
		} else if response.Diverged() && code == 0 {
			code = ExitDiffers
		}
		results = append(results, response)
		if asJSON {
			continue
		}
		where := machine + ":" + shown(response.Clone)
		if len(response.Files) == 0 {
			t.say("no .env files in %s or %s", item.checkout, where)
		}
		for _, file := range response.Files {
			rel := shown(file.Path)
			switch file.State {
			case envfiles.Same:
				t.say("%s: same in %s", rel, where)
			case envfiles.Differs:
				t.say("%s: differs in %s%s", rel, where, keyChanges(file))
			case envfiles.MissingThere:
				t.say("%s: missing in %s", rel, where)
			case envfiles.MissingHere:
				t.say("%s: missing here, present in %s; keys there: %s", rel, where, joinOr(shownAll(file.Keys), "none"))
			default:
				t.say("%s: not compared: %s", rel, shown(file.Reason))
			}
		}
	}
	if asJSON {
		return code, t.printJSON(map[string]any{"machine": machine, "results": results})
	}
	return code, nil
}
