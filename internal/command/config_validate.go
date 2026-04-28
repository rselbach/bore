package command

import (
	"flag"
	"strings"

	"github.com/rselbach/bore/internal/cli"
	"github.com/rselbach/bore/internal/config"
)

type configValidateCommand struct {
	ui cli.Ui
}

func (c *configValidateCommand) Run(args []string) int {
	var configPath string
	fs := flag.NewFlagSet("config validate", flag.ContinueOnError)
	fs.SetOutput(commandErrorWriter{ui: c.ui})
	fs.StringVar(&configPath, "config", config.DefaultPath, "Path to the Bore config file.")

	if err := fs.Parse(args); err != nil {
		return 1
	}

	cfg, err := config.LoadFile(configPath)
	if err != nil {
		c.ui.Error(err.Error())
		return 1
	}

	c.ui.Output("Config is valid: " + cfg.Path)
	return 0
}

func (c *configValidateCommand) Synopsis() string {
	return "Validate the Bore configuration file"
}

func (c *configValidateCommand) Help() string {
	return strings.TrimSpace(`
Usage: bore config validate [options]

  Loads and validates a Bore TOML configuration file without starting the
  server.

Options:

  -config string
      Path to the Bore config file. Defaults to bore.toml.
`)
}
