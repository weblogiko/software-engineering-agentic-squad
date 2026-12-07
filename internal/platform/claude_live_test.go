package platform

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/runenv"
)

// TestClaudeRunLive launches the real claude CLI once with the production
// flags. It costs a fraction of a cent, so it only runs when asked:
//
//	SQUAD_LIVE_CLAUDE=1 go test ./internal/platform -run Live -v
func TestClaudeRunLive(t *testing.T) {
	if os.Getenv("SQUAD_LIVE_CLAUDE") != "1" {
		t.Skip("set SQUAD_LIVE_CLAUDE=1 to run against the real claude CLI")
	}
	exe, err := exec.LookPath("claude")
	if err != nil {
		t.Skip("claude is not on PATH")
	}
	wt, _ := filepath.EvalSymlinks(t.TempDir())
	home, _ := os.UserHomeDir()
	r := ClaudeRun{
		Exe: exe, Dir: wt, Prompt: "Reply with exactly: pong",
		Model: "haiku", Tools: []string{"Read"}, Allowed: []string{"Read"},
		MaxBudgetUSD: 0.10, DenyRead: []string{filepath.Join(home, ".squad")},
		Env:     runenv.Scrubbed(os.Getenv, runenv.Options{}),
		LogPath: filepath.Join(t.TempDir(), "live.jsonl"),
		Timeout: 2 * time.Minute,
	}
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%+v", res)
	if res.Status != api.RunSucceeded || !strings.Contains(strings.ToLower(res.Text), "pong") || !res.Usage.Measured || res.Usage.TokensOut == 0 {
		t.Fatalf("unexpected result: %+v", res)
	}
}
