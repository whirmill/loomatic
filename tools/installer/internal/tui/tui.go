// Package tui is the bootstrap's interactive selector (the Python's bootstrap_tui.py, a curses screen): the same
// layout (Selection Matrix, Inspector, Plan, banner, footer), keys and selection rules, drawn with ANSI sequences on a
// terminal in raw mode (golang.org/x/term). The selection rules (Model) are a plain state machine; Run is the only
// part that touches the terminal.
package tui

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/term"

	"github.com/whirmill/loomatic/tools/installer/internal/py"
)

// ErrAborted is the selector left without applying (q or Esc).
var ErrAborted = errors.New("Bootstrap selection aborted")

// MuxBackendCycle is the mux backend question's cycle: unset first, so it is never forced.
var MuxBackendCycle = []string{"", "rex", "herdr"}

// MuxBackendText is the Plan panel's explanation of the choice.
var MuxBackendText = []string{
	"Mux backend: this machine's multiplexer outside a Rex or Herdr session (inside one, the session decides) and " +
		"the one backend it installs: a choice selects its component (the other stays opt-in). m cycles not set / " +
		"rex / herdr; not set installs no backend (later: install --mux-backend rex|herdr).",
	"On Linux, Herdr is the local terminal UI and Rex a server you drive from the Rex app or CLI.",
}

// Keys the model reads (curses' codes for the special ones).
const (
	KeyUp       = 259
	KeyDown     = 258
	KeyPageDown = 338
	KeyPageUp   = 339
	KeyEnter    = 343
	KeyEscape   = 27
)

// Item is one selectable component.
type Item struct {
	Name, Section, Group, DisplayName, Description, Status, Strategy string
	Consequences, Targets, BackupTargets, Meta, ManagedSections      []string
}

// ItemFromObject reads an item the install app built (build_selection_items).
func ItemFromObject(object *py.Object) Item {
	list := func(key string) []string {
		var out []string
		for _, value := range py.Iter(py.GetOr(object, key, []any{})) {
			out = append(out, py.Str(value))
		}
		return out
	}
	text := func(key string) string { return py.Str(py.GetOr(object, key, "")) }
	return Item{text("name"), text("section"), text("group"), text("display_name"), text("description"),
		text("status"), text("strategy"), list("consequences"), list("targets"), list("backup_targets"), list("meta"),
		list("managed_sections")}
}

// Model is the selector's state.
type Model struct {
	Items             []Item
	ComponentDefaults map[string]bool
	Selected          map[string]bool
	Context           map[string]string // os, package_manager
	Index             int
	Applied           bool
	OfferMuxBackend   bool
	MuxBackend        string
	backendByChoice   string
}

// New is a model with the defaults selected.
func New(items []Item, defaults []string, context map[string]string, offerMuxBackend bool) *Model {
	model := &Model{Items: items, ComponentDefaults: map[string]bool{}, Selected: map[string]bool{},
		Context: context, OfferMuxBackend: offerMuxBackend}
	for _, name := range defaults {
		model.ComponentDefaults[name] = true
		model.Selected[name] = true
	}
	return model
}

// Result is the selected names in item order.
func (m *Model) Result() []string {
	var out []string
	for _, item := range m.Items {
		if m.Selected[item.Name] {
			out = append(out, item.Name)
		}
	}
	return out
}

func (m *Model) components() map[string]bool {
	out := map[string]bool{}
	for _, item := range m.Items {
		if item.Section == "component" {
			out[item.Name] = true
		}
	}
	return out
}

// Key applies one key; done reports Enter (applied) or q/Esc (aborted).
func (m *Model) Key(key int) (done bool) {
	switch key {
	case KeyUp, 'k':
		m.Index = max(0, m.Index-1)
	case KeyDown, 'j':
		m.Index = min(len(m.Items)-1, m.Index+1)
	case KeyPageDown:
		m.Index = min(len(m.Items)-1, m.Index+8)
	case KeyPageUp:
		m.Index = max(0, m.Index-8)
	default:
		m.SelectKey(key)
	}
	switch key {
	case 10, 13, KeyEnter:
		m.Applied = true
		return true
	case 'q', 'Q', KeyEscape:
		return true
	}
	return false
}

// SelectKey is the selection keys: a all, n none, d/r defaults, m the mux backend, Space the current item.
func (m *Model) SelectKey(key int) {
	switch key {
	case 'a', 'A':
		m.Selected = map[string]bool{}
		for _, item := range m.Items {
			m.Selected[item.Name] = true
		}
	case 'n', 'N':
		m.Selected = map[string]bool{}
	case 'd', 'D', 'r', 'R':
		m.Selected = map[string]bool{}
		for name := range m.ComponentDefaults {
			m.Selected[name] = true
		}
	case 'm', 'M':
		m.CycleMuxBackend()
		return
	case ' ':
		m.toggleCurrent()
	default:
		return
	}
	m.ReconcileMuxBackend()
}

// ReconcileMuxBackend drops a backend choice whose component left the selection (or with mux deselected).
func (m *Model) ReconcileMuxBackend() {
	components := m.components()
	if m.MuxBackend != "" && (!m.Selected["mux"] || (components[m.MuxBackend] && !m.Selected[m.MuxBackend])) {
		m.MuxBackend = ""
	}
	if !m.Selected[m.backendByChoice] {
		m.backendByChoice = ""
	}
}

// CycleMuxBackend is m: not set, rex, herdr, then not set again; only when offered and mux is selected.
func (m *Model) CycleMuxBackend() {
	if !m.OfferMuxBackend || !m.Selected["mux"] {
		return
	}
	position := slices.Index(MuxBackendCycle, m.MuxBackend)
	m.MuxBackend = MuxBackendCycle[(position+1)%len(MuxBackendCycle)]
	if m.backendByChoice != "" {
		delete(m.Selected, m.backendByChoice)
		m.backendByChoice = ""
	}
	if m.components()[m.MuxBackend] && !m.Selected[m.MuxBackend] {
		m.Selected[m.MuxBackend] = true
		m.backendByChoice = m.MuxBackend
	}
}

// MuxBackendLines is the Plan panel's lines on the choice: none unless offered with mux selected.
func (m *Model) MuxBackendLines() []string {
	if !m.OfferMuxBackend || !m.Selected["mux"] {
		return nil
	}
	chosen := m.MuxBackend
	if chosen == "" {
		chosen = "not set (m to choose; nothing is written, no backend installed)"
	}
	return append([]string{"", "Mux backend outside sessions: " + chosen}, MuxBackendText...)
}

func (m *Model) toggleCurrent() {
	name := m.Items[m.Index].Name
	if m.Selected[name] {
		delete(m.Selected, name)
	} else {
		m.Selected[name] = true
	}
}

func (m *Model) count(section string, selected bool) int {
	count := 0
	for _, item := range m.Items {
		if item.Section == section && (!selected || m.Selected[item.Name]) {
			count++
		}
	}
	return count
}

// Attributes of a cell (curses' A_* and color pairs).
const (
	attrBold = 1 << iota
	attrReverse
	attrDim
	colorShift = 8
)

const (
	colorBanner = iota + 1
	colorSelected
	colorReady
	colorAccent
	colorMuted
	colorWarning
)

// Screen is a grid of cells the selector draws into, flushed as ANSI.
type Screen struct {
	Height, Width int
	cells         [][]rune
	attrs         [][]int
	Colors        bool
}

// NewScreen is an empty screen.
func NewScreen(height, width int, colors bool) *Screen {
	screen := &Screen{Height: height, Width: width, Colors: colors}
	for row := 0; row < height; row++ {
		screen.cells = append(screen.cells, []rune(strings.Repeat(" ", width)))
		screen.attrs = append(screen.attrs, make([]int, width))
	}
	return screen
}

func (s *Screen) attr(color, fallback int) int {
	if s.Colors {
		return color << colorShift
	}
	return fallback
}

// AddN writes at most n characters of text at (y, x), clipped to the screen.
func (s *Screen) AddN(y, x int, text string, n, attr int) {
	if y < 0 || y >= s.Height {
		return
	}
	for index, r := range []rune(text) {
		if index >= n || x+index >= s.Width {
			break
		}
		if x+index >= 0 {
			s.cells[y][x+index] = r
			s.attrs[y][x+index] = attr
		}
	}
}

func ljust(text string, width int) string {
	if count := utf8.RuneCountInString(text); count < width {
		return text + strings.Repeat(" ", width-count)
	}
	return text
}

// Draw renders the model, as the curses screen did.
func (m *Model) Draw(s *Screen) {
	height, width := s.Height, s.Width
	manager := m.Context["package_manager"]
	if manager == "" {
		manager = "manual"
	}
	banner := fmt.Sprintf(" LOOMATIC CONTROL CENTER  [%s / %s] ", m.Context["os"], manager)
	s.AddN(0, 0, ljust(banner, width-1), width-1, s.attr(colorBanner, attrReverse|attrBold))
	summary := fmt.Sprintf("components %d/%d", m.count("component", true), m.count("component", false))
	if len(m.MuxBackendLines()) > 0 {
		backend := m.MuxBackend
		if backend == "" {
			backend = "not set"
		}
		summary += fmt.Sprintf("  mux backend %s (m)", backend)
	}
	s.AddN(1, 0, ljust(summary, width-1), width-1, s.attr(colorMuted, attrDim))
	split := max(38, width/2)
	detailHeight := max(10, height/2)
	m.drawBox(s, 2, 0, height-4, split, "Selection Matrix")
	m.drawBox(s, 2, split, detailHeight, width-split, "Inspector")
	m.drawBox(s, 2+detailHeight, split, height-4-detailHeight, width-split, "Plan")
	m.drawList(s, 3, 1, height-6, split-2)
	m.drawDetails(s, 3, split+1, detailHeight-2, width-split-2)
	m.drawPlan(s, 3+detailHeight, split+1, height-6-detailHeight, width-split-2)
	footer := "j/k move  PgUp/PgDn page  Space toggle  d/r defaults  a all  n none  Enter apply  q cancel"
	if m.OfferMuxBackend {
		footer = strings.Replace(footer, "  Enter apply", "  m mux backend  Enter apply", 1)
	}
	s.AddN(height-1, 0, ljust(footer, width-1), width-1, s.attr(colorBanner, attrReverse))
}

func (m *Model) drawBox(s *Screen, y, x, height, width int, title string) {
	line := "+" + strings.Repeat("-", max(0, width-2)) + "+"
	s.AddN(y, x, line, width, 0)
	for row := y + 1; row < y+height-1; row++ {
		s.AddN(row, x, "|", 1, 0)
		s.AddN(row, x+width-1, "|", 1, 0)
	}
	s.AddN(y+height-1, x, line, width, 0)
	s.AddN(y, x+2, "[ "+title+" ]", max(1, width-4), s.attr(colorAccent, attrBold))
}

func (m *Model) drawList(s *Screen, y, x, height, width int) {
	row := y
	lastSection, lastGroup := "\x00", "\x00"
	for index, item := range m.Items {
		if item.Section != lastSection && row < y+height {
			s.AddN(row, x, ljust(strings.ToUpper(item.Section), width), width, s.attr(colorAccent, attrBold))
			row++
			lastSection, lastGroup = item.Section, "\x00"
		}
		if item.Group != lastGroup && row < y+height {
			s.AddN(row, x, ljust("  ["+item.Group+"]", width), width, s.attr(colorMuted, attrDim))
			row++
			lastGroup = item.Group
		}
		if row >= y+height {
			break
		}
		marker := "[ ]"
		if m.Selected[item.Name] {
			marker = "[x]"
		}
		status := ""
		if item.Status != "" {
			status = " <" + item.Status + ">"
		}
		prefix := " "
		attr := 0
		if index == m.Index {
			prefix, attr = ">", attrBold
		}
		if m.Selected[item.Name] {
			attr |= s.attr(colorSelected, 0)
		} else if item.Status == "ready" {
			attr |= s.attr(colorReady, 0)
		}
		s.AddN(row, x, ljust(prefix+" "+marker+" "+item.DisplayName+status, width), width, attr)
		row++
	}
}

// Wrap is textwrap.wrap without its hyphen breaks (a deliberate difference: a hyphenated word breaks only when longer
// than the width): tabs expanded, words filled to width keeping their spaces, a longer word filling the line's rest.
func Wrap(text string, width int) []string {
	if width < 1 {
		width = 1
	}
	// expandtabs(8), then each of textwrap's whitespace characters becomes a space.
	var expanded []rune
	column := 0
	for _, r := range text {
		switch {
		case r == '\t':
			for pad := 8 - column%8; pad > 0; pad-- {
				expanded = append(expanded, ' ')
			}
			column += 8 - column%8
		case r == '\n' || r == '\r':
			expanded = append(expanded, ' ')
			column = 0
		case r == '\v' || r == '\f':
			expanded = append(expanded, ' ')
			column++
		default:
			expanded = append(expanded, r)
			column++
		}
	}
	// The chunks: runs of spaces and runs of the rest (textwrap's words, without its hyphen breaks).
	var chunks [][]rune
	for index := 0; index < len(expanded); {
		end := index
		for end < len(expanded) && (expanded[end] == ' ') == (expanded[index] == ' ') {
			end++
		}
		chunks = append(chunks, expanded[index:end])
		index = end
	}
	blank := func(chunk []rune) bool { return len(chunk) > 0 && chunk[0] == ' ' }
	var lines []string
	for len(chunks) > 0 {
		if blank(chunks[0]) && len(lines) > 0 {
			chunks = chunks[1:]
			continue
		}
		var line [][]rune
		length := 0
		for len(chunks) > 0 && length+len(chunks[0]) <= width {
			line = append(line, chunks[0])
			length += len(chunks[0])
			chunks = chunks[1:]
		}
		if left := width - length; len(chunks) > 0 && len(chunks[0]) > width && left > 0 {
			// A word longer than the width fills what is left of the line (textwrap's break_long_words).
			line = append(line, chunks[0][:left])
			chunks[0] = chunks[0][left:]
		}
		if len(line) > 0 && blank(line[len(line)-1]) {
			line = line[:len(line)-1]
		}
		var joined []rune
		for _, chunk := range line {
			joined = append(joined, chunk...)
		}
		if len(joined) > 0 {
			lines = append(lines, string(joined))
		}
	}
	return lines
}

func wrapOr(text string, width int) []string {
	if lines := Wrap(text, width); len(lines) > 0 {
		return lines
	}
	return []string{text}
}

func (m *Model) drawDetails(s *Screen, y, x, height, width int) {
	item := m.Items[m.Index]
	selected := "no"
	if m.Selected[item.Name] {
		selected = "yes"
	}
	lines := []string{item.DisplayName, "", item.Description, "", "Section: " + item.Section, "Group: " + item.Group,
		"Strategy: " + item.Strategy, "Selected: " + selected}
	if item.Status != "" {
		lines = append(lines, "Detected on host: "+item.Status)
	}
	lines = append(lines, item.Meta...)
	wrapWidth := max(10, width-1)
	if len(item.Consequences) > 0 {
		lines = append(lines, "", "Consequences:")
		for _, consequence := range item.Consequences {
			lines = append(lines, wrapOr("- "+consequence, wrapWidth)...)
		}
	}
	for _, group := range []struct {
		title string
		items []string
	}{{"Targets:", item.Targets}, {"Backup targets:", item.BackupTargets}} {
		if len(group.items) > 0 {
			lines = append(lines, "", group.title)
			for _, target := range group.items {
				lines = append(lines, wrapOr(target, wrapWidth)...)
			}
		}
	}
	for offset, line := range lines[:min(len(lines), max(0, height))] {
		attr := 0
		if offset == 0 {
			attr = attrBold
		}
		s.AddN(y+offset, x, ljust(line, width), width, attr)
	}
}

func (m *Model) drawPlan(s *Screen, y, x, height, width int) {
	current := m.Items[m.Index]
	var names []string
	sections := map[string]bool{}
	backups := 0
	for _, item := range m.Items {
		if item.Section == "component" && m.Selected[item.Name] {
			names = append(names, item.Name)
			for _, section := range item.ManagedSections {
				sections[section] = true
			}
			backups += len(item.BackupTargets)
		}
	}
	selected := "none"
	if len(names) > 0 {
		selected = strings.Join(names, ", ")
	}
	var sorted []string
	for section := range sections {
		sorted = append(sorted, section)
	}
	sort.Strings(sorted)
	codex := strings.Join(sorted, ", ")
	if codex == "" {
		codex = "none"
	}
	lines := []string{"Current focus: " + current.DisplayName, "Selected components: " + selected, "",
		"Impact snapshot:", "- managed Codex sections: " + codex, fmt.Sprintf("- backup targets in scope: %d", backups),
		"", "Operator note:", "- Enter applies exactly this plan.", "- d restores the recommended workstation profile."}
	var extra []string
	if backend := m.MuxBackendLines(); len(backend) > 1 {
		for _, text := range backend[1:] {
			extra = append(extra, Wrap(text, max(10, width-1))...)
		}
	}
	lines = slices.Insert(lines, 2, extra...)
	for offset, line := range lines[:min(len(lines), max(0, height))] {
		attr := 0
		if offset == 0 || offset == 3+len(extra) || offset == 7+len(extra) {
			attr = attrBold
		}
		s.AddN(y+offset, x, ljust(line, width), width, attr)
	}
}

// sgr is the ANSI sequence of an attribute.
func sgr(attr int) string {
	codes := []string{"0"}
	if attr&attrBold != 0 {
		codes = append(codes, "1")
	}
	if attr&attrDim != 0 {
		codes = append(codes, "2")
	}
	if attr&attrReverse != 0 {
		codes = append(codes, "7")
	}
	switch attr >> colorShift {
	case colorBanner:
		codes = append(codes, "30", "46")
	case colorSelected:
		codes = append(codes, "30", "42")
	case colorReady:
		codes = append(codes, "32")
	case colorAccent:
		codes = append(codes, "36")
	case colorMuted:
		codes = append(codes, "34")
	case colorWarning:
		codes = append(codes, "33")
	}
	return "\x1b[" + strings.Join(codes, ";") + "m"
}

// Flush writes the screen (home, every row, attributes as SGR).
func (s *Screen) Flush(out io.Writer) {
	var buffer strings.Builder
	buffer.WriteString("\x1b[H")
	for row := 0; row < s.Height; row++ {
		fmt.Fprintf(&buffer, "\x1b[%d;1H", row+1)
		current := -1
		for column := 0; column < s.Width; column++ {
			if s.attrs[row][column] != current {
				current = s.attrs[row][column]
				buffer.WriteString(sgr(current))
			}
			buffer.WriteRune(s.cells[row][column])
		}
		buffer.WriteString("\x1b[0m")
	}
	io.WriteString(out, buffer.String())
}

// EscapeDelay is how long an Esc waits for the rest of an escape sequence (curses' ESCDELAY): a sequence split across
// reads (a slow terminal, SSH) still decodes, and a lone Esc is Esc after it.
var EscapeDelay = 100 * time.Millisecond

// Interrupted is the selector stopped by a signal: SIGTERM, SIGHUP, or SIGINT (also Ctrl-C, which raw mode reads as a
// byte where curses' cbreak mode delivered SIGINT). Run restores the terminal, then the process dies of the signal, as
// the Python's uncaught KeyboardInterrupt (or default signal action) ends it.
type Interrupted struct{ Signal syscall.Signal }

func (i *Interrupted) Error() string { return "selector interrupted by " + i.Signal.String() }

type readResult struct {
	r   rune
	err error
}

// Keys reads a terminal's runes on demand, one read per request, so nothing is read ahead of the selector (what is
// typed after it belongs to what runs next); a request that timed out stays pending and its rune comes next. A signal
// on signals ends a wait with *Interrupted.
type Keys struct {
	requests chan struct{}
	results  chan readResult
	pending  bool
	signals  <-chan os.Signal
}

// NewKeys reads in's runes.
func NewKeys(in io.Reader) *Keys {
	keys := &Keys{requests: make(chan struct{}), results: make(chan readResult, 1)}
	reader := bufio.NewReader(in)
	go func() {
		for range keys.requests {
			r, _, err := reader.ReadRune()
			keys.results <- readResult{r, err}
		}
	}()
	return keys
}

// next is the next rune; wait < 0 waits for it, else ok is false when none came within wait.
func (k *Keys) next(wait time.Duration) (r rune, ok bool, err error) {
	if !k.pending {
		k.requests <- struct{}{}
		k.pending = true
	}
	var timeout <-chan time.Time
	if wait >= 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		timeout = timer.C
	}
	select {
	case result := <-k.results:
		k.pending = false
		return result.r, result.err == nil, result.err
	case received := <-k.signals:
		return 0, false, &Interrupted{received.(syscall.Signal)}
	case <-timeout:
		return 0, false, nil
	}
}

// ReadKey reads one key from a raw terminal: escape sequences become the curses codes, a lone Esc is KeyEscape, Ctrl-C
// is *Interrupted (SIGINT).
func ReadKey(in *Keys) (int, error) {
	r, _, err := in.next(-1)
	if err != nil {
		return 0, err
	}
	if r == 0x03 {
		return 0, &Interrupted{syscall.SIGINT}
	}
	if r != 0x1b {
		return int(r), nil
	}
	next, ok, err := in.next(EscapeDelay)
	if stop := (*Interrupted)(nil); errors.As(err, &stop) {
		return 0, err
	}
	if !ok || (next != '[' && next != 'O') {
		return KeyEscape, nil
	}
	var sequence []rune
	for {
		r, ok, err := in.next(EscapeDelay)
		if stop := (*Interrupted)(nil); errors.As(err, &stop) {
			return 0, err
		}
		if !ok {
			break
		}
		sequence = append(sequence, r)
		if (r >= 'A' && r <= 'Z') || r == '~' {
			break
		}
	}
	switch string(sequence) {
	case "A":
		return KeyUp, nil
	case "B":
		return KeyDown, nil
	case "5~":
		return KeyPageUp, nil
	case "6~":
		return KeyPageDown, nil
	case "M":
		return KeyEnter, nil
	}
	return 0, nil
}

// ShouldLaunch reports the selector runs: no --yes, no list given, a terminal on both ends.
func ShouldLaunch(yes, listGiven bool) bool {
	if yes || listGiven {
		return false
	}
	return isTerminal(int(os.Stdin.Fd())) && isTerminal(int(os.Stdout.Fd()))
}

// isTerminal is term.IsTerminal (a variable: the tests stand a terminal in).
var isTerminal = term.IsTerminal

const (
	enterScreen = "\x1b[?1049h\x1b[?25l"        // the alternate screen, no cursor (curses' initscr, curs_set(0))
	leaveScreen = "\x1b[0m\x1b[?25h\x1b[?1049l" // back, as curses' endwin
)

// Run shows the selector on the terminal until Enter (the selection) or q/Esc (ErrAborted). The terminal is restored
// on every way out: a return, an error, a panic, and SIGINT (Ctrl-C), SIGTERM or SIGHUP, after which the process dies
// of that signal.
func (m *Model) Run() ([]string, error) {
	chosen, err := m.run(os.Stdin, os.Stdout)
	if stop := (*Interrupted)(nil); errors.As(err, &stop) {
		raise(stop.Signal)
	}
	return chosen, err
}

// raise ends the process by sig, its default action (a parent sees it die of the signal), else (sig ignored since the
// start, as under nohup) exits 128+sig.
var raise = func(sig syscall.Signal) {
	signal.Reset(sig)
	_ = syscall.Kill(syscall.Getpid(), sig)
	time.Sleep(time.Second)
	os.Exit(128 + int(sig))
}

func (m *Model) run(stdin, stdout *os.File) ([]string, error) {
	input, output := int(stdin.Fd()), int(stdout.Fd())
	// Caught before raw mode and until the terminal is back (deferred calls run last in, first out).
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	defer signal.Stop(signals)
	state, err := term.MakeRaw(input)
	if err != nil {
		return nil, err
	}
	defer term.Restore(input, state)
	fmt.Fprint(stdout, enterScreen)
	defer fmt.Fprint(stdout, leaveScreen)
	colors := os.Getenv("TERM") != "dumb"
	keys := NewKeys(stdin)
	keys.signals = signals
	for {
		width, height, err := term.GetSize(output)
		if err != nil {
			return nil, err
		}
		fmt.Fprint(stdout, "\x1b[2J")
		if height < 24 || width < 88 {
			screen := NewScreen(1, max(1, width), colors)
			screen.AddN(0, 0, "Resize terminal to at least 88x24 for the bootstrap TUI.", max(1, width-1), 0)
			screen.Flush(stdout)
			key, err := ReadKey(keys)
			if err != nil {
				return nil, err
			}
			if key == KeyEscape || key == 'q' || key == 'Q' {
				return nil, ErrAborted
			}
			continue
		}
		screen := NewScreen(height, width, colors)
		m.Draw(screen)
		screen.Flush(stdout)
		key, err := ReadKey(keys)
		if err != nil {
			return nil, err
		}
		if m.Key(key) {
			break
		}
	}
	if !m.Applied {
		return nil, ErrAborted
	}
	return m.Result(), nil
}
