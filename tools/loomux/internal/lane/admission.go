package lane

// `lane start`'s admission (admission.py): one cap, this machine's lanes, counted under one lock per target machine
// with the starts still in flight (each an flock-ed entry the kernel frees when its attempt dies).

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// LockWaitS bounds the wait for the admission lock: 120 s (a module constant: no setting; the test kit's override
// stands in for the Python tests' patched LOCK_WAIT_S).
func LockWaitS() float64 { return shared.ConstantFloat("mux_lane.admission.LOCK_WAIT_S", 120.0) }

// ProbeS bounds every multiplexer call of one count together.
func ProbeS() float64 { return shared.ConstantFloat("mux_lane.admission.PROBE_S", 20.0) }

// FlightsDir holds the admission locks and the in-flight entries.
func FlightsDir() string { return filepath.Join(StateDir(), ".admission") }

var unsafeFlight = regexp.MustCompile(`[^A-Za-z0-9_.-]`)

func safeFlight(name string) string { return unsafeFlight.ReplaceAllString(name, "_") }

// AdmissionLocked holds the admission lock of target machine label ("" for this one) around body.
func AdmissionLocked(label string, body func() error) error {
	name := "lock"
	if label != "" {
		name = "machine-" + safeFlight(label) + ".lock"
	}
	return lockedIn(name, body)
}

// lockedIn holds the lock file name of the admission directory around body (bounded by LockWaitS).
func lockedIn(name string, body func() error) error {
	directory := FlightsDir()
	if err := os.MkdirAll(directory, 0o777); err != nil {
		return err
	}
	path := filepath.Join(directory, name)
	fd, err := syscall.Open(path, syscall.O_WRONLY|syscall.O_CREAT|syscall.O_CLOEXEC, 0o644)
	if err != nil {
		return &os.PathError{Op: "open", Path: path, Err: err}
	}
	defer syscall.Close(fd)
	wait := LockWaitS()
	deadline := time.Now().Add(seconds(wait))
	for {
		err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			break
		}
		if err != syscall.EWOULDBLOCK {
			return &os.PathError{Op: "flock", Path: path, Err: err}
		}
		if !time.Now().Before(deadline) {
			return Fail("lane start admission is busy after %s s (another start holds %s): try again",
				jsonvalue.FormatG(wait), path)
		}
		time.Sleep(20 * time.Millisecond)
	}
	return body()
}

// flightHeld is whether a start attempt still holds its in-flight entry.
func flightHeld(path string) bool {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return false
	}
	defer syscall.Close(fd) // drops a lock taken just now
	err = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB)
	return err == syscall.EWOULDBLOCK
}

// FlightEntry is one running start attempt's entry: (lane, entry).
type FlightEntry struct {
	Lane  string
	Entry *jsonvalue.Object
}

// FlightEntries are the in-flight entries of running start attempts, every machine; sweep (under a lock) removes the
// entries no attempt holds any more.
func FlightEntries(sweep bool) []FlightEntry {
	var rows []FlightEntry
	directory := FlightsDir()
	if sweep {
		staged, _ := filepath.Glob(filepath.Join(globEscape(directory), "*.tmp"))
		for _, path := range staged {
			info, err := os.Stat(path)
			if err != nil || time.Since(info.ModTime()) < time.Minute || flightHeld(path) {
				continue
			}
			os.Remove(path)
		}
	}
	paths, _ := filepath.Glob(filepath.Join(globEscape(directory), "*.json"))
	sort.Strings(paths)
	for _, path := range paths {
		if !flightHeld(path) {
			if sweep {
				os.Remove(path)
			}
			continue
		}
		entry := readJSON(path)
		if lane, ok := entry.Value("lane").(string); ok {
			rows = append(rows, FlightEntry{lane, entry})
		}
	}
	return rows
}

// InFlight are the starts admitted here on machine label ("" for this one) still running, one per lane.
func InFlight(label, skip string) []FlightEntry {
	var found []FlightEntry
	seen := map[string]bool{}
	machine := any(nil)
	if label != "" {
		machine = label
	}
	for _, row := range FlightEntries(false) {
		if row.Lane != skip && jsonvalue.Eq(row.Entry.Value("machine"), machine) && !seen[row.Lane] {
			seen[row.Lane] = true
			found = append(found, row)
		}
	}
	return found
}

// Duplicate is whether another start attempt of lane is in flight here; this process's placement reservation is
// its own start's, never a duplicate of it (#407).
func Duplicate(lane string) bool {
	for _, row := range FlightEntries(false) {
		if row.Lane == lane && (placingToken == "" || !jsonvalue.Eq(row.Entry.Value("placing"), placingToken)) {
			return true
		}
	}
	return false
}

// Flight is one start attempt's in-flight entry: its file and the descriptor holding its flock.
type Flight struct {
	Path string
	fd   int
}

// Reserve records this start attempt as in flight (under AdmissionLocked(label)), sweeping dead attempts' entries.
func Reserve(lane, label string) (*Flight, error) { return ReserveWith(lane, label, nil) }

// ReserveWith is Reserve recording fields too (a forwarded start's branch and cwd there: #407).
func ReserveWith(lane, label string, fields *jsonvalue.Object) (*Flight, error) {
	FlightEntries(true)
	token := make([]byte, 4)
	rand.Read(token)
	stem := fmt.Sprintf("%s.%d.%s", safeFlight(lane), os.Getpid(), hex.EncodeToString(token))
	staged := filepath.Join(FlightsDir(), stem+".tmp")
	path := filepath.Join(FlightsDir(), stem+".json")
	fd, err := syscall.Open(staged, syscall.O_RDWR|syscall.O_CREAT|syscall.O_EXCL|syscall.O_CLOEXEC, 0o644)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: staged, Err: err}
	}
	machine := any(nil)
	if label != "" {
		machine = label
	}
	fail := func(err error) (*Flight, error) {
		syscall.Close(fd)
		os.Remove(staged)
		return nil, err
	}
	if err := syscall.Flock(fd, syscall.LOCK_EX); err != nil {
		return fail(err)
	}
	entry := jsonvalue.NewObject("lane", lane, "pid", os.Getpid(), "machine", machine, "t", now())
	if fields != nil {
		entry.Update(fields)
	}
	data := jsonvalue.Dump(entry)
	if _, err := syscall.Write(fd, []byte(data)); err != nil {
		return fail(err)
	}
	if err := os.Rename(staged, path); err != nil {
		return fail(err)
	}
	return &Flight{path, fd}, nil
}

// Release ends this attempt's in-flight entry (its own file only).
func Release(flight *Flight) {
	os.Remove(flight.Path)
	syscall.Close(flight.fd)
}

// Listing is LocalPanes for a count: each multiplexer listed once, every call within what is left of the count's one
// bound. Unasked: the multiplexers it could not list, with why; Down: those whose server failed.
type Listing struct {
	*LocalPanes
	deadline time.Time
	Unasked  map[string]string
	Down     map[string]bool
	order    []string
}

// NewListing is a count's listing within budget seconds (nil: ProbeS).
func NewListing(budget *float64) *Listing {
	bound := ProbeS()
	if budget != nil {
		bound = *budget
	}
	listing := &Listing{LocalPanes: NewLocalPanes(nil), deadline: time.Now().Add(seconds(bound)),
		Unasked: map[string]string{}, Down: map[string]bool{}}
	listing.lister = listing.list
	return listing
}

func (l *Listing) list(name string) map[string]bool {
	left := time.Until(l.deadline).Seconds()
	if left <= 0.05 {
		l.unasked(name, "out of time")
		return nil
	}
	rows, err := Named(name).Panes(&left)
	if err != nil {
		if Unresponsive(err, name) {
			l.unasked(name, "timed out")
		} else {
			l.unasked(name, "failed")
			l.Down[name] = true
		}
		return nil
	}
	return PaneIDs(rows)
}

func (l *Listing) unasked(name, why string) {
	if _, ok := l.Unasked[name]; !ok {
		l.order = append(l.order, name)
	}
	l.Unasked[name] = why
}

// Unknown are the multiplexers not asked whose panes may be alive: name -> why, in the order they were asked.
func (l *Listing) Unknown() ([]string, map[string]string) {
	var names []string
	found := map[string]string{}
	for _, name := range l.order {
		if !l.Down[name] {
			names = append(names, name)
			found[name] = l.Unasked[name]
		}
	}
	return names, found
}

// DownNames are the multiplexers whose server failed, sorted.
func (l *Listing) DownNames() []string { return sortedKeys(l.Down) }

// Unresponsive is whether a call to multiplexer name failed by its bound.
func Unresponsive(err error, name string) bool {
	return strings.HasSuffix(errText(err), "("+Named(name).Unresponsive()+")")
}

// AdmissionCount is this machine's lanes without lane skip (live ones and starts in flight, each lane once), and the
// live lanes' records.
func AdmissionCount(skip string, here *LocalPanes) (int, []LaneRecordPair) {
	live := LiveLanes(skip, here)
	names := map[string]bool{}
	for _, row := range live {
		names[row.Lane] = true
	}
	flights := 0
	for _, row := range InFlight("", skip) {
		if !names[row.Lane] {
			flights++
		}
	}
	return len(live) + flights, live
}

// UnknownLanes are, per multiplexer the count could not ask whose panes may be alive, the lanes of this machine
// recorded on it that the count did not include; names in the order the multiplexers were asked.
func UnknownLanes(skip string, here *Listing) ([]string, map[string][]string) {
	_, unknown := here.Unknown()
	if len(unknown) == 0 {
		return nil, map[string][]string{}
	}
	flying := map[string]bool{}
	for _, row := range InFlight("", skip) {
		flying[row.Lane] = true
	}
	found := map[string][]string{}
	var order []string
	for _, row := range LaneRecords(".lane") {
		backend := orDefault(RecordBackend(row.Record), "herdr")
		if _, ok := unknown[backend]; ok && row.Lane != skip && !row.Record.Truthy("machine") && !flying[row.Lane] {
			if _, seen := found[backend]; !seen {
				order = append(order, backend)
			}
			found[backend] = append(found[backend], row.Lane)
		}
	}
	return order, found
}

// ReportFields is lane-heavy status's `live` object for this machine; nil when it cannot be counted.
func ReportFields() (fields *jsonvalue.Object) {
	defer func() {
		if recover() != nil {
			fields = nil
		}
	}()
	count, _ := AdmissionCount("", NewListing(nil).LocalPanes)
	return jsonvalue.NewObject("lanes", count)
}

// HeavyLive is lane-heavy's live count (heavy.Deps.Live) in its own process: the lane settings loaded first, as
// importing mux_lane.admission loads them (CALL_S bounds every listing of the count), then ReportFields; nil when a
// setting cannot be read (the count is advisory: lane-heavy status never fails on it).
func HeavyLive() *jsonvalue.Object {
	if loadConfig() != nil {
		return nil
	}
	return ReportFields()
}
