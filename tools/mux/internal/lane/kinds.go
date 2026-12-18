package lane

// Outcome is a lane's situation, one per observation (judge), most important first (Outcomes). Python's StrEnum:
// each member is its value, in records, events and rows. Every switch on one ends in a default that panics, as the
// Python's `assert_never` (kinds_test.go checks every switch covers every member).
type Outcome string

const (
	OutcomeResult     Outcome = "result"
	OutcomeCheckpoint Outcome = "checkpoint"
	OutcomeBlocked    Outcome = "blocked"
	OutcomeGone       Outcome = "gone"
	OutcomeFailed     Outcome = "failed"
	OutcomeSettled    Outcome = "settled"
	OutcomeQuiet      Outcome = "quiet"
	OutcomeIdleOnJob  Outcome = "idle-on-job"
	OutcomeIdle       Outcome = "idle"
	OutcomeWorking    Outcome = "working"
	OutcomeError      Outcome = "error"
)

// Outcomes is every outcome, most important first.
var Outcomes = []Outcome{OutcomeResult, OutcomeCheckpoint, OutcomeBlocked, OutcomeGone, OutcomeFailed, OutcomeSettled,
	OutcomeQuiet, OutcomeIdleOnJob, OutcomeIdle, OutcomeWorking, OutcomeError}

// OutcomeOf is Outcome.of: the member named by a value read from a record or a remote row; "" for anything else.
func OutcomeOf(value any) Outcome {
	text, ok := value.(string)
	if !ok {
		return ""
	}
	for _, outcome := range Outcomes {
		if string(outcome) == text {
			return outcome
		}
	}
	return ""
}

// Submitted is what the submission of a prompt showed (a send marker's `submitted`).
type Submitted string

const (
	SubmittedWorking     Submitted = "working"
	SubmittedBlocked     Submitted = "blocked"
	SubmittedExited      Submitted = "exited"
	SubmittedUnconfirmed Submitted = "unconfirmed"
)

// SubmittedAll is every Submitted member.
var SubmittedAll = []Submitted{SubmittedWorking, SubmittedBlocked, SubmittedExited, SubmittedUnconfirmed}

// SubmittedOf is Submitted.of: the member a send marker records; "" when it records none or another.
func SubmittedOf(value any) Submitted {
	text, ok := value.(string)
	if !ok {
		return ""
	}
	for _, member := range SubmittedAll {
		if string(member) == text {
			return member
		}
	}
	return ""
}

// unreachable is assert_never: a switch on a closed set met a value outside it.
func unreachable(value any) {
	panic("AssertionError: Expected code to be unreachable, but got: " + reprAny(value))
}
