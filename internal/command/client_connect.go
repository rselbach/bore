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
	"github.com/rselbach/bore/internal/client"
	"github.com/rselbach/bore/internal/config"
)

type clientConnectCommand struct {
	ui     cli.Ui
	stderr io.Writer
}

func (c *clientConnectCommand) Run(args []string) int {
	var serverURL, controlPath, subdomain, localURL, token string
	var allowInsecure bool
	fs := flag.NewFlagSet("connect", flag.ContinueOnError)
	fs.SetOutput(commandErrorWriter{ui: c.ui})
	fs.StringVar(&serverURL, "server", "", "Bore server URL (e.g., https://dev.example.com)")
	fs.StringVar(&controlPath, "control-path", config.DefaultControlPath, "WebSocket tunnel control path")
	fs.StringVar(&subdomain, "subdomain", "", "Subdomain to claim")
	fs.StringVar(&localURL, "local", "", "Local service URL (e.g., http://localhost:3000)")
	fs.StringVar(&token, "token", os.Getenv("BORE_TOKEN"), "Client bearer token")
	fs.BoolVar(&allowInsecure, "insecure", false, "Allow sending the bearer token to a non-localhost HTTP server")

	if err := fs.Parse(args); err != nil {
		return 1
	}

	if serverURL == "" {
		c.ui.Error("-server is required")
		return 1
	}
	if subdomain == "" {
		c.ui.Error("-subdomain is required")
		return 1
	}
	if localURL == "" {
		c.ui.Error("-local is required")
		return 1
	}
	if token == "" {
		c.ui.Error("-token is required (or set BORE_TOKEN env var)")
		return 1
	}

	logger := newLogger(c.stderr)
	cl, err := client.NewWithControlPathAllowInsecure(serverURL, controlPath, subdomain, localURL, token, allowInsecure, logger)
	if err != nil {
		c.ui.Error(err.Error())
		return 1
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	c.ui.Output("Connecting to " + serverURL + " ...")
	if err := cl.Run(ctx); err != nil {
		c.ui.Error(err.Error())
		return 1
	}

	return 0
}

func (c *clientConnectCommand) Synopsis() string {
	return "Connect to a Bore tunnel server and expose a local service"
}

func (c *clientConnectCommand) Help() string {
	return strings.TrimSpace(`
Usage: bore connect [options]

  Connects to a Bore tunnel server and exposes a local HTTP service to the
  internet through the specified subdomain.

Options:

  -server string
      Bore server URL (e.g., https://dev.example.com)

  -control-path string
      WebSocket tunnel control path. Defaults to /_bore/tunnel.

  -subdomain string
      Subdomain to claim (e.g., app)

  -local string
      Local service URL (e.g., http://localhost:3000)

  -token string
      Client bearer token. Defaults to the BORE_TOKEN environment variable.
      Prefer BORE_TOKEN so the token does not appear in shell history or
      process listings.

  -insecure
      Allow sending the bearer token to a non-localhost HTTP server.
`)
}
