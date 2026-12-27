package lane

// The declared Rex gap (#479): a backend without pane-state-hook runs no lane guard, so nothing but an armed wait or
// watch tells a coordinator that a working lane blocked or ended. Where a command leaves such a lane with no wait
// armed (a start, a send --no-wait nothing covers, a wait or watch that ends with the lane still working) it says so
// in one line; a backend with the hook (Herdr's laneguard plugin) prints nothing. It is a notice, never a refusal.

import (
	"fmt"
	"slices"
	"strings"

	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// LeftWorking is whether this wait or watch ended with its lanes still working (a timeout, a server that did not
// answer): with Checkpointed (a checkpoint, a job notice) the ends that leave a lane with no wait armed.
var LeftWorking bool

// leftWorkingField is the trailer field a forwarded wait or watch sets when it ended with its lanes still working: the
// caller's machine, whose backend notifies or not, prints the line.
const leftWorkingField = "left_working"

// NoNetLine is the line that names the gap for lanes ("" names the caller's lanes), "" when the caller's backend has
// pane-state-hook or in a command another machine forwarded here (the caller's machine says it).
func NoNetLine(lanes ...string) string {
	if Forwarded != nil {
		return ""
	}
	backend := orDefault(LauncherBackend, Backend)
	if backend == "" || shared.HasCapability(backend, shared.PaneStateHook) {
		return ""
	}
	subject := "your lanes block or end"
	if len(lanes) == 1 {
		subject = lanes[0] + " blocks or ends"
	} else if len(lanes) > 1 {
		subject = strings.Join(lanes, ", ") + " block or end"
	}
	return fmt.Sprintf("%s runs no hook on a lane's state (capability %s): only an armed wait or watch tells you when "+
		"%s; arm %s watch --mine as its own background command and keep it armed.", shared.BackendLabels[backend],
		shared.PaneStateHook.Flag, subject, Tool)
}

// startGap is a start's line: an owner-facing lane is nobody's to wait on, a --mine watch or live listener of the
// caller's that follows the new lane covers it, and a reroute that resends the lane's brief next says it after that send (resends).
func startGap(lane string, ownerFacing, resends bool) string {
	if ownerFacing || resends {
		return ""
	}
	if running := MineCoverage(lane, DeliveryCaller(nil)); running != nil && !running.Settling {
		return ""
	}
	return NoNetLine(lane)
}

// waitGap is an ended wait's line: its lane still works (a checkpoint, a job notice, a timeout; a forwarded wait's
// trailer says so) and no --mine watch or live listener of the caller's follows it. A forwarded wait here only records it.
func waitGap(lane, who string, pending *Pending) string {
	left := Checkpointed || LeftWorking
	if Forwarded != nil {
		if left && ForwardResult != nil {
			ForwardResult.Set(leftWorkingField, true)
		}
		return ""
	}
	if pending != nil && pending.Answer != nil && pending.Answer.Trailer != nil {
		left = left || pending.Answer.Trailer.Truthy(leftWorkingField)
	}
	if !left {
		return ""
	}
	if running := MineCoverage(lane, who); running != nil && !running.Settling && !laneWatchSettling(lane, who,
		running.PID) { // as Coverage: a --mine watch whose lane marker says it settles covers nothing
		return ""
	}
	return NoNetLine(lane)
}

// watchGap is an ended watch's line: it timed out (here, or on a machine it forwarded a watch to: its trailer says so)
// or its message re-arms a watch (lanes it followed still work), never when nothing is left to watch. A forwarded
// watch here only records a timeout. The caller's live listener that follows every one of the watch's lanes leaves no gap.
func watchGap(message string, lanes []string) string {
	if Forwarded != nil {
		if LeftWorking && ForwardResult != nil {
			ForwardResult.Set(leftWorkingField, true)
		}
		return ""
	}
	if len(lanes) > 0 && !slices.ContainsFunc(lanes, func(lane string) bool { return listenerOn(lane, Caller) == nil }) {
		return ""
	}
	if LeftWorking {
		return NoNetLine()
	}
	for _, line := range splitLines(message) {
		if strings.HasPrefix(line, "Re-arm: "+Tool+" watch ") {
			return NoNetLine()
		}
	}
	return ""
}

// beforeRearm is a watch's message with line put just before its last Re-arm: line (as watchClosing.sentWhileSettling
// finds it), at its end without one: the message still ends with the re-arm command.
func beforeRearm(message, line string) string {
	lines := splitLines(message)
	for index := len(lines) - 1; index >= 0; index-- {
		if strings.HasPrefix(lines[index], "Re-arm:") {
			return strings.Join(append(append(append([]string{}, lines[:index]...), line), lines[index:]...), "\n")
		}
	}
	return message + "\n" + line
}
