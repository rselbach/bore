package cli

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

type testCommand struct {
	args []string
	code int
}

func (c *testCommand) Run(args []string) int {
	c.args = append([]string(nil), args...)
	return c.code
}

func (c *testCommand) Synopsis() string { return "test command" }
func (c *testCommand) Help() string     { return "help" }

func TestRunDispatchesLongestCommandPrefix(t *testing.T) {
	cmd := &testCommand{code: 7}
	c := NewCLI("bore", "test")
	c.Args = []string{"server", "serve", "-config", "bore.toml"}
	c.Commands = map[string]CommandFactory{
		"server": func() (Command, error) {
			t.Fatal("matched shorter command")
			return nil, nil
		},
		"server serve": func() (Command, error) {
			return cmd, nil
		},
	}

	code, err := c.Run()
	if err != nil {
		t.Fatalf("Run returned error: %v", err)
	}
	if code != 7 {
		t.Fatalf("code = %d, want 7", code)
	}
	if got, want := strings.Join(cmd.args, " "), "-config bore.toml"; got != want {
		t.Fatalf("args = %q, want %q", got, want)
	}
}

func TestRunReportsUnknownCommand(t *testing.T) {
	c := NewCLI("bore", "test")
	c.Args = []string{"nope"}

	code, err := c.Run()
	if code != 1 {
		t.Fatalf("code = %d, want 1", code)
	}
	if err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("error = %v, want unknown command", err)
	}
}

func TestRunReportsFactoryError(t *testing.T) {
	wantErr := errors.New("boom")
	c := NewCLI("bore", "test")
	c.Args = []string{"connect"}
	c.Commands = map[string]CommandFactory{
		"connect": func() (Command, error) {
			return nil, wantErr
		},
	}

	code, err := c.Run()
	if code != 1 {
		t.Fatalf("code = %d, want 1", code)
	}
	if !errors.Is(err, wantErr) {
		t.Fatalf("error = %v, want %v", err, wantErr)
	}
}

func TestRunWritesVersionToConfiguredWriter(t *testing.T) {
	var stdout bytes.Buffer
	c := NewCLI("bore", "v1.2.3")
	c.Args = []string{"version"}
	c.Writer = &stdout

	code, err := c.Run()
	if err != nil {
		t.Fatalf("Run returned error: %v", err)
	}
	if code != 0 {
		t.Fatalf("code = %d, want 0", code)
	}
	if got, want := stdout.String(), "v1.2.3\n"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
}

func TestBasicUiWritesToConfiguredWriters(t *testing.T) {
	var stdout, stderr bytes.Buffer
	ui := &BasicUi{
		Writer:      &stdout,
		ErrorWriter: &stderr,
	}

	ui.Output("hello")
	ui.Error("bad")

	if got, want := stdout.String(), "hello\n"; got != want {
		t.Fatalf("stdout = %q, want %q", got, want)
	}
	if got, want := stderr.String(), "bad\n"; got != want {
		t.Fatalf("stderr = %q, want %q", got, want)
	}
}
