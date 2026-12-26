package lane

// A lane's own background jobs (jobs.py).

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/whirmill/loomatic/internal/jsonvalue"
)

var etimePattern = regexp.MustCompile(`^(?:(?:(\d+)-)?(\d+):)?(\d+):(\d+)$`)

// ElapsedS is `ps -o etime` ([[dd-]hh:]mm:ss) in seconds; ok false when it is not one.
func ElapsedS(etime string) (float64, bool) {
	match := etimePattern.FindStringSubmatch(strings.TrimSpace(etime))
	if match == nil {
		return 0, false
	}
	parts := make([]int, 4)
	for index, text := range match[1:] {
		parts[index], _ = strconv.Atoi(orDefault(text, "0"))
	}
	return float64(((parts[0]*24+parts[1])*60+parts[2])*60 + parts[3]), true
}

// Job is a lane's own background job: the shell, the command it runs (by name only) and its age.
type Job struct {
	PID     int
	Shell   string
	Command string // "" for None
	AgeS    float64
}

func (j *Job) String() string {
	if j.Command != "" {
		return fmt.Sprintf("pid %d (%s, %s)", j.PID, j.Shell, j.Command)
	}
	return fmt.Sprintf("pid %d (%s)", j.PID, j.Shell)
}

// ProcessListing is this machine's `ps -A -o pid=,ppid=,etime=,comm=` listing, read on first use and then shared.
type ProcessListing struct {
	text *string
}

// Read is the listing (a failed read is not kept).
func (p *ProcessListing) Read() (string, error) {
	if p.text == nil {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		output, err := exec.CommandContext(ctx, "ps", "-A", "-o", "pid=,ppid=,etime=,comm=").Output()
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if err != nil {
			if _, exited := err.(*exec.ExitError); !exited {
				return "", err
			}
		}
		text := string(output)
		p.text = &text
	}
	return *p.text, nil
}

// OwnJob is the lane's own background job, if one runs.
func OwnJob(pane string, since float64, listing *ProcessListing) *Job {
	if since == 0 || pane == "" {
		return nil
	}
	root, err := ShellPID(pane)
	if err != nil {
		return nil
	}
	if listing == nil {
		listing = &ProcessListing{}
	}
	text, err := listing.Read()
	if err != nil {
		return nil
	}
	return JobIn(text, root)
}

func isDigitsOnly(text string) bool {
	if text == "" {
		return false
	}
	for _, r := range text {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// JobIn is the first own job below the pane shell root in a `ps -o pid=,ppid=,etime=,comm=` listing.
func JobIn(listing string, root int) *Job {
	children := map[int][]int{}
	ages := map[int]*float64{}
	names := map[int]string{}
	for _, row := range splitLines(listing) {
		parts := strings.Fields(row)
		if len(parts) < 4 || !isDigitsOnly(parts[0]) || !isDigitsOnly(parts[1]) {
			continue
		}
		// split(None, 3): the command keeps its spaces.
		rest := row
		for index := 0; index < 3; index++ {
			rest = strings.TrimLeft(rest, " \t")
			rest = rest[strings.IndexAny(rest, " \t"):]
		}
		command := strings.TrimSpace(rest)
		pid, _ := strconv.Atoi(parts[0])
		parent, _ := strconv.Atoi(parts[1])
		children[parent] = append(children[parent], pid)
		if age, ok := ElapsedS(parts[2]); ok {
			ages[pid] = &age
		} else {
			ages[pid] = nil
		}
		names[pid] = strings.TrimLeft(filepath.Base(command), "-")
	}
	level := append([]int{}, children[root]...)
	seen := map[int]bool{root: true}
	harness := map[int]int{}
	for _, pid := range level {
		seen[pid] = true
		harness[pid] = pid
	}
	for len(level) > 0 {
		var below []int
		for _, parent := range level {
			for _, child := range children[parent] {
				if !seen[child] {
					seen[child] = true
					harness[child] = harness[parent]
					below = append(below, child)
				}
			}
		}
		var next []int
		for _, pid := range below {
			age, started := ages[pid], ages[harness[pid]]
			if Shells[names[pid]] && harnessDaemon(children[pid], names) {
				continue // nor anything below it: the wrapper's own subshells
			}
			next = append(next, pid)
			if Shells[names[pid]] && age != nil && started != nil && *age >= JobMinS &&
				*started-*age >= HarnessGraceS {
				inner := pid
				for range 32 {
					if len(children[inner]) == 0 {
						break
					}
					inner = children[inner][0]
				}
				command := ""
				if inner != pid {
					command = names[inner]
					if _, ok := names[inner]; !ok {
						command = "?"
					}
				}
				return &Job{pid, names[pid], command, *age}
			}
		}
		level = next
	}
	return nil
}

// harnessDaemon is whether a shell, by its children kids, wraps a git daemon a harness keeps for itself (#533):
// Claude Code starts `git fsmonitor--daemon run` under `sh -c 'exec 3<&0; "$@" & ...'`, which lives as long as the
// harness and is no job of the lane's. Only a git child's arguments are read, and only the consecutive words
// `fsmonitor--daemon run` match (`git log -S fsmonitor--daemon` is a job).
func harnessDaemon(kids []int, names map[int]string) bool {
	for _, kid := range kids {
		if names[kid] != "git" {
			continue
		}
		words := strings.Fields(commandLine(kid))
		for index := 0; index+1 < len(words); index++ {
			if words[index] == "fsmonitor--daemon" && words[index+1] == "run" {
				return true
			}
		}
	}
	return false
}

// commandLine is a process's command line, "" when it cannot be read (a seam: the tests give their listing's).
var commandLine = func(pid int) string {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, "ps", "-o", "args=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return ""
	}
	return string(output)
}

// OwnMuxJob is the target's own running loomux-job on this machine, filtered to its instance.
func OwnMuxJob(target, pane string, since float64) *Job {
	if since == 0 || target == "" {
		return nil
	}
	var record *jsonvalue.Object
	if LaneName.MatchString(target) {
		record = StartRecord(target)
	}
	lane := ""
	if record != nil {
		lane = target
	}
	generation := record.Value("generation")
	rows, err := muxJobRows()
	if err != nil {
		return nil
	}
	for _, row := range rows {
		if state, _ := row.Value("state").(string); contains(jobFinal, state) {
			continue
		}
		if lane != "" {
			if !jsonvalue.Eq(row.Value("owner_lane"), lane) {
				continue
			}
			if jsonvalue.Truthy(generation) && row.Truthy("owner_generation") &&
				!jsonvalue.Eq(row.Value("owner_generation"), generation) {
				continue
			}
		} else if pane == "" || !jsonvalue.Eq(row.Value("owner_pane"), pane) || row.Truthy("owner_lane") {
			continue
		}
		pid := 0
		if number, ok := jsonvalue.Int(row.Value("pid")); ok {
			pid = int(number)
		}
		return &Job{pid, "loomux-job", orDefault(row.Str("name"), "?"), floatOf(row.Value("duration_s"))}
	}
	return nil
}

// muxJobRows is JobRows as a lane's own loomux-job lookup calls it (a seam: the Python test patches checkouts.job_rows).
var muxJobRows = JobRows
