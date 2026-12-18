package memory

// What the last syncs did, and recall's warnings (the Python's engram_app/sync_state.py).

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"time"
)

const (
	PersonalSync   = "personal" // the personal store's chunk folder and sync-state name
	SyncStaleHours = 24         // recall warns when this project's last good sync is older
	pushDeferred   = "deferred (lane)"
)

// stateName is an origin's file name under sync-state/ and rekey-pending/: its store's origin key.
func stateName(origin string) string {
	if origin == PersonalSync {
		return PersonalSync
	}
	return digestString("origin:" + origin)
}

var legacyJunk = regexp.MustCompile(`[^a-z0-9._-]+`)

// legacyName is the name older versions used (runs outside [a-z0-9._-] folded into "_").
func legacyName(origin string) string { return legacyJunk.ReplaceAllString(lower(origin), "_") }

func syncStatePath(root, origin string) string {
	return filepath.Join(root, "sync-state", stateName(origin)+".json")
}

// readStateFile is a state file: nil when absent or not a dict, a fixed "unreadable" state when it does not parse.
func readStateFile(path string) (object, error) {
	data, err := readJSON(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		if isValueFamily(err) {
			return newObject("time", "unreadable", "error", "unreadable sync state"), nil
		}
		return nil, err
	}
	state, _ := data.(object)
	return state, nil
}

// readSyncState is an origin's last sync state (an older version's folded file only when it records this origin).
func readSyncState(root, origin string) (object, error) {
	if origin == "" {
		return nil, nil
	}
	data, err := readStateFile(syncStatePath(root, origin))
	if err != nil {
		return nil, err
	}
	if data == nil && origin != PersonalSync {
		legacy, err := readStateFile(filepath.Join(root, "sync-state", legacyName(origin)+".json"))
		if err != nil {
			return nil, err
		}
		if legacy != nil && isStr(get(legacy, "origin"), origin) {
			data = legacy
		}
	}
	return data, nil
}

// syncOK is a state where nothing failed: pulled, and pushed, nothing to push, or the push left to a sync outside a
// lane (an older version's state).
func syncOK(state object) bool {
	push := get(state, "push")
	return !truthy(get(state, "error")) && isStr(get(state, "pull"), "ok") &&
		(isStr(push, "ok") || isStr(push, "nothing") || isStr(push, pushDeferred))
}

// syncPushed is a full sync: nothing failed and the remote holds everything this clone committed.
func syncPushed(state object) bool { return syncOK(state) && !isStr(get(state, "push"), pushDeferred) }

// writeSyncState records an outcome, failures included, carrying the last good sync's time forward (state gets
// last_ok).
func writeSyncState(root string, state object) error {
	origin := str(get(state, "origin"))
	previous, err := readSyncState(root, origin)
	if err != nil {
		return err
	}
	if syncPushed(state) {
		state.Set("last_ok", get(state, "time"))
	} else {
		state.Set("last_ok", get(previous, "last_ok"))
	}
	path := syncStatePath(root, origin)
	if err := plain(filepath.Dir(path)); err != nil {
		return err
	}
	if err := mkdir(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	if err := atomicJSON(path, state); err != nil {
		return err
	}
	if origin != PersonalSync {
		legacy := filepath.Join(filepath.Dir(path), legacyName(origin)+".json")
		old, err := readStateFile(legacy)
		if err != nil {
			return err
		}
		if isStr(get(old, "origin"), origin) {
			if err := os.Remove(legacy); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		return atomicJSON(filepath.Join(root, "sync-state.json"), state)
	}
	return nil
}

func rekeyPendingPath(root, origin string) string {
	return filepath.Join(root, "rekey-pending", stateName(origin)+".json")
}

// pendingMarker is the marker file of a rekey into origin not pushed yet and its bytes: under the collision-free
// name, else an older version's folded name when that marker's `to` is origin (an unreadable one counts).
func (a *app) pendingMarker(root, origin string) (string, []byte, error) {
	for _, candidate := range []struct {
		path   string
		legacy bool
	}{{rekeyPendingPath(root, origin), false}, {filepath.Join(root, "rekey-pending", legacyName(origin)+".json"), true}} {
		if err := plain(candidate.path); err != nil {
			return "", nil, err
		}
		read := os.ReadFile
		if a.seams.readMarker != nil {
			read = a.seams.readMarker
		}
		data, err := read(candidate.path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", nil, err
		}
		if !candidate.legacy {
			return candidate.path, data, nil
		}
		marker, err := decodeJSON(data)
		if err != nil {
			return candidate.path, data, nil
		}
		o, ok := marker.(object)
		if !ok || get(o, "to") == nil || isStr(get(o, "to"), origin) {
			return candidate.path, data, nil
		}
	}
	return "", nil, nil
}

// rekeyPending is the marker's bytes, nil when no rekey into origin waits for its push.
func (a *app) rekeyPending(root, origin string) ([]byte, error) {
	if origin == "" {
		return nil, nil
	}
	_, data, err := a.pendingMarker(root, origin)
	return data, err
}

// markRekeyPending records the push a rekey into origin owes (under the root lock); a random token tells
// successive markers apart.
func (a *app) markRekeyPending(root, origin, source string) error {
	path := rekeyPendingPath(root, origin)
	if err := plain(filepath.Dir(path)); err != nil {
		return err
	}
	if err := mkdir(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	token := make([]byte, 16)
	rand.Read(token)
	if err := atomicJSON(path, newObject("from", source, "to", origin, "token", hex.EncodeToString(token),
		"rekeyed_at", isoformat(a.now(), true))); err != nil {
		return err
	}
	legacy := filepath.Join(filepath.Dir(path), legacyName(origin)+".json")
	if err := plain(legacy); err != nil {
		return err
	}
	data, err := os.ReadFile(legacy)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	old, err := decodeJSON(data)
	if err != nil {
		return nil
	}
	if o, ok := old.(object); ok && isStr(get(o, "to"), origin) {
		if err := os.Remove(legacy); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// clearRekeyPending drops the marker a successful sync saw, unless a later rekey replaced it.
func (a *app) clearRekeyPending(root, origin string, seen []byte) error {
	path, data, err := a.pendingMarker(root, origin)
	if err != nil {
		return err
	}
	if path != "" && string(data) == string(seen) {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// isoformat is datetime.isoformat(timespec="seconds" or "microseconds") of a UTC time.
func isoformat(t time.Time, micro bool) string {
	t = t.UTC()
	if micro {
		return t.Format("2006-01-02T15:04:05.000000") + "+00:00"
	}
	return t.Format("2006-01-02T15:04:05") + "+00:00"
}

var isoPattern = regexp.MustCompile(`^([0-9]{4})-([0-9]{2})-([0-9]{2})(?:.([0-9]{2})(?::([0-9]{2})(?::([0-9]{2})(?:[.,]([0-9]+))?)?)?` +
	`(Z|[+-][0-9]{2}(?::?[0-9]{2}(?::?[0-9]{2}(?:\.[0-9]{1,6})?)?)?)?)?$`)

// fromISO is datetime.fromisoformat for the forms the sync states hold; ok false where it raises ValueError. A time
// without an offset is naive: comparing it with an aware one raises TypeError, as in the Python.
func fromISO(text string) (time.Time, bool, bool) {
	match := isoPattern.FindStringSubmatch(text)
	if match == nil {
		return time.Time{}, false, false
	}
	number := func(index int) int {
		value, _ := strconv.Atoi(match[index])
		return value
	}
	year, month, day := number(1), number(2), number(3)
	if month < 1 || month > 12 || day < 1 || day > daysIn(year, month) || year < 1 {
		return time.Time{}, false, false
	}
	hour, minute, second, nanos := number(4), number(5), number(6), 0
	if match[7] != "" {
		fraction := (match[7] + "000000")[:6]
		micros, _ := strconv.Atoi(fraction)
		nanos = micros * 1000
	}
	if hour > 23 || minute > 59 || second > 59 {
		return time.Time{}, false, false
	}
	zone := match[8]
	if zone == "" {
		return time.Date(year, time.Month(month), day, hour, minute, second, nanos, time.UTC), true, false
	}
	offset := 0
	if zone != "Z" {
		digits := regexp.MustCompile(`[0-9]+`).FindAllString(zone, 3)
		joined := ""
		for _, part := range digits {
			joined += part
		}
		hours, _ := strconv.Atoi(joined[0:2])
		minutes := 0
		if len(joined) >= 4 {
			minutes, _ = strconv.Atoi(joined[2:4])
		}
		offset = hours*3600 + minutes*60
		if zone[0] == '-' {
			offset = -offset
		}
	}
	return time.Date(year, time.Month(month), day, hour, minute, second, nanos, time.FixedZone("", offset)), true, true
}

// syncWarning is one line for the session start when this project's last sync failed, its rekeyed notes are not
// pushed yet, or its last good sync is stale ("" for none).
func (a *app) syncWarning(root string, repo *Repo) (string, error) {
	if !exists(filepath.Join(root, "sync.json")) {
		return "", nil
	}
	origin := storeInfo(root, repo, "project", false).Origin
	pending, err := a.rekeyPending(root, origin)
	if err != nil {
		return "", err
	}
	if pending != nil {
		return "Notes rekeyed into this project's memory on this machine are not pushed yet; other machines lack " +
			"them until a sync succeeds here. Run `agent-memory sync` to push them and see any error.", nil
	}
	state, err := readSyncState(root, origin)
	if err != nil || state == nil {
		return "", err
	}
	if !syncOK(state) {
		return fmt.Sprintf("Engram memory sync for this project failed at %s (%s); memory from other machines may be "+
			"missing. Run `agent-memory sync` to retry and see the error.", str(get(state, "time")), failure(state)), nil
	}
	stamp := get(state, "last_ok")
	if !truthy(stamp) {
		stamp = get(state, "time")
	}
	last, ok, aware := fromISO(str(stamp))
	if !ok {
		return "", nil
	}
	if !aware {
		panic(pyErrorf("TypeError", "can't subtract offset-naive and offset-aware datetimes"))
	}
	if a.now().Sub(last).Hours() > SyncStaleHours {
		return fmt.Sprintf("Engram memory sync for this project last succeeded %s, over %d h ago; a background sync "+
			"starts with this session, `agent-memory sync` runs one now.", str(stamp), SyncStaleHours), nil
	}
	return "", nil
}

func failure(state object) string {
	if reason := get(state, "error"); truthy(reason) {
		return str(reason)
	}
	return fmt.Sprintf("pull %s, push %s", str(get(state, "pull")), str(get(state, "push")))
}

// personalSyncWarning is one line when the personal store's last sync failed.
func (a *app) personalSyncWarning(root string) (string, error) {
	if !exists(filepath.Join(root, "sync.json")) {
		return "", nil
	}
	state, err := readSyncState(root, PersonalSync)
	if err != nil || state == nil || syncOK(state) {
		return "", err
	}
	return fmt.Sprintf("Engram personal memory sync failed at %s (%s); personal notes from other machines may be "+
		"missing. Run `agent-memory sync` to retry and see the error.", str(get(state, "time")), failure(state)), nil
}
