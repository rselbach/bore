package command

import (
	"fmt"
	"io"

	"github.com/rselbach/bore/internal/cli"
)

func Run(args []string, version string, stdout, stderr io.Writer) int {
	ui := &cli.BasicUi{
		Writer:      stdout,
		ErrorWriter: stderr,
	}

	c := cli.NewCLI("bore", version)
	c.Args = args
	c.Writer = stdout
	c.Commands = map[string]cli.CommandFactory{
		"config validate": func() (cli.Command, error) {
			return &configValidateCommand{ui: ui}, nil
		},
		"connect": func() (cli.Command, error) {
			return &clientConnectCommand{ui: ui, stderr: stderr}, nil
		},
		"server serve": func() (cli.Command, error) {
			return &serverServeCommand{ui: ui, stderr: stderr}, nil
		},
		"token generate": func() (cli.Command, error) {
			return &tokenGenerateCommand{ui: ui}, nil
		},
	}

	exitCode, err := c.Run()
	if err != nil {
		ui.Error(fmt.Sprintf("Error: %s", err))
		return 1
	}
	return exitCode
}
