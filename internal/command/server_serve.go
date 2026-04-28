package command

import (
	"context"
	"flag"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/rselbach/bore/internal/cli"
	"github.com/rselbach/bore/internal/config"
	"github.com/rselbach/bore/internal/server"
)

type serverServeCommand struct {
	ui     cli.Ui
	stderr io.Writer
}

func (c *serverServeCommand) Run(args []string) int {
	var configPath string
	fs := flag.NewFlagSet("server serve", flag.ContinueOnError)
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

	logger := newLogger(c.stderr)
	srv, err := server.New(cfg, logger)
	if err != nil {
		c.ui.Error(err.Error())
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	c.ui.Output("Starting Bore server on " + cfg.Server.Listen)
	if err := srv.ListenAndServe(ctx); err != nil {
		c.ui.Error(err.Error())
		return 1
	}

	return 0
}

func (c *serverServeCommand) Synopsis() string {
	return "Start the Bore HTTP and tunnel server"
}

func (c *serverServeCommand) Help() string {
	return strings.TrimSpace(`
Usage: bore server serve [options]

  Starts the Bore HTTP and tunnel server using the configured base domain,
  control path, limits, and client token rules.

Options:

  -config string
      Path to the Bore config file. Defaults to bore.toml.
`)
}
