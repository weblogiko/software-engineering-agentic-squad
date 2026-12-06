// Command squad is the single binary for the Runner, the Hub and the CLI.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"golang.org/x/term"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/cli"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	e := &cli.Env{
		Stdin:      os.Stdin,
		Stdout:     os.Stdout,
		Stderr:     os.Stderr,
		Getenv:     os.Getenv,
		UserHome:   os.UserHomeDir,
		IsTerminal: func() bool { return term.IsTerminal(int(os.Stdin.Fd())) },
		ReadPassword: func(prompt string) (string, error) {
			os.Stderr.WriteString(prompt)
			b, err := term.ReadPassword(int(os.Stdin.Fd()))
			os.Stderr.WriteString("\n")
			return string(b), err
		},
	}
	os.Exit(cli.Run(ctx, os.Args[1:], e))
}
