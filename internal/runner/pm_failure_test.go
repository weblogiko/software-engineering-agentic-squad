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
	"github.com/weblogiko/software-engineering-agentic-squad/internal/github"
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
	transcript.WriteString("\nonly-in-transcript-tail\n")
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
	tailAt := strings.Index(body, "only-in-transcript-tail")
	sectionAt := strings.Index(body, "**Transcript**")
	if !strings.Contains(body, "<!-- squad:v1 agent=pm kind=run-failed run=run_1 -->") ||
		!strings.Contains(body, "Landlock not available") ||
		!strings.Contains(body, "now in Needs Human") ||
		strings.Contains(body, "SECRET-HEAD") ||
		sectionAt < 0 || tailAt < sectionAt {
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

func TestFailedPMRunLeavesACardAHumanMoved(t *testing.T) {
	r := newPMRig(t, `{"decision":"refine","summary":"- x"}`)
	if err := r.pm.GH.MoveItem(context.Background(), r.proj, r.job.ItemID, "Refining"); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	s := &Sweep{Out: &out, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	cfg := api.ConfigBody{Board: &api.BoardRef{Columns: r.job.Columns}}
	res := CardResult{Detail: "the run died after the card was moved"}
	if s.handoffFailedPM(context.Background(), r.pm.GH, &r.proj, cfg, "acme/api#1", r.job.ItemID, "run_1", res) {
		t.Fatal("a card that left To Do must not be reported as moved to Needs Human")
	}
	if r.status(1) != "Refining" {
		t.Fatalf("status %q", r.status(1))
	}
	body := r.repo.Issues[0].Comments[0].Body
	if !strings.Contains(body, "left where it is") || !strings.Contains(body, "the run died after the card was moved") {
		t.Fatalf("%s", body)
	}
}

func TestDispatchPMHandsAFailedRunToNeedsHuman(t *testing.T) {
	r := newPMRig(t, `{"decision":"refine","summary":"- x"}`)
	if err := os.WriteFile(r.pm.Claude.Exe, []byte("#!/bin/sh\n"+answerCLIVersion+"exit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	s, _ := fakeHub(t, func() (int, api.ErrorBody) { return 200, api.ErrorBody{} }, 200)
	var out bytes.Buffer
	s.Out = &out
	s.Workers = &Workers{PM: func(gh *github.Client) *PM {
		r.pm.GH = gh
		return r.pm
	}}
	cfg := api.ConfigBody{
		Board:         &api.BoardRef{Columns: r.job.Columns},
		Repos:         []api.RepoRef{{FullName: "acme/api", Stack: "go"}},
		EnabledAgents: []string{"pm"},
	}
	var started int
	var sum WorkSummary
	s.dispatchPM(context.Background(), "sw", r.pm.GH, &r.proj, cfg,
		dispatch.Entry{Agent: dispatch.AgentPM, Ticket: "acme/api#1", Reason: "routed by Stage To Do"},
		r.job.ItemID, []string{"acme/api"}, &started, &sum)
	if r.status(1) != "Needs Human" || sum.Failed != 1 {
		t.Fatalf("status %q failed %d\n%s", r.status(1), sum.Failed, out.String())
	}
	if len(r.repo.Issues[0].Comments) != 1 || !strings.Contains(r.repo.Issues[0].Comments[0].Body, "kind=run-failed") {
		t.Fatalf("%+v", r.repo.Issues[0].Comments)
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
