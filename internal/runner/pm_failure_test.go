package runner

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/dispatch"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/platform"
)

func TestFailedPMRunMovesTheCardAndQuotesTheTranscript(t *testing.T) {
	r := newPMRig(t, `{"decision":"refine","summary":"- x"}`)
	logPath := filepath.Join(r.proot, "logs", "run_1.jsonl")
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		t.Fatal(err)
	}
	var transcript strings.Builder
	transcript.WriteString("SECRET-HEAD should not be quoted\n")
	transcript.WriteString(strings.Repeat("x", pmLogExcerpt))
	transcript.WriteString("\nwarning: sandbox could not be applied: Landlock not available\n")
	if err := os.WriteFile(logPath, []byte(transcript.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	s := &Sweep{Out: &out, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	cfg := api.ConfigBody{Board: &api.BoardRef{Columns: r.job.Columns}}
	res := CardResult{
		Detail: "no result from the CLI: warning: sandbox could not be applied: Landlock not available",
		Run:    platform.RunResult{LogPath: logPath},
	}
	if !s.handoffFailedPM(context.Background(), r.pm.GH, &r.proj, cfg, "acme/api#1", r.job.ItemID, "run_1", res) {
		t.Fatal("the card was not moved")
	}
	if r.status(1) != "Needs Human" {
		t.Fatalf("status %q", r.status(1))
	}
	if len(r.repo.Issues[0].Comments) != 1 {
		t.Fatalf("comments %+v", r.repo.Issues[0].Comments)
	}
	body := r.repo.Issues[0].Comments[0].Body
	if !strings.Contains(body, "<!-- squad:v1 agent=pm kind=run-failed run=run_1 -->") ||
		!strings.Contains(body, "Landlock not available") ||
		!strings.Contains(body, "now in Needs Human") ||
		strings.Contains(body, "SECRET-HEAD") {
		t.Fatalf("%s", body)
	}
	// The kind must not hold a card that is still in To Do: the next Sweep reads it.
	if dispatch.WaitingForReply([]dispatch.Comment{{Author: "bot", Body: body}}, "bot") {
		t.Fatal("run-failed waits for a reply")
	}
}

func TestFailedPMRunCommentsWhenTheCardCannotMove(t *testing.T) {
	r := newPMRig(t, `{"decision":"refine","summary":"- x"}`)
	var out bytes.Buffer
	s := &Sweep{Out: &out, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	cfg := api.ConfigBody{Board: &api.BoardRef{Columns: r.job.Columns}}
	res := CardResult{Detail: "the PM run produced nothing"}
	if s.handoffFailedPM(context.Background(), r.pm.GH, &r.proj, cfg, "acme/api#1", "", "run_1", res) {
		t.Fatal("an empty item id must not count as moved")
	}
	if r.status(1) != "Todo" {
		t.Fatalf("status %q", r.status(1))
	}
	body := r.repo.Issues[0].Comments[0].Body
	if !strings.Contains(body, "stays in To Do") || !strings.Contains(body, "the PM run produced nothing") || !strings.Contains(body, "No transcript was written") {
		t.Fatalf("%s", body)
	}
}

func TestTranscriptTailSkipsSymlinksAndRelativePaths(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "real.jsonl")
	if err := os.WriteFile(target, []byte("secret line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.jsonl")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if got, err := transcriptTail(link, 100); err != nil || got != "" {
		t.Fatalf("symlink: %q %v", got, err)
	}
	if got, err := transcriptTail("logs/run.jsonl", 100); err != nil || got != "" {
		t.Fatalf("relative: %q %v", got, err)
	}
	if got, err := transcriptTail(filepath.Join(dir, "missing.jsonl"), 100); err != nil || got != "" {
		t.Fatalf("missing: %q %v", got, err)
	}
	got, err := transcriptTail(target, 100)
	if err != nil || got != "secret line\n" && got != "secret line" {
		t.Fatalf("file: %q %v", got, err)
	}
}
