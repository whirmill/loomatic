// Package cli parses a command line the way Python's argparse does, so a Go port keeps the commands, flags, exit
// codes and messages of the Python CLI it replaces.
//
// Options may come before, between or after the positionals; "--" ends the options. A long option takes its value as
// --name=value or --name value and may be abbreviated to a unique prefix; a short one as -xvalue or -x value, and
// short flags cluster (-yq). A value-taking option followed by another option, "--" or nothing is an error; a negative
// number (-5, -.5) and an unknown option-like argument with a space are values. Positionals are consumed as argparse
// consumes them: each run of arguments between options fills as many positionals as it can, so a "*" positional
// filled before an option takes no more values after it (they are unrecognized). -h and --help (a -h inside a
// cluster too: -yh) print the help on stdout and exit 0, as --version prints its text (Version); --help=value is a
// usage error. A usage error prints the usage and "<prog>: error: <message>" on stderr and exits 2 (ExitUsage), with
// argparse's messages: the arguments that are required, "unrecognized arguments: ...", "argument --x: expected one
// argument", "invalid choice: ...", "invalid int value: ..." (an int or a Func value is converted before its choices
// are checked, both before an exclusive group's conflict), "ambiguous option: ..." (--=x matches every long option),
// "not allowed with argument ..." (Exclusive). A subcommand (Command) is a positional like
// argparse's subparsers (after "--" too): the positionals before it are filled first, it receives every argument after
// its name, the arguments it does not recognize are reported by the top parser, and the top parser's required
// arguments are checked after it (its -h wins). A Remainder positional (argparse.REMAINDER) takes the first value and
// every argument after it as they are, options and "--" included.
//
// The usage and help are laid out as argparse lays them out (Python 3.14): the usage wrapped at the terminal width
// less 2 (COLUMNS, else the terminal of stdout, else 80), the help column at most 24, help text wrapped (the
// description and epilog kept as they are with RawDescription, argparse's RawDescriptionHelpFormatter). Not
// supported: argparse's %(default)s expansion, required mutually exclusive groups, argument groups, prefix_chars
// other than "-", and its colored output. A port whose usage differs sets Usage.
package cli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// ExitUsage is argparse's exit status for a usage error.
const ExitUsage = 2

// ErrHelp is returned by Parse when -h or --help was given (Run prints the help and exits 0).
var ErrHelp = errors.New("cli: help requested")

// ErrVersion is returned by Parse when --version was given (its text is printed on stdout; Run exits 0).
var ErrVersion = errors.New("cli: version requested")

// UsageError is a command line argparse would refuse; Parser is the one whose usage goes with it.
type UsageError struct {
	Parser  *Parser
	Message string
}

func (e *UsageError) Error() string { return e.Message }

type kind int

const (
	flagKind kind = iota
	stringKind
	intKind
	appendKind
	extendKind
	funcKind
	booleanOptionalKind
	versionKind
	optionalKind
)

// Option is an optional argument (one or more names starting with -).
type Option struct {
	names    []string
	help     string
	metavar  string
	kind     kind
	choices  []string
	required bool
	given    bool
	flag     *bool
	text     *string
	number   *int
	list     *[]string
	convert  func(string) (string, func(), error) // Func's: the converted value's text and what stores it
	version  string
	constant string
	hidden   bool
}

// Choices limits the option's values to these.
func (o *Option) Choices(values ...string) *Option { o.choices = values; return o }

// Required makes the option required.
func (o *Option) Required() *Option { o.required = true; return o }

// Metavar names the option's value in the usage and help (default: its first long name, upper case).
func (o *Option) Metavar(name string) *Option { o.metavar = name; return o }

// Given reports whether the command line set the option (a Python default of None, told from a given value).
func (o *Option) Given() bool { return o.given }

// Suppress hides the option from the usage and the help (argparse's help=SUPPRESS); it is parsed as any other.
func (o *Option) Suppress() *Option { o.hidden = true; return o }

// Nargs of a positional.
const (
	One       = ""    // exactly one
	Optional  = "?"   // zero or one
	Any       = "*"   // zero or more
	Some      = "+"   // one or more
	Remainder = "..." // argparse.REMAINDER: the rest of the command line from the first value on, options and "--" included

	commandNargs = "A..." // argparse's PARSER: the subcommand and everything after it
)

// Positional is a positional argument.
type Positional struct {
	name    string
	metavar string
	help    string
	nargs   string
	choices []string
	text    *string
	number  *int
	list    *[]string
	given   bool
}

// Choices limits the positional's values to these.
func (a *Positional) Choices(values ...string) *Positional { a.choices = values; return a }

// Metavar names the positional in the usage, help and messages (default: its name).
func (a *Positional) Metavar(name string) *Positional { a.metavar = name; return a }

// Given reports whether the command line gave the positional a value.
func (a *Positional) Given() bool { return a.given }

// Parser is one command's (or subcommand's) arguments.
type Parser struct {
	Prog           string
	Description    string
	Epilog         string // printed after the options in the help
	Usage          string // replaces the generated usage line (after "usage: ") when set
	RawDescription bool   // the description and epilog printed as they are (argparse's RawDescriptionHelpFormatter)
	CommandDest    string // the subcommands' name in messages (argparse's dest), default "command"
	CommandMetavar string // the subcommands' name in the usage and help (argparse's metavar), default "{a,b,...}"
	Stdout         io.Writer
	Stderr         io.Writer

	actions     []any // *Option and *Positional, in the order added (the help and the required list follow it)
	groups      [][]*Option
	commands    []*Parser
	commandHelp map[string]string
	unlisted    map[string]bool
	name        string
	parent      *Parser
	chosen      *Parser
	seen        map[*Option]bool
}

// New returns a parser for prog (the name in its usage and messages).
func New(prog, description string) *Parser {
	return &Parser{Prog: prog, Description: description, CommandDest: "command"}
}

func (p *Parser) option(o *Option) *Option {
	for _, name := range o.names {
		if !strings.HasPrefix(name, "-") || name == "-" || name == "--" {
			panic(fmt.Sprintf("cli: option name %q must start with -", name))
		}
	}
	p.actions = append(p.actions, o)
	return o
}

// Flag adds a store_true option.
func (p *Parser) Flag(target *bool, help string, names ...string) *Option {
	return p.option(&Option{names: names, help: help, kind: flagKind, flag: target})
}

// String adds an option taking one value (target keeps its value when the option is absent).
func (p *Parser) String(target *string, help string, names ...string) *Option {
	return p.option(&Option{names: names, help: help, kind: stringKind, text: target})
}

// Int adds an option taking one integer value.
func (p *Parser) Int(target *int, help string, names ...string) *Option {
	return p.option(&Option{names: names, help: help, kind: intKind, number: target})
}

// Append adds an option that may repeat, each value appended (action="append").
func (p *Parser) Append(target *[]string, help string, names ...string) *Option {
	return p.option(&Option{names: names, help: help, kind: appendKind, list: target})
}

// Extend adds an option taking one or more values, each occurrence's appended (nargs="+", action="extend"): it
// takes the arguments up to the next option or "--" ("expected at least one argument" without any), one with
// --name=value.
func (p *Parser) Extend(target *[]string, help string, names ...string) *Option {
	return p.option(&Option{names: names, help: help, kind: extendKind, list: target})
}

// Func adds to p an option taking one value that convert converts (argparse's type=): an error's text becomes the
// usage error "argument --x: <text>", as an ArgumentTypeError's does. As argparse, the choices are checked on the
// converted value (its fmt.Sprint) and target is set only once they and the exclusive groups accept it.
func Func[T any](p *Parser, target *T, convert func(string) (T, error), help string, names ...string) *Option {
	return p.option(&Option{names: names, help: help, kind: funcKind,
		convert: func(text string) (string, func(), error) {
			value, err := convert(text)
			if err != nil {
				return "", nil, err
			}
			return fmt.Sprint(value), func() { *target = value }, nil
		}})
}

// OptionalValue adds an option whose value may be left out (nargs="?" with const): --name VALUE or --name=VALUE
// stores the value, a bare --name stores constant (an argument after it that is an option, or "--", is not its
// value). Its usage and help show it as --name [VALUE].
func (p *Parser) OptionalValue(target *string, constant, help string, names ...string) *Option {
	return p.option(&Option{names: names, help: help, kind: optionalKind, text: target, constant: constant})
}

// BooleanOptional adds --name and --no-name (argparse.BooleanOptionalAction): target becomes true or false; Given
// tells either from neither (Python's default None).
func (p *Parser) BooleanOptional(target *bool, help, name string) *Option {
	if !strings.HasPrefix(name, "--") || strings.HasPrefix(name, "--no-") {
		panic(fmt.Sprintf("cli: invalid option name %q for BooleanOptional", name))
	}
	return p.option(&Option{names: []string{name, "--no-" + name[2:]}, help: help, kind: booleanOptionalKind,
		flag: target})
}

// Version adds --version: it prints text on stdout and exits 0 (action="version").
func (p *Parser) Version(text string) *Option {
	return p.option(&Option{names: []string{"--version"}, help: "show program's version number and exit",
		kind: versionKind, version: text})
}

// Exclusive makes the options a mutually exclusive group: giving two of them is a usage error, and the usage shows
// them as [--a A | --b B].
func (p *Parser) Exclusive(options ...*Option) {
	p.groups = append(p.groups, options)
}

// Arg adds a positional taking one value (nargs One or Optional).
func (p *Parser) Arg(target *string, name, nargs, help string) *Positional {
	if nargs != One && nargs != Optional {
		panic("cli: Arg takes One or Optional; Args takes Any, Some or Remainder")
	}
	a := &Positional{name: name, help: help, nargs: nargs, text: target}
	p.actions = append(p.actions, a)
	return a
}

// IntArg adds a positional taking one integer value (type=int): a value that is not one is the usage error
// "argument <name>: invalid int value: '<value>'", raised as argparse raises it, while the positional is consumed.
func (p *Parser) IntArg(target *int, name, help string) *Positional {
	a := &Positional{name: name, help: help, nargs: One, number: target}
	p.actions = append(p.actions, a)
	return a
}

// Args adds a positional taking several values (nargs Any, Some or Remainder).
func (p *Parser) Args(target *[]string, name, nargs, help string) *Positional {
	if nargs != Any && nargs != Some && nargs != Remainder {
		panic("cli: Args takes Any, Some or Remainder; Arg takes One or Optional")
	}
	a := &Positional{name: name, help: help, nargs: nargs, list: target}
	p.actions = append(p.actions, a)
	return a
}

// Command adds a required subcommand and returns its parser (prog "<prog> <name>", with the usage of the positionals
// added before it in between, as argparse's: "<prog> repo <name>").
func (p *Parser) Command(name, help string) *Parser {
	prog := strings.Join(append(append([]string{p.Prog}, p.positionalParts()...), name), " ")
	sub := New(prog, "")
	sub.name, sub.parent = name, p
	if p.commandHelp == nil {
		p.commandHelp = map[string]string{}
	}
	p.commandHelp[name] = help
	p.commands = append(p.commands, sub)
	return sub
}

// CommandWithoutHelp adds a required subcommand as add_parser(name) without help= does: it is one of the choices in
// the usage, but the help lists no line of its own for it.
func (p *Parser) CommandWithoutHelp(name string) *Parser {
	sub := p.Command(name, "")
	if p.unlisted == nil {
		p.unlisted = map[string]bool{}
	}
	p.unlisted[name] = true
	return sub
}

// ParseKnown is argparse's parse_known_args: Parse, the arguments it does not recognize returned instead of refused.
func (p *Parser) ParseKnown(args []string) ([]string, error) { return p.parse(args) }

// Chosen returns the subcommand the command line chose (nil before Parse or without subcommands).
func (p *Parser) Chosen() *Parser { return p.chosen }

// Name is a subcommand's name ("" for a top parser).
func (p *Parser) Name() string { return p.name }

// Run parses args and returns (0, true) to go on; otherwise the exit status, the help or the usage error printed.
func (p *Parser) Run(args []string) (int, bool) {
	err := p.Parse(args)
	if err == nil {
		return 0, true
	}
	var usage *UsageError
	switch {
	case errors.Is(err, ErrHelp), errors.Is(err, ErrVersion):
		return 0, false
	case errors.As(err, &usage):
		usage.Parser.PrintError(usage.Message)
		return ExitUsage, false
	}
	p.PrintError(err.Error())
	return ExitUsage, false
}

// PrintError prints the usage and "<prog>: error: <message>" on stderr, as argparse's error().
func (p *Parser) PrintError(message string) {
	fmt.Fprintf(p.stderr(), "%s%s: error: %s\n", p.FormatUsage(), p.Prog, message)
}

func (p *Parser) stdout() io.Writer {
	for parser := p; parser != nil; parser = parser.parent {
		if parser.Stdout != nil {
			return parser.Stdout
		}
	}
	return os.Stdout
}

func (p *Parser) stderr() io.Writer {
	for parser := p; parser != nil; parser = parser.parent {
		if parser.Stderr != nil {
			return parser.Stderr
		}
	}
	return os.Stderr
}

func usageError(p *Parser, format string, args ...any) error {
	return &UsageError{Parser: p, Message: fmt.Sprintf(format, args...)}
}

// negativeNumber is argparse's _negative_number_matcher (a prefix match).
var negativeNumber = regexp.MustCompile(`^-\.?\d`)

// isOptionString is argparse's _parse_optional: whether arg is read as an option string ('O') or a value ('A').
func (p *Parser) isOptionString(arg string) bool {
	if arg == "" || arg[0] != '-' {
		return false
	}
	if p.exact(arg) {
		return true
	}
	if len(arg) == 1 {
		return false
	}
	if name, _, found := strings.Cut(arg, "="); found && p.exact(name) {
		return true
	}
	if p.prefixed(arg) {
		return true
	}
	if negativeNumber.MatchString(arg) && !p.negativeNumberOptions() {
		return false
	}
	return !strings.Contains(arg, " ")
}

// optionStrings are every option string of the parser, -h and --help first.
func (p *Parser) optionStrings() []string {
	names := []string{"-h", "--help"}
	for _, o := range p.options() {
		names = append(names, o.names...)
	}
	return names
}

func (p *Parser) exact(arg string) bool { return slices.Contains(p.optionStrings(), arg) }

// prefixed is argparse's _get_option_tuples: an abbreviation of a long option (before any "="), or a short option
// with its value attached.
func (p *Parser) prefixed(arg string) bool {
	if strings.HasPrefix(arg, "--") {
		prefix, _, _ := strings.Cut(arg, "=")
		for _, name := range p.optionStrings() {
			if strings.HasPrefix(name, prefix) {
				return true
			}
		}
		return false
	}
	for _, name := range p.optionStrings() {
		if name == arg[:2] || strings.HasPrefix(name, arg) {
			return true
		}
	}
	return false
}

func (p *Parser) negativeNumberOptions() bool {
	for _, name := range p.optionStrings() {
		if negativeNumber.MatchString(name) {
			return true
		}
	}
	return false
}

// Parse fills the targets from args (without the program name); see the package comment for the rules.
func (p *Parser) Parse(args []string) error {
	extras, err := p.parse(args)
	if err != nil {
		return err
	}
	if len(extras) > 0 {
		return usageError(p, "unrecognized arguments: %s", strings.Join(extras, " "))
	}
	return nil
}

// parse is argparse's _parse_known_args: it returns the arguments it did not recognize (the top parser reports
// them).
func (p *Parser) parse(args []string) ([]string, error) {
	p.seen = map[*Option]bool{}
	pattern := make([]byte, len(args))
	for index, arg := range args {
		if arg == "--" {
			pattern[index] = '-'
			for rest := index + 1; rest < len(args); rest++ {
				pattern[rest] = 'A'
			}
			break
		}
		pattern[index] = 'A'
		if p.isOptionString(arg) {
			pattern[index] = 'O'
		}
	}
	state := &parseState{args: args, pattern: pattern, positionals: p.positionals()}
	maxOption := strings.LastIndexByte(string(pattern), 'O')
	start := 0
	for start <= maxOption {
		next := start
		for next <= maxOption && pattern[next] != 'O' {
			next++
		}
		if start != next {
			end, err := p.consumePositionals(state, start)
			if err != nil {
				return nil, err
			}
			if end > start {
				start = end
				continue
			}
			start = end
		}
		if pattern[start] != 'O' {
			state.extras = append(state.extras, args[start:next]...)
			start = next
		}
		end, err := p.consumeOption(state, start)
		if err != nil {
			return nil, err
		}
		start = end
	}
	stop, err := p.consumePositionals(state, start)
	if err != nil {
		return nil, err
	}
	state.extras = append(state.extras, args[stop:]...)
	if missing := p.missing(); len(missing) > 0 {
		return nil, usageError(p, "the following arguments are required: %s", strings.Join(missing, ", "))
	}
	return append(state.extras, state.unrecognized...), nil
}

type parseState struct {
	args         []string
	pattern      []byte
	positionals  []*Positional // those not consumed yet
	extras       []string
	unrecognized []string // a subcommand's (after the parser's own extras, as argparse adds them)
}

// positionals are the parser's positionals in order, then its subcommands' slot.
func (p *Parser) positionals() []*Positional {
	var found []*Positional
	for _, action := range p.actions {
		if a, ok := action.(*Positional); ok {
			found = append(found, a)
		}
	}
	if len(p.commands) > 0 {
		found = append(found, &Positional{name: p.CommandDest, nargs: commandNargs})
	}
	return found
}

func nargsPattern(nargs string) string {
	switch nargs {
	case Optional:
		return "(-*A?-*)"
	case Any:
		return "(-*[A-]*)"
	case Some:
		return "(-*A[A-]*)"
	case commandNargs:
		return "(-*A[-AO]*)"
	case Remainder:
		return "([-AO]*)"
	}
	return "(-*A-*)"
}

// matchPartial is argparse's _match_arguments_partial: how many arguments each of the longest run of positionals
// that matches takes; zero counts at the end are dropped when an option follows.
func matchPartial(positionals []*Positional, pattern string) []int {
	for count := len(positionals); count > 0; count-- {
		var expression strings.Builder
		expression.WriteString("^")
		for _, a := range positionals[:count] {
			expression.WriteString(nargsPattern(a.nargs))
		}
		match := regexp.MustCompile(expression.String()).FindStringSubmatchIndex(pattern)
		if match == nil {
			continue
		}
		result := make([]int, count)
		for index := range count {
			result[index] = match[2*index+3] - match[2*index+2]
		}
		if end := match[1]; end < len(pattern) && pattern[end] == 'O' {
			for len(result) > 0 && result[len(result)-1] == 0 {
				result = result[:len(result)-1]
			}
		}
		return result
	}
	return nil
}

// consumePositionals is argparse's consume_positionals: it fills positionals from args[start:] and returns where
// they stopped.
func (p *Parser) consumePositionals(state *parseState, start int) (int, error) {
	counts := matchPartial(state.positionals, string(state.pattern[start:]))
	for index, count := range counts {
		a := state.positionals[index]
		values := slices.Clone(state.args[start : start+count])
		if a.nargs == commandNargs {
			if state.pattern[start] == '-' {
				values = values[1:]
			}
		} else if a.nargs != Remainder && strings.IndexByte(string(state.pattern[start:start+count]), '-') >= 0 {
			if at := slices.Index(values, "--"); at >= 0 {
				values = slices.Delete(values, at, at+1)
			}
		}
		start += count
		if a.nargs == commandNargs {
			more, err := p.runCommand(values[0], values[1:])
			if err != nil {
				return start, err
			}
			state.unrecognized = append(state.unrecognized, more...)
			continue
		}
		if err := a.store(values, p); err != nil {
			return start, err
		}
	}
	state.positionals = state.positionals[len(counts):]
	return start, nil
}

func (p *Parser) runCommand(name string, rest []string) ([]string, error) {
	for _, sub := range p.commands {
		if sub.name == name {
			p.chosen = sub
			return sub.parse(rest)
		}
	}
	names := make([]string, len(p.commands))
	for index, sub := range p.commands {
		names[index] = "'" + sub.name + "'"
	}
	return nil, usageError(p, "argument %s: invalid choice: '%s' (choose from %s)", p.commandsDest(), name,
		strings.Join(names, ", "))
}

// commandsDest is the subcommands' name in messages: argparse's metavar, else its dest.
func (p *Parser) commandsDest() string {
	if p.CommandMetavar != "" {
		return p.CommandMetavar
	}
	return p.CommandDest
}

func (p *Parser) options() []*Option {
	var found []*Option
	for _, action := range p.actions {
		if o, ok := action.(*Option); ok {
			found = append(found, o)
		}
	}
	return found
}

// resolveLong finds a long option by its name or a unique prefix of one (ErrHelp: --help or a prefix of it) and the
// name it matched; arg is the whole argument (with any "=value"), as argparse names it in the ambiguity message.
func (p *Parser) resolveLong(name, arg string) (*Option, string, error) {
	var matches []string
	var found []*Option
	if name == "--help" {
		return nil, "", ErrHelp
	}
	if strings.HasPrefix("--help", name) { // "--" too (--=foo): every long option matches it, as in argparse
		matches, found = append(matches, "--help"), append(found, nil)
	}
	for _, o := range p.options() {
		for _, candidate := range o.names {
			if candidate == name {
				return o, candidate, nil
			}
			if strings.HasPrefix(candidate, "--") && strings.HasPrefix(candidate, name) {
				matches = append(matches, candidate)
				found = append(found, o)
			}
		}
	}
	switch {
	case len(matches) == 0:
		return nil, "", nil
	case len(matches) > 1:
		return nil, "", usageError(p, "ambiguous option: %s could match %s", arg, strings.Join(matches, ", "))
	case found[0] == nil:
		return nil, "", ErrHelp
	}
	return found[0], matches[0], nil
}

func (p *Parser) findShort(name string) *Option {
	for _, o := range p.options() {
		if slices.Contains(o.names, name) {
			return o
		}
	}
	return nil
}

// value returns the argument after index that an option takes as its value (argparse's 'A' for an option's one
// argument: a "--" there is no value, so "-f -- x" lacks one) and the index of the last argument used; ok is false
// when there is none.
func (state *parseState) value(index int) (string, int, bool) {
	next := index + 1
	if next < len(state.pattern) && state.pattern[next] == 'A' {
		return state.args[next], next, true
	}
	return "", index, false
}

// consumeOption handles args[index] (an option string) and returns the index after the arguments it used.
func (p *Parser) consumeOption(state *parseState, index int) (int, error) {
	arg := state.args[index]
	if arg == "-h" {
		p.PrintHelp()
		return index, ErrHelp
	}
	if strings.HasPrefix(arg, "--") {
		name, value, hasValue := strings.Cut(arg, "=")
		o, matched, err := p.resolveLong(name, arg)
		if errors.Is(err, ErrHelp) && hasValue {
			return index, usageError(p, "argument -h/--help: ignored explicit argument '%s'", value)
		}
		if errors.Is(err, ErrHelp) {
			p.PrintHelp()
			return index, ErrHelp
		}
		if err != nil {
			return index, err
		}
		if o == nil {
			state.extras = append(state.extras, arg)
			return index + 1, nil
		}
		if !o.takesValue() {
			if hasValue {
				return index, usageError(p, "argument %s: ignored explicit argument '%s'", o.invocation(), value)
			}
			return index + 1, p.take(o, matched, "")
		}
		if o.kind == extendKind && !hasValue {
			return p.takeSeveral(state, o, matched, index)
		}
		last := index
		if !hasValue && o.kind == optionalKind {
			value = o.constant
			if next := index + 1; next < len(state.pattern) && state.pattern[next] == 'A' {
				value, last = state.args[next], next
			}
		} else if !hasValue {
			var ok bool
			if value, last, ok = state.value(index); !ok {
				return index, usageError(p, "argument %s: expected one argument", o.invocation())
			}
		}
		return last + 1, p.take(o, matched, value)
	}
	// A short option, or a cluster of short flags ending, perhaps, in one that takes the rest as its value.
	cluster := arg[1:]
	for position := 0; position < len(cluster); position++ {
		if cluster[position] == 'h' { // -h in a cluster (-yh, -hfoo): the help, as argparse's help action
			p.PrintHelp()
			return index, ErrHelp
		}
		name := "-" + cluster[position:position+1]
		o := p.findShort(name)
		if o == nil {
			if position == 0 {
				state.extras = append(state.extras, arg)
				return index + 1, nil
			}
			return index, usageError(p, "argument %s: ignored explicit argument '%s'",
				p.findShort("-"+cluster[position-1:position]).invocation(), cluster[position:])
		}
		if !o.takesValue() {
			if err := p.take(o, name, ""); err != nil {
				return index, err
			}
			continue
		}
		value := cluster[position+1:]
		if o.kind == extendKind && value == "" {
			return p.takeSeveral(state, o, name, index)
		}
		last := index
		if value == "" && o.kind == optionalKind {
			value = o.constant
			if next := index + 1; next < len(state.pattern) && state.pattern[next] == 'A' {
				value, last = state.args[next], next
			}
		} else if value == "" {
			var ok bool
			if value, last, ok = state.value(index); !ok {
				return index, usageError(p, "argument %s: expected one argument", o.invocation())
			}
		}
		return last + 1, p.take(o, name, value)
	}
	return index + 1, nil
}

// takeSeveral stores the values of an Extend option given without an attached value: the arguments after index up
// to the next option or "--".
func (p *Parser) takeSeveral(state *parseState, o *Option, name string, index int) (int, error) {
	next := index + 1
	for next < len(state.pattern) && state.pattern[next] == 'A' {
		next++
	}
	if next == index+1 {
		return index, usageError(p, "argument %s: expected at least one argument", o.invocation())
	}
	for _, value := range state.args[index+1 : next] {
		if err := p.take(o, name, value); err != nil {
			return index, err
		}
	}
	return next, nil
}

// take stores an option's value (name: the option string given) as argparse's take_action: the value is converted
// and its choices checked first, then one of a mutually exclusive group whose other member was given is refused;
// nothing is stored or marked given when one of them fails.
func (p *Parser) take(o *Option, name, value string) error {
	store, err := o.prepare(name, value, p)
	if err != nil {
		return err
	}
	for _, group := range p.groups {
		if !slices.Contains(group, o) {
			continue
		}
		for _, other := range group {
			if other != o && p.seen[other] {
				return usageError(p, "argument %s: not allowed with argument %s", o.invocation(), other.invocation())
			}
		}
	}
	if err := store(); err != nil {
		return err
	}
	o.given = true
	p.seen[o] = true
	return nil
}

// prepare converts value (name: the option string given) and checks its choices, returning what stores it. As
// argparse, an int or a Func value is converted before its choices are checked (they hold the converted value: "01"
// is choice "1").
func (o *Option) prepare(name, value string, p *Parser) (func() error, error) {
	choice := value
	var store func()
	switch o.kind {
	case flagKind:
		store = func() { *o.flag = true }
	case booleanOptionalKind:
		store = func() { *o.flag = !strings.HasPrefix(name, "--no-") }
	case versionKind:
		return func() error {
			fmt.Fprint(p.stdout(), strings.Join(wrap(o.version, Columns()-2), "\n")+"\n")
			return ErrVersion
		}, nil
	case stringKind, optionalKind:
		store = func() { *o.text = value }
	case intKind:
		number, ok := parseInt(value)
		if !ok {
			return nil, usageError(p, "argument %s: invalid int value: '%s'", o.invocation(), value)
		}
		choice = strconv.Itoa(number)
		store = func() { *o.number = number }
	case appendKind, extendKind:
		store = func() { *o.list = append(*o.list, value) }
	case funcKind:
		text, keep, err := o.convert(value)
		if err != nil {
			return nil, usageError(p, "argument %s: %s", o.invocation(), err.Error())
		}
		choice, store = text, keep
	}
	if len(o.choices) > 0 && o.kind != flagKind && !slices.Contains(o.choices, choice) {
		return nil, usageError(p, "argument %s: invalid choice: '%s' (choose from %s)", o.invocation(), choice,
			quoted(o.choices))
	}
	return func() error { store(); return nil }, nil
}

func quoted(values []string) string {
	items := make([]string, len(values))
	for index, value := range values {
		items[index] = "'" + value + "'"
	}
	return strings.Join(items, ", ")
}

// invocation is the option's names as argparse's messages give them (--repo/-r).
func (o *Option) invocation() string { return strings.Join(o.names, "/") }

// parseInt is int() of an argument, as the conversions here read it (surrounding whitespace allowed).
func parseInt(value string) (int, bool) {
	number, err := strconv.Atoi(strings.TrimSpace(value))
	return number, err == nil
}

func (a *Positional) store(values []string, p *Parser) error {
	if len(values) == 0 { // "?" or "*" with nothing: the default stays
		return nil
	}
	if a.number != nil {
		number, ok := parseInt(values[0])
		if !ok {
			return usageError(p, "argument %s: invalid int value: '%s'", a.errorName(), values[0])
		}
		if choice := strconv.Itoa(number); len(a.choices) > 0 && !slices.Contains(a.choices, choice) {
			return usageError(p, "argument %s: invalid choice: '%s' (choose from %s)", a.errorName(), choice,
				quoted(a.choices))
		}
		a.given = true
		*a.number = number
		return nil
	}
	for _, value := range values {
		if len(a.choices) > 0 && !slices.Contains(a.choices, value) {
			return usageError(p, "argument %s: invalid choice: '%s' (choose from %s)", a.errorName(), value,
				quoted(a.choices))
		}
	}
	a.given = true
	if a.text != nil {
		*a.text = values[0]
	} else {
		*a.list = append((*a.list)[:0], values...)
	}
	return nil
}

// missing lists the required actions the command line did not give, in the order added, then the subcommand.
func (p *Parser) missing() []string {
	var names []string
	for _, action := range p.actions {
		switch a := action.(type) {
		case *Option:
			if a.required && !a.given {
				names = append(names, a.invocation())
			}
		case *Positional:
			if (a.nargs == One || a.nargs == Some) && !a.given {
				names = append(names, a.errorName())
			}
		}
	}
	if len(p.commands) > 0 && p.chosen == nil {
		names = append(names, p.commandsDest())
	}
	return names
}
