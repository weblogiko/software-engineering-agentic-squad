package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/config"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/hub"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/runner"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/schedule"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
)

func TestSweepRecordsScheduledTriggerFromTheEnvironment(t *testing.T) {
	w := newWorld(t)
	prev := w.env.Getenv
	w.env.Getenv = func(k string) string {
		if k == sweepTriggerEnv {
			return api.SweepScheduled
		}
		return prev(k)
	}
	if code := w.sweep(); code != 0 {
		t.Fatalf("exit %d: %s %s", code, w.out, w.err)
	}
	if got := w.rows(`SELECT started_by FROM sweeps`); len(got) != 1 || got[0] != "scheduled" {
		t.Fatalf("started_by %v", got)
	}
	att, err := runner.ReadLastAttempt(w.paths.LastSweepFile)
	if err != nil || att == nil || att.Trigger != "scheduled" {
		t.Fatalf("last attempt %+v %v", att, err)
	}
}

func TestStatusReportsLastSweepScheduleAndNeedsHuman(t *testing.T) {
	home := homeDir(t)
	userHome := t.TempDir()
	p := config.PathsAt(home)
	for _, d := range []string{p.Root, p.DataDir, p.RunDir, p.SecretsDir} {
		if err := secrets.EnsureDir(d); err != nil {
			t.Fatal(err)
		}
	}
	host := config.Default()
	host.Schedule.IntervalMinutes = 30
	if err := config.Save(p.ConfigFile, host); err != nil {
		t.Fatal(err)
	}
	store, err := hub.Open(p.HubDB)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_800_000_000, 0).UTC()
	store.SetClock(func() time.Time { return now })
	sw, err := store.StartSweep(api.SweepScheduled)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.FinishSweep(sw.ID, "finished", nil); err != nil {
		t.Fatal(err)
	}
	if err := store.AddEvent("runner", api.EventRequest{Kind: "ticket.needs-human", Ticket: "acme/api#5", Message: "pick a login method"}); err != nil {
		t.Fatal(err)
	}
	store.Close()

	if err := runner.WriteLastAttempt(p.LastSweepFile, runner.LastAttempt{
		StartedAt: now.Unix(), FinishedAt: now.Unix() + 4, Trigger: api.SweepScheduled, Outcome: runner.AttemptFinished,
	}); err != nil {
		t.Fatal(err)
	}

	plistDir := filepath.Join(userHome, "Library", "LaunchAgents")
	if err := os.MkdirAll(plistDir, 0o755); err != nil {
		t.Fatal(err)
	}
	plist := schedule.LaunchdPlist(schedule.Spec{
		Exe: "/opt/squad/bin/squad", SquadHome: home, LogsDir: p.LogsDir,
		IntervalMinutes: 30, Home: userHome, UID: 501, GOOS: "darwin",
	})
	if err := os.WriteFile(filepath.Join(plistDir, schedule.Label+".plist"), []byte(plist), 0o644); err != nil {
		t.Fatal(err)
	}

	e, out, errb := testEnv(home)
	e.UserHome = func() (string, error) { return userHome, nil }
	e.GOOS = "darwin"
	e.UID = 501
	e.Now = func() time.Time { return now.Add(5 * time.Minute) }
	e.ScheduleCmd = func(context.Context, string, string, ...string) ([]byte, error) { return nil, nil }

	if code := Run(context.Background(), []string{"status"}, e); code != 0 {
		t.Fatalf("exit %d: %s %s", code, out, errb)
	}
	got := out.String()
	for _, want := range []string{
		"Last Sweep", "trigger: scheduled", "status: finished",
		"Last attempt", "outcome: finished",
		"Schedule", "every 30 minutes", "method: launchd", "job: loaded",
		"trigger marker: present", "working: yes",
		"Needs Human", "acme/api#5", "Ticket in Needs Human", "pick a login method",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("status lacks %q:\n%s", want, got)
		}
	}
}

func TestStatusWorksWhenTheHubProcessIsDownAndWarnsWithoutTheTriggerMarker(t *testing.T) {
	home := homeDir(t)
	userHome := t.TempDir()
	p := config.PathsAt(home)
	for _, d := range []string{p.Root, p.DataDir, p.RunDir} {
		if err := secrets.EnsureDir(d); err != nil {
			t.Fatal(err)
		}
	}
	if err := config.Save(p.ConfigFile, config.Default()); err != nil {
		t.Fatal(err)
	}
	store, err := hub.Open(p.HubDB)
	if err != nil {
		t.Fatal(err)
	}
	store.Close() // Hub process is not running; the file remains.

	plistDir := filepath.Join(userHome, "Library", "LaunchAgents")
	if err := os.MkdirAll(plistDir, 0o755); err != nil {
		t.Fatal(err)
	}
	old := `<?xml version="1.0"?><plist><dict>
	<key>StartInterval</key><integer>1800</integer>
	<key>SQUAD_HOME</key><string>` + home + `</string>
</dict></plist>`
	if err := os.WriteFile(filepath.Join(plistDir, schedule.Label+".plist"), []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}

	e, out, errb := testEnv(home)
	e.UserHome = func() (string, error) { return userHome, nil }
	e.GOOS = "darwin"
	e.UID = 501
	e.ScheduleCmd = func(context.Context, string, string, ...string) ([]byte, error) { return nil, nil }
	if code := Run(context.Background(), []string{"status"}, e); code != 0 {
		t.Fatalf("exit %d: %s %s", code, out, errb)
	}
	got := out.String()
	if !strings.Contains(got, "none recorded") {
		t.Fatalf("want empty Sweep history:\n%s", got)
	}
	if !strings.Contains(got, "trigger marker: missing") || !strings.Contains(got, "squad init") {
		t.Fatalf("want rewrite hint:\n%s", got)
	}
	if !strings.Contains(got, "working: no") {
		t.Fatalf("empty history is not working:\n%s", got)
	}
}

func TestStatusTakesNoArguments(t *testing.T) {
	e, _, errb := testEnv("/tmp/x")
	if c := Run(context.Background(), []string{"status", "extra"}, e); c != 2 {
		t.Fatalf("code %d err %s", c, errb)
	}
}
