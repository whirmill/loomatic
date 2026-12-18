// Package cli parses a command line the way Python's argparse does, so a Go port keeps the commands, flags, exit
// codes and messages of the Python CLI it replaces.
//
// Options may come before, between or after the positionals; "--" ends the options. A long option takes its value as
// --name=value or --name value and may be abbreviated to a unique prefix; a short one as -xvalue or -x value, and
// short flags cluster (-yq). A value-taking option followed by another option (or nothing) is an error, a negative
// number is a value. -h and --help (a -h inside a cluster too: -yh) print the help on stdout and exit 0. A usage
// error prints the usage and "<prog>: error: <message>" on stderr and exits 2 (ExitUsage), with argparse's messages:
// the arguments that are required, "unrecognized arguments: ...", "argument --x: expected one argument", "invalid
// choice: ...", "invalid int value: ...", "ambiguous option: ...". A subcommand (Command) receives every argument after its name;
// arguments it does not recognize are reported by the top parser, as argparse's subparsers do; the positionals before
// it are filled first and the top parser's required arguments are checked after it (its -h wins).
//
// The usage and help are laid out as argparse lays them out (Python 3.14): the usage wrapped at the terminal width
// less 2 (COLUMNS, else the terminal of stdout, else 80), the help column at most 24, help text wrapped. Not
// supported: argparse's %(default)s expansion, mutually exclusive groups, argument groups, prefix_chars other than
// "-", its colored output, and an Optional or Any positional before a subcommand (argparse's greedy matching gives it
// a value only when one is left for the subcommand; here the subcommand takes the first slot after the required
// ones). A port whose usage differs sets Usage.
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
	funcKind
	booleanOptionalKind
	versionKind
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
	convert  func(string) error
	version  string
}

// Choices limits the option's values to these.
func (o *Option) Choices(values ...string) *Option { o.choices = values; return o }

// Required makes the option required.
func (o *Option) Required() *Option { o.required = true; return o }

// Metavar names the option's value in the usage and help (default: its first long name, upper case).
func (o *Option) Metavar(name string) *Option { o.metavar = name; return o }

// Given reports whether the command line set the option (a Python default of None, told from a given value).
func (o *Option) Given() bool { return o.given }

// Nargs of a positional.
const (
	One      = ""  // exactly one
	Optional = "?" // zero or one
	Any      = "*" // zero or more
	Some     = "+" // one or more
)

// Positional is a positional argument.
type Positional struct {
	name    string
	metavar string
	help    string
	nargs   string
	choices []string
	text    *string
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
	CommandDest    string // the subcommands' name in messages (argparse's dest), default "command"
	CommandMetavar string // the subcommands' name in the usage, help and messages (argparse's metavar)
	Stdout         io.Writer
	Stderr         io.Writer

	actions     []any // *Option and *Positional, in the order added (the help and the required list follow it)
	groups      [][]*Option
	seen        map[*Option]bool
	commands    []*Parser
	commandHelp map[string]string
	name        string
	parent      *Parser
	chosen      *Parser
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

// Func adds an option taking one value that convert checks and stores (argparse's type=): an error's text becomes
// the usage error "argument --x: <text>", as an ArgumentTypeError's does.
func (p *Parser) Func(convert func(string) error, help string, names ...string) *Option {
	return p.option(&Option{names: names, help: help, kind: funcKind, convert: convert})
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
		panic("cli: Arg takes One or Optional; Args takes Any or Some")
	}
	a := &Positional{name: name, help: help, nargs: nargs, text: target}
	p.actions = append(p.actions, a)
	return a
}

// Args adds a positional taking several values (nargs Any or Some).
func (p *Parser) Args(target *[]string, name, nargs, help string) *Positional {
	if nargs != Any && nargs != Some {
		panic("cli: Args takes Any or Some; Arg takes One or Optional")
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

var negativeNumber = regexp.MustCompile(`^-\d+$|^-\d*\.\d+$`)

// looksLikeOption: an argument argparse reads as an option string (a negative number is a value).
func looksLikeOption(arg string) bool {
	return strings.HasPrefix(arg, "-") && arg != "-" && !negativeNumber.MatchString(arg)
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

// parse returns the arguments it did not recognize (the top parser reports them).
func (p *Parser) parse(args []string) ([]string, error) {
	p.seen = map[*Option]bool{}
	var positionals, extras []string
	endOfOptions := false
	for index := 0; index < len(args); index++ {
		arg := args[index]
		if endOfOptions || !looksLikeOption(arg) {
			// The subcommand's slot, after "--" too (argparse's subparsers take the next positional either way).
			if len(p.commands) > 0 && p.commandSlot(positionals) {
				return p.runCommand(arg, positionals, args[index+1:], extras)
			}
			positionals = append(positionals, arg)
			continue
		}
		if arg == "--" {
			endOfOptions = true
			continue
		}
		if arg == "-h" || arg == "--help" {
			p.PrintHelp()
			return nil, ErrHelp
		}
		next, err := p.consumeOption(args, index, &extras)
		if errors.Is(err, ErrHelp) {
			p.PrintHelp()
			return nil, ErrHelp
		}
		if err != nil {
			return nil, err
		}
		index = next
	}
	if err := p.assign(positionals, &extras); err != nil {
		return nil, err
	}
	if missing := p.missing(); len(missing) > 0 {
		return nil, usageError(p, "the following arguments are required: %s", strings.Join(missing, ", "))
	}
	return extras, nil
}

// commandSlot reports whether the next positional is the subcommand: the positionals before it are filled.
func (p *Parser) commandSlot(positionals []string) bool {
	needed := 0
	for _, action := range p.actions {
		if a, ok := action.(*Positional); ok && (a.nargs == One || a.nargs == Some) {
			needed++
		}
	}
	return len(positionals) >= needed
}

// runCommand gives the positionals before the subcommand their values, then parses the subcommand's arguments, and
// only then reports what the top parser is missing, as argparse does (`tool start -h` prints start's help even when
// the top parser has a required option).
func (p *Parser) runCommand(name string, positionals, rest, extras []string) ([]string, error) {
	for _, sub := range p.commands {
		if sub.name == name {
			p.chosen = sub
			if err := p.assign(positionals, &extras); err != nil {
				return nil, err
			}
			more, err := sub.parse(rest)
			if err != nil {
				return nil, err
			}
			if missing := p.missing(); len(missing) > 0 {
				return nil, usageError(p, "the following arguments are required: %s", strings.Join(missing, ", "))
			}
			return append(extras, more...), nil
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
// name it matched.
func (p *Parser) resolveLong(name string) (*Option, string, error) {
	var matches []string
	var found []*Option
	if strings.HasPrefix("--help", name) && len(name) > 2 {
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
		return nil, "", usageError(p, "ambiguous option: %s could match %s", name, strings.Join(matches, ", "))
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

// consumeOption handles args[index] (an option string) and returns the index of the last argument it used.
func (p *Parser) consumeOption(args []string, index int, extras *[]string) (int, error) {
	arg := args[index]
	if strings.HasPrefix(arg, "--") {
		name, value, hasValue := strings.Cut(arg, "=")
		o, matched, err := p.resolveLong(name)
		if errors.Is(err, ErrHelp) && hasValue {
			return index, usageError(p, "argument -h/--help: ignored explicit argument '%s'", value)
		}
		if err != nil {
			return index, err
		}
		if o == nil {
			*extras = append(*extras, arg)
			return index, nil
		}
		if !o.takesValue() {
			if hasValue {
				return index, usageError(p, "argument %s: ignored explicit argument '%s'", o.invocation(), value)
			}
			return index, p.take(o, matched, "")
		}
		if !hasValue {
			if index+1 >= len(args) || looksLikeOption(args[index+1]) {
				return index, usageError(p, "argument %s: expected one argument", o.invocation())
			}
			index++
			value = args[index]
		}
		return index, p.take(o, matched, value)
	}
	// A short option, or a cluster of short flags ending, perhaps, in one that takes the rest as its value.
	cluster := arg[1:]
	for position := 0; position < len(cluster); position++ {
		if cluster[position] == 'h' { // -h in a cluster (-yh, -hfoo): the help, as argparse's help action
			return index, ErrHelp
		}
		name := "-" + cluster[position:position+1]
		o := p.findShort(name)
		if o == nil {
			if position == 0 {
				*extras = append(*extras, arg)
				return index, nil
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
		if value == "" {
			if index+1 >= len(args) || looksLikeOption(args[index+1]) {
				return index, usageError(p, "argument %s: expected one argument", o.invocation())
			}
			index++
			value = args[index]
		}
		return index, p.take(o, name, value)
	}
	return index, nil
}

// take stores an option's value (name: the option string given), refusing one of a mutually exclusive group whose
// other member was given, as argparse's take_action.
func (p *Parser) take(o *Option, name, value string) error {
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
	if err := o.set(name, value, p); err != nil {
		return err
	}
	p.seen[o] = true
	return nil
}

// set stores value (name: the option string given); as argparse, an int is converted before its choices are checked
// (they hold the converted value: "01" is choice "1"), and nothing is stored or marked given when either fails.
func (o *Option) set(name, value string, p *Parser) error {
	number, choice := 0, value
	if o.kind == intKind {
		var err error
		if number, err = strconv.Atoi(strings.TrimSpace(value)); err != nil {
			return usageError(p, "argument %s: invalid int value: '%s'", o.invocation(), value)
		}
		choice = strconv.Itoa(number)
	}
	if len(o.choices) > 0 && o.kind != flagKind && !slices.Contains(o.choices, choice) {
		return usageError(p, "argument %s: invalid choice: '%s' (choose from %s)", o.invocation(), choice,
			quoted(o.choices))
	}
	o.given = true
	switch o.kind {
	case flagKind:
		*o.flag = true
	case booleanOptionalKind:
		*o.flag = !strings.HasPrefix(name, "--no-")
	case versionKind:
		fmt.Fprint(p.stdout(), strings.Join(wrap(o.version, Columns()-2), "\n")+"\n")
		return ErrVersion
	case stringKind:
		*o.text = value
	case intKind:
		*o.number = number
	case appendKind:
		*o.list = append(*o.list, value)
	case funcKind:
		if err := o.convert(value); err != nil {
			return usageError(p, "argument %s: %s", o.invocation(), err.Error())
		}
	}
	return nil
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

// assign gives the positionals their values, in order; what is left over joins extras.
func (p *Parser) assign(values []string, extras *[]string) error {
	var positionals []*Positional
	for _, action := range p.actions {
		if a, ok := action.(*Positional); ok {
			positionals = append(positionals, a)
		}
	}
	minimum := func(from int) int {
		count := 0
		for _, a := range positionals[from:] {
			if a.nargs == One || a.nargs == Some {
				count++
			}
		}
		return count
	}
	rest := values
	for index, a := range positionals {
		after := minimum(index + 1)
		available := len(rest) - after
		switch a.nargs {
		case One:
			if available < 1 {
				continue
			}
			if err := a.store(rest[:1], p); err != nil {
				return err
			}
			rest = rest[1:]
		case Optional:
			if available >= 1 {
				if err := a.store(rest[:1], p); err != nil {
					return err
				}
				rest = rest[1:]
			}
		case Any, Some:
			take := max(available, 0)
			if a.nargs == Some && take < 1 {
				continue
			}
			if err := a.store(rest[:take], p); err != nil {
				return err
			}
			rest = rest[take:]
		}
	}
	*extras = append(*extras, rest...)
	return nil
}

func (a *Positional) store(values []string, p *Parser) error {
	for _, value := range values {
		if len(a.choices) > 0 && !slices.Contains(a.choices, value) {
			return usageError(p, "argument %s: invalid choice: '%s' (choose from %s)", a.valueName(), value,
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
				names = append(names, a.valueName())
			}
		}
	}
	if len(p.commands) > 0 && p.chosen == nil {
		names = append(names, p.commandsDest())
	}
	return names
}
