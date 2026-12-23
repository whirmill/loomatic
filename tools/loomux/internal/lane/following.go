package lane

// Following lanes on the multiplexer's event stream until the engine reports one: the loop `wait` and `watch` share
// (following.py).

import (
	"math"
	"sort"
	"time"

	"github.com/whirmill/loomatic/tools/loomux/internal/provider"
)

// Reconnects is how often one follow subscribes again after its stream dropped, before it falls back to polling.
const Reconnects = 3

// Held is a follower's subscription kept across its rounds (a watch across sends).
type Held struct {
	Waker       *provider.Waker
	UnwokenTick *float64
	Stream      provider.EventStream
	backend     string
	panes       []string
	Opened      int
	woken       bool
	// Paths are files beyond the trackers' own whose change wakes the follow (a watch's records); wake watches
	// them and the trackers' files across rounds (CloseFiles stops it).
	Paths []string
	wake  *fileWake
}

// Get is the stream about panes, and whether it is new.
func (h *Held) Get(mux LaneBackend, panes []string) (provider.EventStream, bool, error) {
	if h.Stream != nil && h.backend == mux.Name() {
		if equalStrings(panes, h.panes) {
			return h.Stream, false, nil
		}
		if h.Stream.Follow(panes) {
			h.panes = panes
			return h.Stream, false, nil
		}
	}
	h.Close()
	stream, err := mux.Events(panes)
	if err != nil {
		return nil, false, err
	}
	h.Stream, h.backend, h.panes = stream, mux.Name(), panes
	h.Opened++
	h.woken = false
	if h.Waker != nil {
		stream.WakeOn(h.Waker)
		h.woken = true
	}
	return stream, true, nil
}

// Wakes is whether the held stream ends a wait when the waker is set.
func (h *Held) Wakes() bool { return h.Waker != nil && h.woken && h.Stream != nil }

// Tick is the follower's tick on this stream.
func (h *Held) Tick(tick *float64) *float64 {
	if h.Wakes() || h.UnwokenTick == nil {
		return tick
	}
	value := *h.UnwokenTick
	if tick != nil {
		value = min(*tick, value)
	}
	return &value
}

// Close drops the stream.
func (h *Held) Close() {
	stream := h.Stream
	h.Stream, h.panes = nil, nil
	if stream != nil {
		func() {
			defer func() { recover() }()
			stream.Close()
		}()
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) || (a == nil) != (b == nil) {
		return false
	}
	for index := range a {
		if a[index] != b[index] {
			return false
		}
	}
	return true
}

// Found is one lane whose outcome ends the wait.
type Found struct {
	Tracker *Tracker
	Verdict Verdict
}

// trackersBackend is the one backend all these lanes run on; EventsUnavailable when they are spread over two.
func trackersBackend(trackers []*Tracker) (LaneBackend, error) {
	names := map[string]bool{}
	name := ""
	for _, tracker := range trackers {
		names[tracker.Backend] = true
		name = tracker.Backend
	}
	if len(names) != 1 {
		return nil, &eventsError{"lanes on more than one multiplexer (Herdr and Rex): polled"}
	}
	return Named(name), nil
}

// FollowOptions are FollowEvents' keyword arguments.
type FollowOptions struct {
	Strict bool
	Stop   func() bool
	Tick   *float64
	Held   *Held
	// Paths are files beyond the trackers' own whose change wakes a follow without a held subscription (a wait's
	// assignment record, which Stop reads).
	Paths []string
}

// FollowEvents judges the lanes on each state change of their panes, at the backstops and when a grace runs out:
// (the lanes whose outcome ends the wait, "") or (nil, why). An EventsUnavailable error without the stream.
func FollowEvents(trackers []*Tracker, deadline time.Time, options FollowOptions) ([]Found, string, error) {
	mux, err := trackersBackend(trackers)
	if err != nil {
		return nil, "", err
	}
	var found []Found
	var why string
	err = using(mux.Name(), func() error {
		if err := mux.CheckEvents(); err != nil {
			return err
		}
		var failure error
		found, why, failure = followOn(mux, trackers, deadline, options)
		return failure
	})
	return found, why, err
}

// dropped is the held stream dropping mid-wait: subscribe again.
type dropped struct{ err error }

func (d *dropped) Error() string { return d.err.Error() }

func followOn(mux LaneBackend, trackers []*Tracker, deadline time.Time, options FollowOptions) ([]Found, string,
	error) {
	files := FileBackstopS
	for _, tracker := range trackers {
		if tracker.Spec != nil {
			files = min(FileBackstopS, CheckpointBackstopS)
			break
		}
	}
	wake, waker, done := followWake(trackers, options.Held, options.Paths)
	defer done()
	reconnects := 0
	for range 5*max(1, len(trackers)) + Reconnects {
		for _, tracker := range trackers {
			tracker.Refresh()
		}
		if options.Strict && trackers[0].Error != "" {
			found, why := ahead(trackers[0])
			return found, why, nil
		}
		set := map[string]bool{}
		for _, tracker := range trackers {
			if tracker.Pane != "" {
				set[tracker.Pane] = true
			}
		}
		panes := []string{}
		for pane := range set {
			panes = append(panes, pane)
		}
		sort.Strings(panes)
		found, why, ended, err := followRound(mux, trackers, panes, deadline, options, files, wake, waker)
		if err != nil {
			if drop, ok := err.(*dropped); ok {
				reconnects++
				if reconnects > Reconnects {
					return nil, "", drop.err
				}
				continue
			}
			return nil, "", err
		}
		if ended {
			return found, why, nil
		}
	}
	return nil, "the lane pane kept moving", nil
}

// ahead is a single-lane wait whose lane errs: its result or checkpoint written before first, else that error.
func ahead(tracker *Tracker) ([]Found, string) {
	verdict := tracker.Judge(nil)
	if verdict.Ends && (verdict.Kind == OutcomeResult || verdict.Kind == OutcomeCheckpoint) {
		return []Found{{tracker, verdict}}, ""
	}
	return nil, tracker.Error
}

// followRound is one subscription's round: its outcome (done), or not done when a lane's pane moved. A file wake
// (wake, setting waker) judges the lanes at once when their files change, an acceleration only: the file and tick
// backstops stay as they are without it.
func followRound(mux LaneBackend, trackers []*Tracker, panes []string, deadline time.Time, options FollowOptions,
	files float64, wake *fileWake, waker *provider.Waker) ([]Found, string, bool, error) {
	var events provider.EventStream
	fresh := true
	var err error
	if options.Held == nil {
		events, err = mux.Events(panes)
		if err != nil {
			return nil, "", false, err
		}
		defer events.Close()
		if wake != nil {
			events.WakeOn(waker)
		}
	} else {
		events, fresh, err = options.Held.Get(mux, panes)
		if err != nil {
			options.Held.Close()
			return nil, "", false, err
		}
	}
	if fresh {
		for _, tracker := range trackers {
			tracker.Refresh()
			tracker.Fresh = true
		}
	}
	if options.Strict && trackers[0].Error != "" && trackers[0].Error != "agent_not_found" {
		found, why := ahead(trackers[0])
		return found, why, true, nil
	}
	ask := math.Inf(1)
	tick := options.Tick
	if options.Held != nil {
		tick = options.Held.Tick(tick)
	}
	if tick != nil && *tick != 0 {
		ask = min(ask, *tick)
	}
	read, judged := laneNow(), laneNow()
	moved := false
	for _, tracker := range trackers {
		if tracker.Pane != "" && !contains(panes, tracker.Pane) {
			moved = true
		}
	}
	for !moved {
		if wake.take() { // taken before judging: a change from here on wakes the next Next
			for _, tracker := range trackers {
				// a sighting, not fresh: the wake does not say whose file changed, so each lane is judged only
				// when its files' stats moved (one lane's write reads no other lane's files)
				tracker.Sighted = true
			}
		}
		now := laneNow()
		if now.Sub(judged).Seconds() >= files {
			judged = now
			for _, tracker := range trackers {
				tracker.Fresh = true
			}
		}
		var found []Found
		for _, tracker := range trackers {
			if tracker.OwesJudging(now) {
				if verdict := tracker.Judge(&now); verdict.Ends {
					found = append(found, Found{tracker, verdict})
				}
			}
		}
		if len(found) > 0 {
			return reconcile(trackers, found, &now), "", true, nil
		}
		left := deadline.Sub(now).Seconds()
		if left <= 0 {
			return nil, "timeout", true, nil
		}
		if options.Stop != nil && options.Stop() {
			return nil, "stopped", true, nil
		}
		if now.Sub(read).Seconds() >= FileBackstopS {
			read = now
			for _, tracker := range trackers {
				tracker.Refresh()
			}
			for _, tracker := range trackers {
				if tracker.Pane != "" && !contains(panes, tracker.Pane) {
					moved = true
				}
			}
			continue
		}
		wait := min(left, ask, files-now.Sub(judged).Seconds(), FileBackstopS-now.Sub(read).Seconds())
		for _, tracker := range trackers {
			if due := tracker.Due(); due != nil {
				wait = min(wait, due.Sub(now).Seconds())
			}
		}
		event, err := events.Next(max(0, wait))
		if err != nil {
			if options.Held != nil {
				options.Held.Close()
			}
			return nil, "", false, &dropped{err}
		}
		if event == nil {
			continue
		}
		if take(event, trackers) {
			moved = true
		}
	}
	return nil, "", false, nil
}

// take applies one event to the lanes it names; true when a lane's agent turned up in another pane.
func take(event *provider.Event, trackers []*Tracker) bool {
	moved := false
	if event.Kind == "changed" {
		for _, tracker := range trackers {
			if !contains(event.Panes, tracker.Pane) {
				continue
			}
			seen, _ := LaneLook(tracker.Lane, true, nil)
			if seen.Pane != "" && seen.Pane != tracker.Pane {
				moved = true
			}
			if seen.Pane != "" || (seen.Error == "agent_not_found" && !event.Moved) {
				tracker.See(seen.State, seen.Error, seen.Pane, nil, seen.Note, LookTime(seen.Pane))
			}
		}
		return moved
	}
	var at *float64
	if event.UpdatedAt != nil {
		value := float64(event.UpdatedAt.UnixNano()) / 1e9
		at = &value
	}
	for _, tracker := range trackers {
		if event.State != "" && contains(event.Panes, tracker.Pane) {
			tracker.See(event.State, "", "", nil, event.Note, at)
		}
	}
	return moved
}

// reconcile reads and judges every other lane before a wake reports.
func reconcile(trackers []*Tracker, found []Found, when *time.Time) []Found {
	ended := map[*Tracker]bool{}
	for _, item := range found {
		ended[item.Tracker] = true
	}
	now := laneNow()
	if when != nil {
		now = *when
	}
	for _, tracker := range trackers {
		if !ended[tracker] {
			tracker.Refresh()
			if verdict := tracker.Judge(&now); verdict.Ends {
				found = append(found, Found{tracker, verdict})
			}
		}
	}
	return found
}
