package lane

// The per-machine usage log: <state>/events.jsonl, one JSON object a line, append only (usage.py).

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/jsonout"
	"github.com/whirmill/loomatic/internal/jsonvalue"
)

const (
	UsageV       = 1
	usageRotated = UsageLog + ".1"
	rotateLock   = "." + UsageLog + ".lock"
	rotateWaitS  = 2.0
)

// UsageMaxBytes is the log's size bound: past it the next row rotates it (a variable for the tests).
var UsageMaxBytes int64 = 8 * 1024 * 1024

var usageEvents = map[string]bool{"send": true, "arm": true, "outcome": true, "deliver": true, "announce": true,
	"close": true, "start": true, "place": true}

// A start row's role and generation (#643) and its role_class (#649) are additive, so UsageV stays 1: a start row
// without a generation is one written before them, one with a generation and no role a start without --role, and one
// with a role and no role_class a start written before #649 (its history stays as it was written).
var usageFields = map[string]bool{"backend": true, "kind": true, "target": true, "send_id": true, "caller": true,
	"outcome": true, "result_sha256": true, "checkpoint_kind": true, "armed": true, "latency_s": true, "forced": true,
	"placement": true, "role": true, "role_class": true, "generation": true}

// UsagePath is this machine's usage log.
func UsagePath() string { return filepath.Join(StateDir(), UsageLog) }

// UsageRow is one row: ev and fields (key, value pairs; nil values left out); an error for anything else.
func UsageRow(ev string, fields ...any) (*jsonvalue.Object, error) {
	if !usageEvents[ev] {
		return nil, fmt.Errorf("unknown usage event %s", jsonvalue.Quote(ev))
	}
	var unknown []string
	extra := jsonvalue.NewObject()
	for index := 0; index+1 < len(fields); index += 2 {
		key := fields[index].(string)
		if !usageFields[key] {
			unknown = append(unknown, key)
			continue
		}
		if value := fields[index+1]; value != nil && !isNilValue(value) {
			extra.Set(key, value)
		}
	}
	if len(unknown) > 0 {
		sort.Strings(unknown)
		return nil, fmt.Errorf("unknown usage fields: [%s]", jsonvalue.JoinRepr(unknown))
	}
	stamp := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	return merge(jsonvalue.NewObject("v", UsageV, "ts", stamp, "machine", ThisMachine(), "ev", ev), extra), nil
}

// isNilValue is a typed nil (a nil *string, a nil *float64) standing for Python's None.
func isNilValue(value any) bool {
	switch v := value.(type) {
	case *string:
		return v == nil
	case *float64:
		return v == nil
	case *jsonvalue.Object:
		return v == nil
	}
	return false
}

// optional is s, or nil for "" (a None field).
func optional(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func rotateIfFull(log string) {
	info, err := os.Stat(log)
	if err != nil || info.Size() < UsageMaxBytes {
		return
	}
	handle, err := os.OpenFile(filepath.Join(filepath.Dir(log), rotateLock), os.O_WRONLY|os.O_CREATE|os.O_APPEND,
		0o600)
	if err != nil {
		return
	}
	defer handle.Close()
	deadline := time.Now().Add(seconds(rotateWaitS))
	for syscall.Flock(int(handle.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		if !time.Now().Before(deadline) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	defer syscall.Flock(int(handle.Fd()), syscall.LOCK_UN)
	if info, err := os.Stat(log); err == nil && info.Size() >= UsageMaxBytes {
		os.Rename(log, filepath.Join(filepath.Dir(log), usageRotated))
	}
}

// UsageRecord appends one row to this machine's usage log, rotating it first when full: whether it was written. A
// row with an unknown event or field panics (the Python's ValueError: a programming error).
func UsageRecord(ev string, fields ...any) bool {
	data, err := UsageRow(ev, fields...)
	if err != nil {
		panic("ValueError: " + err.Error())
	}
	line, err := jsonvalue.Dumps(jsonvalue.SortKeys(data), jsonout.Options{Compact: true})
	if err != nil {
		panic(err)
	}
	log := UsagePath()
	if os.MkdirAll(filepath.Dir(log), 0o777) != nil {
		return false
	}
	rotateIfFull(log)
	file, err := os.OpenFile(log, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		return false
	}
	defer file.Close()
	_, err = file.Write([]byte(line + "\n"))
	return err == nil
}
