package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

var Version = "0.1.1"

const (
	DefaultTimeout = 5000
)

const (
	ExitOK            = 0
	ExitInternal      = 1
	ExitBadRequest    = 2
	ExitConfigError   = 3
	ExitProviderError = 4
	ExitProviderTime  = 5
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	// Accept optional leading "resolve" subcommand for convenience.
	if len(args) > 0 && args[0] == "resolve" {
		args = args[1:]
	}

	fs := flag.NewFlagSet("if-ai", flag.ContinueOnError)
	fs.SetOutput(stderr)

	protocol := fs.Int("protocol", SupportedProtocol, "Wire protocol version")
	timeoutMs := fs.Int("timeout", DefaultTimeout, "Request timeout in milliseconds")
	configPath := fs.String("config", "", "Path to ai.if config file (default: ./ai.if)")
	showVersion := fs.Bool("version", false, "Print if-ai version and exit")
	checkOnly := fs.Bool("check", false, "Validate config and credentials without reading stdin")

	if err := fs.Parse(args); err != nil {
		return ExitBadRequest
	}

	if *showVersion {
		fmt.Fprintf(stdout, "if-ai %s (protocol %d)\n", strings.TrimPrefix(Version, "v"), SupportedProtocol)
		return ExitOK
	}

	if *protocol != SupportedProtocol {
		fmt.Fprintf(stderr, "unsupported protocol: %d (supported: %d)\n", *protocol, SupportedProtocol)
		return ExitBadRequest
	}

	if *timeoutMs <= 0 {
		fmt.Fprintf(stderr, "invalid timeout: %d (must be > 0 ms)\n", *timeoutMs)
		return ExitBadRequest
	}

	cfg, err := loadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(stderr, "config error: %v\n", err)
		return ExitConfigError
	}
	if err := cfg.validate(); err != nil {
		fmt.Fprintf(stderr, "config error: %v\n", err)
		return ExitConfigError
	}

	if *checkOnly {
		fmt.Fprintf(stdout, "ok (%s, model=%s, config=%s)\n", cfg.Provider, cfg.Model, cfg.Path)
		return ExitOK
	}

	req, err := readRequest(stdin)
	if err != nil {
		fmt.Fprintf(stderr, "bad request: %v\n", err)
		return ExitBadRequest
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(*timeoutMs)*time.Millisecond)
	defer cancel()

	cmd, err := resolveWithProvider(ctx, cfg, req)
	if err != nil {
		if errors.Is(err, ErrProviderTimeout) {
			fmt.Fprintf(stderr, "provider timeout after %dms: %v\n", *timeoutMs, err)
			return ExitProviderTime
		}
		fmt.Fprintf(stderr, "provider error: %v\n", err)
		return ExitProviderError
	}

	if cmd != "" {
		fmt.Fprintln(stdout, cmd)
	}
	return ExitOK
}
