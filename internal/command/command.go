package command

import (
	"fmt"
	"io"

	hcli "github.com/hashicorp/cli"
)

func Run(args []string, version string, stdout, stderr io.Writer) int {
	ui := &hcli.BasicUi{
		Writer:      stdout,
		ErrorWriter: stderr,
	}

	c := hcli.NewCLI("bore", version)
	c.Args = args
	c.Commands = map[string]hcli.CommandFactory{
		"config validate": func() (hcli.Command, error) {
			return &configValidateCommand{ui: ui}, nil
		},
		"connect": func() (hcli.Command, error) {
			return &clientConnectCommand{ui: ui, stderr: stderr}, nil
		},
		"server serve": func() (hcli.Command, error) {
			return &serverServeCommand{ui: ui, stderr: stderr}, nil
		},
		"token generate": func() (hcli.Command, error) {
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
