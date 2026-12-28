package lane

// What `lane start` says of its caller's listener where lane keeps none (#597): a start prints one line per harness,
// `<harness> listener: <state>`, and the wait to arm when nothing tells the caller its lanes' events. The kept ones
// (Codex on the shared app-server, agy) are listener_keeper.go's; these are Pi's extension, Claude Code's managed hook
// and an embedded Codex. `lane help wakers` is the whole table (texts.go).

import (
	"fmt"
	"os"

	"github.com/whirmill/loomatic/tools/loomux/internal/shared"
)

// unkeptListener is the listener line of a caller whose harness lane keeps no listener for, after a start of lane: "" for
// a caller of no harness lane knows (a script, the user's own shell) and in a command another machine forwarded here (the
// caller's machine says it).
func unkeptListener(lane string) string {
	if Forwarded != nil {
		return ""
	}
	if piCalls() {
		if piWillListen(lane, DeliveryCaller(nil)) {
			return fmt.Sprintf("pi listener: extension (it follows %s once this command ends): a message per event, arm "+
				"nothing; send with the lane_wait tool", lane)
		}
		return fmt.Sprintf("pi listener: none follows %s: the lane_wait tool sends to it and waits; re-arm only a lane_wait "+
			"that says so", lane)
	}
	codex := os.Getenv("CODEX_THREAD_ID")
	if os.Getenv("CLAUDECODE") == "1" && codex == "" && os.Getenv(agyConversation) == "" {
		if rewakeHooked() {
			return fmt.Sprintf("claude listener: hook (the managed %s rewake --claude wakes you with your lanes' events "+
				"from each turn's end): arm nothing; the hook says so if it cannot wait", Tool)
		}
		why := "no managed rewake hook at turn end in your Claude Code settings"
		if rewakeInstalled() {
			why = "outside Rex and Herdr its hook waits for nothing"
		}
		return fmt.Sprintf("claude listener: none (%s): arm one %s watch --mine as its own run_in_background command, "+
			"again after each event", why, Tool)
	}
	if codexThreadID.MatchString(codex) && !codexOwn.shared && codexAbove() {
		return fmt.Sprintf("codex listener: none (an embedded Codex, which codex queue never reaches): a %s wait per "+
			"event; it detaches and notifies instead of waking you, and your next wait returns that outcome", Tool)
	}
	return ""
}

// codexAbove is whether the first harness this command runs below is a Codex: a variable a Codex left to a program it did
// not start (cron, another harness) names no caller of this command.
func codexAbove() bool {
	rows, ok := processRows()
	if !ok {
		return false
	}
	pid := int64(os.Getpid())
	for range shared.AncestryMax {
		row, ok := rows[pid]
		if !ok || row.parent <= 1 {
			return false
		}
		pid = row.parent
		if harness := harnessOf(rows[pid].command); harness != "" {
			return harness == "codex"
		}
	}
	return false
}
