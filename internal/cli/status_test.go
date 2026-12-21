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

func TestStatusDoesNotTreatAStaleStartedAttemptAsWorking(t *testing.T) {
	home, userHome, p, now := statusFixture(t, 30)
	store, err := hub.Open(p.HubDB)
	if err != nil {
		t.Fatal(err)
	}
	store.Close()
	if err := runner.WriteLastAttempt(p.LastSweepFile, runner.LastAttempt{
		StartedAt: now.Add(-2 * time.Hour).Unix(), Trigger: api.SweepScheduled, Outcome: runner.AttemptStarted,
	}); err != nil {
		t.Fatal(err)
	}
	got := runStatusCmd(t, home, userHome, now)
	if !strings.Contains(got, "working: no") {
		t.Fatalf("stale started attempt must not look working:\n%s", got)
	}
	if !strings.Contains(got, "did not record a Sweep") {
		t.Fatalf("want the stale attempt reported:\n%s", got)
	}
}

func TestStatusTreatsUnreadableHistoryAsUnknownPause(t *testing.T) {
	home, userHome, p, now := statusFixture(t, 30)
	if err := os.WriteFile(p.HubDB, []byte("not a database"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := runStatusCmd(t, home, userHome, now)
	if !strings.Contains(got, "Hub pause: unknown") {
		t.Fatalf("want unknown pause:\n%s", got)
	}
	if strings.Contains(got, "working: yes") {
		t.Fatalf("unreadable history must not look working:\n%s", got)
	}
}

func TestStatusFailsWorkingWhenTheJobIntervalCannotBeRead(t *testing.T) {
	home, userHome, p, now := statusFixture(t, 30)
	store, err := hub.Open(p.HubDB)
	if err != nil {
		t.Fatal(err)
	}
	store.SetClock(func() time.Time { return now })
	sw, err := store.StartSweep(api.SweepScheduled)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.FinishSweep(sw.ID, "finished", nil); err != nil {
		t.Fatal(err)
	}
	store.Close()

	plist := `<?xml version="1.0"?><plist><dict>
	<key>SQUAD_HOME</key><string>` + home + `</string>
	<key>SQUAD_SWEEP_TRIGGER</key><string>scheduled</string>
</dict></plist>`
	if err := os.WriteFile(filepath.Join(userHome, "Library", "LaunchAgents", schedule.Label+".plist"), []byte(plist), 0o644); err != nil {
		t.Fatal(err)
	}
	got := runStatusCmd(t, home, userHome, now.Add(5*time.Minute))
	if !strings.Contains(got, "the job interval cannot be read") || !strings.Contains(got, "working: no") {
		t.Fatalf("unread interval must fail working:\n%s", got)
	}
}

func TestStatusReportsAnInspectErrorWithoutClaimingTheJobIsMissing(t *testing.T) {
	home := homeDir(t)
	p := config.PathsAt(home)
	for _, d := range []string{p.Root, p.DataDir, p.RunDir} {
		if err := secrets.EnsureDir(d); err != nil {
			t.Fatal(err)
		}
	}
	if err := config.Save(p.ConfigFile, config.Default()); err != nil {
		t.Fatal(err)
	}
	e, out, errb := testEnv(home)
	e.UserHome = func() (string, error) { return t.TempDir(), nil }
	e.GOOS = "linux"
	e.ScheduleCmd = func(_ context.Context, _ string, name string, args ...string) ([]byte, error) {
		if name == "systemctl" {
			return []byte("no systemd"), os.ErrNotExist
		}
		return []byte("permission denied"), os.ErrPermission
	}
	if code := Run(context.Background(), []string{"status"}, e); code != 0 {
		t.Fatalf("exit %d: %s %s", code, out, errb)
	}
	got := out.String()
	if !strings.Contains(got, "could not be inspected") || strings.Contains(got, "the schedule is not installed") {
		t.Fatalf("inspect error mishandled:\n%s", got)
	}
}

func TestStatusShowsAnExpiredSweepLeaseWithoutChangingTheDatabase(t *testing.T) {
	home, userHome, p, now := statusFixture(t, 30)
	store, err := hub.Open(p.HubDB)
	if err != nil {
		t.Fatal(err)
	}
	store.SetClock(func() time.Time { return now.Add(-10 * time.Minute) })
	if _, err := store.StartSweep(api.SweepManual); err != nil {
		t.Fatal(err)
	}
	store.Close()

	got := runStatusCmd(t, home, userHome, now)
	if !strings.Contains(got, "running (lease expired)") {
		t.Fatalf("want expired lease:\n%s", got)
	}
	ro, err := hub.OpenReadOnly(p.HubDB)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	latest, err := ro.LatestSweep()
	if err != nil || latest == nil || latest.Status != "running" {
		t.Fatalf("status must not rewrite the Sweep row: %+v %v", latest, err)
	}
}

func statusFixture(t *testing.T, interval int) (home, userHome string, p config.Paths, now time.Time) {
	t.Helper()
	home = homeDir(t)
	userHome = t.TempDir()
	p = config.PathsAt(home)
	for _, d := range []string{p.Root, p.DataDir, p.RunDir, p.SecretsDir} {
		if err := secrets.EnsureDir(d); err != nil {
			t.Fatal(err)
		}
	}
	host := config.Default()
	host.Schedule.IntervalMinutes = interval
	if err := config.Save(p.ConfigFile, host); err != nil {
		t.Fatal(err)
	}
	plistDir := filepath.Join(userHome, "Library", "LaunchAgents")
	if err := os.MkdirAll(plistDir, 0o755); err != nil {
		t.Fatal(err)
	}
	plist := schedule.LaunchdPlist(schedule.Spec{
		Exe: "/opt/squad/bin/squad", SquadHome: home, LogsDir: p.LogsDir,
		IntervalMinutes: interval, Home: userHome, UID: 501, GOOS: "darwin",
	})
	if err := os.WriteFile(filepath.Join(plistDir, schedule.Label+".plist"), []byte(plist), 0o644); err != nil {
		t.Fatal(err)
	}
	return home, userHome, p, time.Unix(1_800_000_000, 0).UTC()
}

func runStatusCmd(t *testing.T, home, userHome string, now time.Time) string {
	t.Helper()
	e, out, errb := testEnv(home)
	e.UserHome = func() (string, error) { return userHome, nil }
	e.GOOS = "darwin"
	e.UID = 501
	e.Now = func() time.Time { return now }
	e.ScheduleCmd = func(context.Context, string, string, ...string) ([]byte, error) { return nil, nil }
	if code := Run(context.Background(), []string{"status"}, e); code != 0 {
		t.Fatalf("exit %d: %s %s", code, out, errb)
	}
	return out.String()
}
