package command

import (
	"flag"
	"strings"

	"github.com/rselbach/bore/internal/auth"
	"github.com/rselbach/bore/internal/cli"
)

type tokenGenerateCommand struct {
	ui cli.Ui
}

func (c *tokenGenerateCommand) Run(args []string) int {
	fs := flag.NewFlagSet("token generate", flag.ContinueOnError)
	fs.SetOutput(commandErrorWriter{ui: c.ui})

	if err := fs.Parse(args); err != nil {
		return 1
	}

	token, err := auth.GenerateToken()
	if err != nil {
		c.ui.Error(err.Error())
		return 1
	}

	c.ui.Output("Token:")
	c.ui.Output(token)
	c.ui.Output("")
	c.ui.Output("Config:")
	c.ui.Output(`token_hash = "` + auth.HashToken(token) + `"`)
	return 0
}

func (c *tokenGenerateCommand) Synopsis() string {
	return "Generate a Bore client token and config hash"
}

func (c *tokenGenerateCommand) Help() string {
	return strings.TrimSpace(`
Usage: bore token generate

  Generates a new client bearer token and prints the matching token_hash value
  for bore.toml. The plaintext token is shown once and should be stored on the
  development machine.
`)
}
