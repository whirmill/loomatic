package envfiles

// A push or a status between machines (#411, delivery 2): `wt-env push|status --machine <label>` sends a Request to
// the primary checkout of the same normalized origin on a saved machine, through `lane env-files` and the forwarding
// channel (the request rides the envelope on stdin, never a command line nor a file); Serve is that machine's side.
// This machine is the reference and nothing is pulled. Serve checks every path itself (the selection by name, the
// clone's ignore rules, real directories only, never a nested repository), writes only inside the clone (os.Root,
// mode 0600) and keeps an overwritten file's earlier bytes in its own state (Backups, 0600, never replacing one).
// A status compares on the target with a one-time key the sender drew: neither a value nor a digest comes back, only
// states and key names.

import (
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/clones"
)

// Ops of a Request.
const (
	OpPush   = "push"
	OpStatus = "status"
)

// MaxFile is the largest file a push carries (a development .env file is a few KiB).
const MaxFile = 1 << 20

// Backups is where a push with --overwrite keeps a replaced file there: <state>/wt-env/backups/<origin>/<time>/<path>.
const Backups = "wt-env/backups"

// Outcome states. A push: written, same, differs (kept: not overwritten without --overwrite), replaced (the earlier
// bytes kept in Backups) or refused. A status: same, differs, missing_there, missing_here or refused.
const (
	Written      = "written"
	Differs      = "differs"
	Replaced     = "replaced"
	Refused      = "refused"
	MissingThere = "missing_there"
	MissingHere  = "missing_here"
)

// Request is what wt-env sends a saved machine. A push's files carry their bytes (Data); a status's carry the file's
// and each value's HMAC-SHA256 with Key, a one-time random key: never a value, never a plain hash.
type Request struct {
	Op        string     `json:"op"`
	Origin    string     `json:"origin"` // normalized, host/owner/repo
	Overwrite bool       `json:"overwrite,omitempty"`
	Key       []byte     `json:"key,omitempty"` // status
	Files     []Outgoing `json:"files"`
}

// Outgoing is one file of a Request.
type Outgoing struct {
	Path   string            `json:"path"`
	Data   []byte            `json:"b64,omitempty"`    // push: the file's bytes
	Digest string            `json:"digest,omitempty"` // status: HMAC(Key, bytes)
	Keys   []string          `json:"keys,omitempty"`   // status: the key names, in order
	Values map[string]string `json:"values,omitempty"` // status: key name -> HMAC(Key, value)
}

// Outcome is one file's result there. Key names only: "here" is the sender's file, "there" the target's.
type Outcome struct {
	Path      string   `json:"path"`
	State     string   `json:"state"`
	Reason    string   `json:"reason,omitempty"`
	Keys      []string `json:"keys"`            // written, replaced: the sent file's; missing_here: the target's
	OnlyHere  []string `json:"keys_only_here"`  // keys the target's file lacks
	OnlyThere []string `json:"keys_only_there"` // keys only the target's file has
	Changed   []string `json:"changed_keys"`    // keys with another value there
	Backup    string   `json:"backup,omitempty"`
}

// Response is the target's answer.
type Response struct {
	Op     string    `json:"op"`
	Origin string    `json:"origin"`
	Clone  string    `json:"clone"`
	Files  []Outcome `json:"files"`
}

// Held is whether a push left a file as it was against the sender's (refused, or differs without --overwrite).
func (r *Response) Held() bool {
	for _, file := range r.Files {
		if file.State == Refused || file.State == Differs {
			return true
		}
	}
	return false
}

// Diverged is whether a status found a file that is not the same on both machines.
func (r *Response) Diverged() bool {
	for _, file := range r.Files {
		if file.State != Same {
			return true
		}
	}
	return false
}

func newOutcome(rel, state string) Outcome {
	return Outcome{Path: rel, State: state, Keys: []string{}, OnlyHere: []string{}, OnlyThere: []string{},
		Changed: []string{}}
}

func refusedOutcome(rel, reason string) Outcome {
	outcome := newOutcome(rel, Refused)
	outcome.Reason = reason
	return outcome
}

// keyDiff fills an outcome's key names: mine (the sender's, in order, with values hashed the same way as theirs).
func (o *Outcome) keyDiff(mine []string, has func(string) bool, same func(string) bool, theirs parsed) {
	for _, key := range mine {
		if !theirs.has(key) {
			o.OnlyHere = append(o.OnlyHere, key)
		} else if !same(key) {
			o.Changed = append(o.Changed, key)
		}
	}
	for _, key := range theirs.order {
		if !has(key) {
			o.OnlyThere = append(o.OnlyThere, key)
		}
	}
}

// sendable is why a path is not one wt-env sends or compares ("" when it is): a safe relative path whose name the
// selection takes (an env file, neither a template nor staging or production).
func sendable(rel string) string {
	if _, err := relParts(rel); err != nil {
		return "unsafe path"
	}
	if !Classify(path.Base(rel)).Selected() {
		return "not a development .env file wt-env sends (a template, staging or production, or no env name)"
	}
	return ""
}

// Serve runs a Request in clone, this machine's primary checkout of its origin (lane env-files resolved it with the
// clone locator), under the clone's wt-env lock; home is this machine's (its lock, digest key and Backups).
func Serve(git Git, clone, home string, request *Request, now time.Time) (*Response, error) {
	if request.Op != OpPush && request.Op != OpStatus {
		return nil, fmt.Errorf("unknown wt-env request %q", request.Op)
	}
	if !clones.IsPrimary(clone) {
		return nil, fmt.Errorf("%s is not a primary checkout", clone)
	}
	seen := map[string]bool{}
	for _, file := range request.Files {
		if seen[file.Path] {
			return nil, fmt.Errorf("%s is sent twice", file.Path)
		}
		seen[file.Path] = true
	}
	unlock, err := Lock(home, clone)
	if err != nil {
		return nil, err
	}
	defer unlock()
	root, err := os.OpenRoot(clone)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	response := &Response{Op: request.Op, Origin: request.Origin, Clone: clone, Files: []Outcome{}}
	if request.Op == OpStatus {
		return response, status(git, root, clone, request, response)
	}
	stamp := now.UTC().Format("20060102T150405Z")
	for _, file := range request.Files {
		outcome, err := receive(git, root, clone, home, request, file, stamp)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", file.Path, err)
		}
		response.Files = append(response.Files, outcome)
	}
	return response, nil
}

// ignoredThere is whether the clone's Git ignores rel (a tracked path never is): a file it ignores is never committed.
func ignoredThere(git Git, clone, rel string) (bool, error) {
	_, code, err := git(clone, "check-ignore", "-q", "--", rel)
	if err != nil {
		return false, err
	}
	switch code {
	case 0:
		return true, nil
	case 1:
		return false, nil
	}
	return false, fmt.Errorf("git check-ignore failed in %s (exit %d)", clone, code)
}

// receive writes one pushed file in the clone: only a selected name, where the clone's Git ignores it, in a real
// directory that already exists there and is no nested repository; never over a differing file without Overwrite,
// and with it only once the earlier bytes are kept (backup).
func receive(git Git, root *os.Root, clone, home string, request *Request, file Outgoing, stamp string) (Outcome,
	error) {
	rel := file.Path
	if why := sendable(rel); why != "" {
		return refusedOutcome(rel, why), nil
	}
	if len(file.Data) > MaxFile {
		return refusedOutcome(rel, fmt.Sprintf("%d bytes is above the %d-byte bound", len(file.Data), MaxFile)), nil
	}
	if why, err := Writable(root, rel); err != nil {
		return Outcome{}, err
	} else if why != "" {
		return refusedOutcome(rel, why), nil
	}
	info, err := Lstat(root, rel)
	switch {
	case errors.Is(err, ErrUnreachable):
	case err != nil:
		return Outcome{}, err
	case !info.Mode().IsRegular():
		return refusedOutcome(rel, "it exists there and is not a regular file"), nil
	}
	if ignored, err := ignoredThere(git, clone, rel); err != nil {
		return Outcome{}, err
	} else if !ignored {
		return refusedOutcome(rel, "the clone's Git does not ignore it there (it could be committed)"), nil
	}
	mine := parse(file.Data)
	if info == nil {
		done, err := Place(root, rel, file.Data)
		if err != nil {
			return Outcome{}, err
		}
		if done {
			outcome := newOutcome(rel, Written)
			outcome.Keys = nonNil(mine.order)
			return outcome, nil
		}
		// it appeared meanwhile: compared like any existing file below
	}
	old, ok, err := readIn(root, rel)
	if err != nil {
		return Outcome{}, err
	}
	if !ok {
		return refusedOutcome(rel, "it exists there and is not a regular file"), nil
	}
	if bytes.Equal(old, file.Data) {
		return newOutcome(rel, Same), nil
	}
	theirs := parse(old)
	outcome := newOutcome(rel, Differs)
	outcome.keyDiff(mine.order, mine.has, func(key string) bool { return mine.values[key] == theirs.values[key] }, theirs)
	if !request.Overwrite {
		outcome.Reason = "it differs there: not overwritten (--overwrite replaces it, keeping a backup)"
		return outcome, nil
	}
	backup, err := backUp(home, request.Origin, stamp, rel, old)
	if err != nil {
		return Outcome{}, fmt.Errorf("cannot keep a backup, so not overwriting: %w", err)
	}
	if err := replace(root, rel, file.Data); err != nil {
		return Outcome{}, fmt.Errorf("%w (its earlier bytes are kept in %s)", err, backup)
	}
	outcome.State, outcome.Backup, outcome.Keys = Replaced, backup, nonNil(mine.order)
	return outcome, nil
}

// replace writes data over rel's regular file (a temporary 0600 file in its directory renamed into place), then reads
// it back byte for byte.
func replace(root *os.Root, rel string, data []byte) error {
	temp, err := tempIn(root, path.Dir(rel), data)
	if err != nil {
		return err
	}
	defer root.Remove(filepath.FromSlash(temp))
	if err := root.Rename(filepath.FromSlash(temp), filepath.FromSlash(rel)); err != nil {
		return err
	}
	if back, ok, err := readIn(root, rel); err != nil || !ok || !bytes.Equal(back, data) {
		return fmt.Errorf("%s does not read back byte for byte after its replacement", rel)
	}
	return nil
}

// BackupDir is where a push keeps the files it replaced in origin's clone: <state>/wt-env/backups/<origin>, the
// origin one directory (Segment).
func BackupDir(home, origin string) (string, error) {
	if clones.Normalize(origin) != origin || origin == "" {
		return "", fmt.Errorf("%q is not a normalized origin", origin)
	}
	return filepath.Join(stateRoot(home), filepath.FromSlash(Backups), Segment(origin)), nil
}

// backUp keeps data, the bytes a push replaces at rel, as <BackupDir>/<stamp>/<rel> (then <stamp>-1, -2, ...: never
// over an earlier backup), mode 0600, confined to the backup directory and never through a symbolic link: its path.
func backUp(home, origin, stamp, rel string, data []byte) (string, error) {
	dir, err := BackupDir(home, origin)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", err
	}
	defer root.Close()
	for index := 0; index < 1000; index++ {
		name := stamp
		if index > 0 {
			name = fmt.Sprintf("%s-%d", stamp, index)
		}
		target := path.Join(name, rel)
		if err := root.MkdirAll(filepath.FromSlash(path.Dir(target)), 0o700); err != nil {
			return "", err
		}
		if real, err := RealDir(root, path.Dir(target)); err != nil {
			return "", err
		} else if !real {
			return "", fmt.Errorf("the backup directory of %s is reached through a symbolic link", rel)
		}
		done, err := Place(root, target, data)
		if err != nil {
			return "", err
		}
		if done {
			return filepath.Join(dir, filepath.FromSlash(target)), nil
		}
	}
	return "", fmt.Errorf("no free name to keep the backup of %s", rel)
}

// comparableThere is why a status does not read rel in the clone ("" when it does), a push's checks read-only (review
// finding 2): a selected name; every directory of it that exists there a real one (never a symbolic link nor a file)
// and no other repository; the file, when there, a regular one; a path the clone's Git ignores. A directory that is
// simply absent there leaves the file missing there.
func comparableThere(git Git, root *os.Root, clone, rel string) (string, error) {
	if why := sendable(rel); why != "" {
		return why, nil
	}
	parts, _ := relParts(rel)
	for index := 1; index < len(parts); index++ {
		dir := filepath.Join(parts[:index]...)
		info, err := root.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			break
		}
		if err != nil {
			return "", err
		}
		if !info.IsDir() { // a symbolic link's mode is never a directory
			return "its directory " + filepath.ToSlash(dir) + " is a symbolic link or a file there", nil
		}
		if _, err := root.Lstat(filepath.Join(dir, ".git")); err == nil {
			return "its directory " + filepath.ToSlash(dir) + " is another Git repository there", nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}
	}
	info, err := Lstat(root, rel)
	switch {
	case errors.Is(err, ErrUnreachable):
	case err != nil:
		return "", err
	case !info.Mode().IsRegular():
		return "it exists there and is not a regular file", nil
	}
	if ignored, err := ignoredThere(git, clone, rel); err != nil {
		return "", err
	} else if !ignored {
		return "the clone's Git does not ignore it there (it could be committed)", nil
	}
	return "", nil
}

// status compares the sender's files (their digests with the request's one-time key) with the clone's, and lists the
// clone's selected files the sender lacks.
func status(git Git, root *os.Root, clone string, request *Request, response *Response) error {
	if len(request.Key) < 16 {
		return errors.New("a status request carries no digest key")
	}
	hash := keyedHash(request.Key)
	sent := map[string]bool{}
	for _, file := range request.Files {
		sent[file.Path] = true
		rel := file.Path
		if why, err := comparableThere(git, root, clone, rel); err != nil {
			return fmt.Errorf("cannot examine %s there: %w", rel, err)
		} else if why != "" {
			response.Files = append(response.Files, refusedOutcome(rel, why))
			continue
		}
		data, ok, err := readIn(root, rel)
		if err != nil {
			return fmt.Errorf("cannot read %s there: %w", rel, err)
		}
		if !ok {
			response.Files = append(response.Files, newOutcome(rel, MissingThere))
			continue
		}
		if Digest(request.Key, data) == file.Digest {
			response.Files = append(response.Files, newOutcome(rel, Same))
			continue
		}
		theirs := parseWith(data, hash)
		outcome := newOutcome(rel, Differs)
		has := func(key string) bool { _, ok := file.Values[key]; return ok }
		same := func(key string) bool {
			sum := theirs.values[key]
			return file.Values[key] == hex.EncodeToString(sum[:])
		}
		outcome.keyDiff(file.Keys, has, same, theirs)
		response.Files = append(response.Files, outcome)
	}
	files, err := Candidates(git, clone)
	if err != nil {
		return err
	}
	for _, file := range files {
		if file.Name.Restricted || sent[file.Path] {
			continue
		}
		data, ok, err := readIn(root, file.Path)
		if err != nil {
			return fmt.Errorf("cannot read %s there: %w", file.Path, err)
		}
		if !ok {
			continue
		}
		outcome := newOutcome(file.Path, MissingHere)
		outcome.Keys = nonNil(Keys(data))
		response.Files = append(response.Files, outcome)
	}
	slices.SortStableFunc(response.Files, func(a, b Outcome) int { return strings.Compare(a.Path, b.Path) })
	return nil
}

// Probe is a status's view of one of the sender's files: its digest and each value's, keyed with key.
func Probe(key []byte, rel string, data []byte) Outgoing {
	mine := parseWith(data, keyedHash(key))
	values := map[string]string{}
	for _, name := range mine.order {
		sum := mine.values[name]
		values[name] = hex.EncodeToString(sum[:])
	}
	return Outgoing{Path: rel, Digest: Digest(key, data), Keys: nonNil(mine.order), Values: values}
}
