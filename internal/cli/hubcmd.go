package cli

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/config"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/hub"
)

func runHub(ctx context.Context, e *Env, args []string) error {
	if len(args) != 1 || args[0] != "serve" {
		return usageErr("expected: squad hub serve")
	}
	p, err := e.Paths()
	if err != nil {
		return err
	}
	cfg, _, err := config.Load(p.ConfigFile)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(e.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	out := func(format string, a ...any) { fmt.Fprintf(e.Stdout, format+"\n", a...) }
	return hub.Run(ctx, p, cfg, log, out)
}
