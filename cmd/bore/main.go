package main

import (
	"context"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"github.com/rselbach/bore/internal/client"
)

const defaultServerURL = "https://bore.rselbach.com"

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var err error
	switch os.Args[1] {
	case "login":
		err = runLogin(ctx, os.Args[2:])
	case "logout":
		err = runLogout(ctx, os.Args[2:])
	case "connect":
		err = runConnect(ctx, os.Args[2:])
	case "help", "-h", "--help":
		usage()
	default:
		err = fmt.Errorf("unknown command %q", os.Args[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func runLogin(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	serverURL := fs.String("server", envOrDefault("BORE_SERVER_URL", defaultServerURL), "bore server URL")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if err := validateServerURL(*serverURL); err != nil {
		return err
	}

	api := client.NewAPI(*serverURL)
	token, expiresAt, err := api.Login(ctx, os.Stdout)
	if err != nil {
		return err
	}

	cfg := client.Config{
		ServerURL:   strings.TrimRight(*serverURL, "/"),
		AccessToken: token,
		ExpiresAt:   expiresAt,
	}
	if err := client.SaveConfig(cfg); err != nil {
		return err
	}
	fmt.Fprintf(os.Stdout, "Logged in. Token expires at %s.\n", expiresAt.Local().Format("2006-01-02 15:04:05 MST"))
	return nil
}

func runLogout(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("logout", flag.ContinueOnError)
	serverURL := fs.String("server", "", "bore server URL")
	if err := fs.Parse(args); err != nil {
		return err
	}

	cfg, err := client.LoadConfig()
	if err != nil {
		return err
	}
	if *serverURL != "" {
		cfg.ServerURL = strings.TrimRight(*serverURL, "/")
	}
	if cfg.ServerURL == "" {
		cfg.ServerURL = defaultServerURL
	}

	api := client.NewAPI(cfg.ServerURL)
	if err := api.Logout(ctx, cfg.AccessToken); err != nil {
		fmt.Fprintln(os.Stderr, "warning: server logout failed:", err)
	}
	if err := client.DeleteConfig(); err != nil {
		return err
	}
	fmt.Fprintln(os.Stdout, "Logged out.")
	return nil
}

func runConnect(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("connect", flag.ContinueOnError)
	host := fs.String("host", "localhost", "local host to forward to")
	serverURL := fs.String("server", "", "bore server URL")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: bore connect [--host localhost] [--server URL] <port>")
	}
	port, err := strconv.Atoi(fs.Arg(0))
	if err != nil || port <= 0 || port > 65535 {
		return fmt.Errorf("invalid port %q", fs.Arg(0))
	}

	cfg, err := client.LoadConfig()
	if err != nil {
		return err
	}
	if *serverURL != "" {
		cfg.ServerURL = strings.TrimRight(*serverURL, "/")
	}
	if cfg.ServerURL == "" {
		cfg.ServerURL = defaultServerURL
	}
	if cfg.AccessToken == "" {
		return client.ErrNotLoggedIn
	}

	tunnelClient := client.NewTunnelClient(cfg.ServerURL, cfg.AccessToken, *host, port, os.Stdout)
	return tunnelClient.Run(ctx)
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage:
  bore login [--server https://bore.rselbach.com]
  bore logout [--server https://bore.rselbach.com]
  bore connect [--host localhost] [--server https://bore.rselbach.com] <port>`)
}

func envOrDefault(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func validateServerURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return fmt.Errorf("server URL must start with http:// or https://")
	}
	if parsed.Host == "" {
		return fmt.Errorf("server URL must include a host")
	}
	return nil
}
