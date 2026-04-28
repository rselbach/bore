package cli

import (
	"fmt"
	"io"
	"sort"
	"strings"
)

// Ui is the output surface commands use for user-facing messages.
type Ui interface {
	Output(string)
	Error(string)
}

// BasicUi writes normal output and error output to separate writers.
type BasicUi struct {
	Writer      io.Writer
	ErrorWriter io.Writer
}

func (u *BasicUi) Output(msg string) {
	_, _ = fmt.Fprintln(writerOrDiscard(u.Writer), msg)
}

func (u *BasicUi) Error(msg string) {
	_, _ = fmt.Fprintln(writerOrDiscard(u.ErrorWriter), msg)
}

func writerOrDiscard(w io.Writer) io.Writer {
	if w == nil {
		return io.Discard
	}
	return w
}

// Command is the subset of command behavior Bore needs.
type Command interface {
	Run(args []string) int
	Synopsis() string
	Help() string
}

// CommandFactory creates a command for a matched command name.
type CommandFactory func() (Command, error)

// CLI dispatches args to registered commands.
type CLI struct {
	Name     string
	Version  string
	Args     []string
	Writer   io.Writer
	Commands map[string]CommandFactory
}

// NewCLI creates a CLI dispatcher.
func NewCLI(name, version string) *CLI {
	return &CLI{
		Name:     name,
		Version:  version,
		Commands: make(map[string]CommandFactory),
	}
}

// Run finds the longest command-name prefix in Args and runs that command with
// the remaining args.
func (c *CLI) Run() (int, error) {
	if len(c.Args) == 0 {
		return 1, fmt.Errorf("missing command")
	}

	if c.Args[0] == "-version" || c.Args[0] == "--version" || c.Args[0] == "version" {
		_, _ = fmt.Fprintln(writerOrDiscard(c.Writer), c.Version)
		return 0, nil
	}

	name, rest, factory, ok := c.lookup(c.Args)
	if !ok {
		return 1, fmt.Errorf("unknown command %q", strings.Join(c.Args, " "))
	}

	cmd, err := factory()
	if err != nil {
		return 1, fmt.Errorf("create command %q: %w", name, err)
	}
	return cmd.Run(rest), nil
}

func (c *CLI) lookup(args []string) (string, []string, CommandFactory, bool) {
	for n := len(args); n > 0; n-- {
		name := strings.Join(args[:n], " ")
		factory, ok := c.Commands[name]
		if ok {
			return name, args[n:], factory, true
		}
	}
	return "", nil, nil, false
}

// CommandNames returns registered command names in stable order.
func (c *CLI) CommandNames() []string {
	names := make([]string, 0, len(c.Commands))
	for name := range c.Commands {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}
