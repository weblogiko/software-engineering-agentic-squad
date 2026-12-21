package schedule

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type call struct{ name, args, stdin string }

// fakeCmd records commands and answers from a map keyed by "name args".
type fakeCmd struct {
	calls []call
	reply map[string]struct {
		out string
		err error
	}
}

func (f *fakeCmd) run(_ context.Context, stdin, name string, args ...string) ([]byte, error) {
	key := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, call{name, strings.Join(args, " "), stdin})
	if r, ok := f.reply[key]; ok {
		return []byte(r.out), r.err
	}
	return nil, nil
}

func (f *fakeCmd) count(prefix string) int {
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c.name+" "+c.args, prefix) {
			n++
		}
	}
	return n
}

func wrote(f *fakeCmd) bool {
	for _, c := range f.calls {
		if c.name == "crontab" && c.args == "-" {
			return true
		}
	}
	return false
}

func spec(t *testing.T, goos string) Spec {
	h := t.TempDir()
	return Spec{Exe: "/opt/squad/bin/squad", SquadHome: "/Users/u/.squad", LogsDir: "/Users/u/.squad/logs",
		IntervalMinutes: 30, Home: h, UID: 501, GOOS: goos}
}

func TestLaunchdInstallIsIdempotentAndReplacesOnChange(t *testing.T) {
	s := spec(t, "darwin")
	f := &fakeCmd{reply: map[string]struct {
		out string
		err error
	}{"launchctl print gui/501/" + Label: {err: errors.New("not loaded")}}}
	res, err := Install(context.Background(), s, f.run)
	if err != nil || !res.Changed || res.Method != "launchd" {
		t.Fatalf("%+v %v", res, err)
	}
	b, _ := os.ReadFile(res.Path)
	for _, want := range []string{"<integer>1800</integer>", "<string>sweep</string>", "SQUAD_HOME", "SQUAD_SWEEP_TRIGGER", s.Exe} {
		if !strings.Contains(string(b), want) {
			t.Errorf("plist lacks %q:\n%s", want, b)
		}
	}
	if f.count("launchctl bootstrap gui/501") != 1 {
		t.Fatalf("calls %v", f.calls)
	}

	// Second run, job already loaded: nothing changes.
	f2 := &fakeCmd{}
	res, err = Install(context.Background(), s, f2.run)
	if err != nil || res.Changed || f2.count("launchctl bootstrap") != 0 || f2.count("launchctl bootout") != 0 {
		t.Fatalf("not idempotent: %+v %v %v", res, err, f2.calls)
	}

	// A new interval rewrites the same job: bootout then bootstrap, one file.
	s.IntervalMinutes = 10
	f3 := &fakeCmd{}
	res, err = Install(context.Background(), s, f3.run)
	if err != nil || !res.Changed || f3.count("launchctl bootout") != 1 || f3.count("launchctl bootstrap") != 1 {
		t.Fatalf("%+v %v %v", res, err, f3.calls)
	}
	files, _ := os.ReadDir(filepath.Dir(res.Path))
	if len(files) != 1 {
		t.Fatalf("a second job file appeared: %v", files)
	}
}

func TestLaunchdEscapesPaths(t *testing.T) {
	s := spec(t, "darwin")
	s.Exe = "/opt/a&b/<squad>"
	if p := LaunchdPlist(s); !strings.Contains(p, "/opt/a&amp;b/&lt;squad&gt;") {
		t.Fatalf("%s", p)
	}
}

func TestSystemdInstall(t *testing.T) {
	s := spec(t, "linux")
	f := &fakeCmd{reply: map[string]struct {
		out string
		err error
	}{"systemctl --user is-enabled squad-sweep.timer": {err: errors.New("disabled")}}}
	res, err := Install(context.Background(), s, f.run)
	if err != nil || !res.Changed || res.Method != "systemd" {
		t.Fatalf("%+v %v", res, err)
	}
	if f.count("systemctl --user enable --now squad-sweep.timer") != 1 || f.count("systemctl --user daemon-reload") != 1 {
		t.Fatalf("%v", f.calls)
	}
	tm, _ := os.ReadFile(res.Path)
	if !strings.Contains(string(tm), "OnUnitActiveSec=30min") {
		t.Fatalf("%s", tm)
	}
	f2 := &fakeCmd{}
	res, err = Install(context.Background(), s, f2.run)
	if err != nil || res.Changed || f2.count("systemctl --user enable") != 0 {
		t.Fatalf("not idempotent: %+v %v %v", res, err, f2.calls)
	}
}

func TestCronFallbackKeepsTheUsersOwnLinesAndNeverDuplicates(t *testing.T) {
	s := spec(t, "linux")
	noSystemd := map[string]struct {
		out string
		err error
	}{"systemctl --user --version": {err: errors.New("no systemd")}, "crontab -l": {out: "0 1 * * * /usr/bin/backup\n"}}
	f := &fakeCmd{reply: noSystemd}
	res, err := Install(context.Background(), s, f.run)
	if err != nil || !res.Changed || res.Method != "cron" {
		t.Fatalf("%+v %v", res, err)
	}
	var written string
	for _, c := range f.calls {
		if c.name == "crontab" && c.args == "-" {
			written = c.stdin
		}
	}
	if !strings.Contains(written, "0 1 * * * /usr/bin/backup") || !strings.Contains(written, "*/30 * * * * SQUAD_HOME='/Users/u/.squad' SQUAD_SWEEP_TRIGGER=scheduled '/opt/squad/bin/squad' sweep") {
		t.Fatalf("crontab:\n%s", written)
	}
	// Run again against the result: unchanged.
	noSystemd["crontab -l"] = struct {
		out string
		err error
	}{out: written}
	f2 := &fakeCmd{reply: noSystemd}
	res, err = Install(context.Background(), s, f2.run)
	if err != nil || res.Changed || wrote(f2) {
		t.Fatalf("not idempotent: %+v %v", res, err)
	}
	// A new interval replaces the block, still one entry.
	s.IntervalMinutes = 10
	res, _ = Install(context.Background(), s, f2.run)
	var again string
	for _, c := range f2.calls {
		if c.name == "crontab" && c.args == "-" {
			again = c.stdin
		}
	}
	if !res.Changed || strings.Count(again, "sweep >>") != 1 || !strings.Contains(again, "*/10 ") || !strings.Contains(again, "backup") {
		t.Fatalf("%s", again)
	}
}

func TestCronRefusesToOverwriteACrontabItCannotRead(t *testing.T) {
	s := spec(t, "linux")
	f := &fakeCmd{reply: map[string]struct {
		out string
		err error
	}{"systemctl --user --version": {err: errors.New("x")}, "crontab -l": {out: "crontab: permission denied", err: errors.New("exit 1")}}}
	if _, err := Install(context.Background(), s, f.run); err == nil || wrote(f) {
		t.Fatalf("must not write: %v %v", err, f.calls)
	}
	// "no crontab for user" is fine.
	f = &fakeCmd{reply: map[string]struct {
		out string
		err error
	}{"systemctl --user --version": {err: errors.New("x")}, "crontab -l": {out: "no crontab for u", err: errors.New("exit 1")}}}
	if res, err := Install(context.Background(), s, f.run); err != nil || !res.Changed {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestCronIntervals(t *testing.T) {
	s := spec(t, "linux")
	for n, want := range map[int]string{5: "*/5 * * * *", 59: "*/59 * * * *", 60: "0 */1 * * *", 120: "0 */2 * * *"} {
		s.IntervalMinutes = n
		if l, err := CronLine(s); err != nil || !strings.HasPrefix(l, want) {
			t.Errorf("%d: %q %v", n, l, err)
		}
	}
	s.IntervalMinutes = 90
	if _, err := CronLine(s); err == nil {
		t.Fatal("90 minutes cannot be expressed")
	}
}

func TestSpecValidation(t *testing.T) {
	s := spec(t, "darwin")
	for name, mod := range map[string]func(*Spec){
		"relative exe":  func(s *Spec) { s.Exe = "squad" },
		"relative home": func(s *Spec) { s.SquadHome = "x" },
		"interval":      func(s *Spec) { s.IntervalMinutes = 1 },
		"newline":       func(s *Spec) { s.Exe = "/a\n/b" },
	} {
		c := s
		mod(&c)
		if _, err := Install(context.Background(), c, (&fakeCmd{}).run); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
}

func TestUninstallLaunchd(t *testing.T) {
	s := spec(t, "darwin")
	f := &fakeCmd{}
	if _, err := Install(context.Background(), s, f.run); err != nil {
		t.Fatal(err)
	}
	plist := filepath.Join(s.Home, "Library", "LaunchAgents", Label+".plist")
	f = &fakeCmd{}
	got, err := Uninstall(context.Background(), "darwin", s.Home, s.UID, f.run)
	if err != nil || len(got) != 1 || got[0].Method != "launchd" || got[0].Path != plist {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := os.Stat(plist); !os.IsNotExist(err) {
		t.Fatalf("plist still there: %v", err)
	}
	if f.count("launchctl bootout gui/501/"+Label) != 1 {
		t.Fatalf("calls %v", f.calls)
	}
	// Again: nothing loaded, no file, nothing removed, no error.
	f = &fakeCmd{reply: map[string]struct {
		out string
		err error
	}{"launchctl print gui/501/" + Label: {err: errors.New("not loaded")}}}
	got, err = Uninstall(context.Background(), "darwin", s.Home, s.UID, f.run)
	if err != nil || len(got) != 0 || f.count("launchctl bootout") != 0 {
		t.Fatalf("second run: %+v %v %v", got, err, f.calls)
	}
}

func TestUninstallSystemd(t *testing.T) {
	s := spec(t, "linux")
	if _, err := Install(context.Background(), s, (&fakeCmd{}).run); err != nil {
		t.Fatal(err)
	}
	f := &fakeCmd{reply: map[string]struct {
		out string
		err error
	}{"crontab -l": {out: "no crontab for u", err: errors.New("exit 1")}}}
	got, err := Uninstall(context.Background(), "linux", s.Home, s.UID, f.run)
	if err != nil || len(got) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	dir := filepath.Join(s.Home, ".config", "systemd", "user")
	for _, n := range []string{"squad-sweep.timer", "squad-sweep.service"} {
		if _, err := os.Stat(filepath.Join(dir, n)); !os.IsNotExist(err) {
			t.Errorf("%s still there", n)
		}
	}
	if f.count("systemctl --user disable --now squad-sweep.timer") != 1 || f.count("systemctl --user daemon-reload") != 1 {
		t.Fatalf("calls %v", f.calls)
	}
}

func TestUninstallCronKeepsOtherEntries(t *testing.T) {
	crontab := "0 1 * * * backup\n" + cronBegin + "\n*/30 * * * * squad sweep\n" + cronEnd + "\n5 2 * * * other\n"
	f := &fakeCmd{reply: map[string]struct {
		out string
		err error
	}{"crontab -l": {out: crontab}}}
	got, err := Uninstall(context.Background(), "freebsd", t.TempDir(), 1, f.run)
	if err != nil || len(got) != 1 || got[0].Method != "cron" {
		t.Fatalf("%+v %v", got, err)
	}
	var written string
	for _, c := range f.calls {
		if c.name == "crontab" && c.args == "-" {
			written = c.stdin
		}
	}
	if written != "0 1 * * * backup\n5 2 * * * other\n" {
		t.Fatalf("crontab written: %q", written)
	}
}

func TestUninstallCronRemovesEmptyCrontabAndIgnoresMissing(t *testing.T) {
	f := &fakeCmd{reply: map[string]struct {
		out string
		err error
	}{"crontab -l": {out: cronBegin + "\nx\n" + cronEnd + "\n"}}}
	if got, err := Uninstall(context.Background(), "freebsd", t.TempDir(), 1, f.run); err != nil || len(got) != 1 || f.count("crontab -r") != 1 {
		t.Fatalf("%+v %v %v", got, err, f.calls)
	}
	// No crontab at all.
	f = &fakeCmd{reply: map[string]struct {
		out string
		err error
	}{"crontab -l": {out: "no crontab for u", err: errors.New("exit 1")}}}
	if got, err := Uninstall(context.Background(), "freebsd", t.TempDir(), 1, f.run); err != nil || len(got) != 0 {
		t.Fatalf("%+v %v", got, err)
	}
	// A crontab with no block of ours is left untouched.
	f = &fakeCmd{reply: map[string]struct {
		out string
		err error
	}{"crontab -l": {out: "0 1 * * * backup\n"}}}
	if got, err := Uninstall(context.Background(), "freebsd", t.TempDir(), 1, f.run); err != nil || len(got) != 0 || wrote(f) {
		t.Fatalf("%+v %v %v", got, err, f.calls)
	}
	// An unreadable crontab must not be overwritten.
	f = &fakeCmd{reply: map[string]struct {
		out string
		err error
	}{"crontab -l": {out: "permission denied", err: errors.New("exit 1")}}}
	if _, err := Uninstall(context.Background(), "freebsd", t.TempDir(), 1, f.run); err == nil || wrote(f) {
		t.Fatalf("want error, no write: %v %v", err, f.calls)
	}
}

func TestInspectLaunchdReportsLoadedIntervalAndMarker(t *testing.T) {
	s := spec(t, "darwin")
	if _, err := Install(context.Background(), s, (&fakeCmd{reply: map[string]struct {
		out string
		err error
	}{"launchctl print gui/501/" + Label: {err: errors.New("not loaded")}}}).run); err != nil {
		t.Fatal(err)
	}
	job, err := Inspect(context.Background(), "darwin", s.Home, s.UID, (&fakeCmd{}).run)
	if err != nil || !job.Installed || !job.Loaded || job.IntervalMinutes != 30 || !job.HasTriggerMarker || job.Method != "launchd" {
		t.Fatalf("%+v %v", job, err)
	}
	job, err = Inspect(context.Background(), "darwin", s.Home, s.UID, (&fakeCmd{reply: map[string]struct {
		out string
		err error
	}{"launchctl print gui/501/" + Label: {err: errors.New("not loaded")}}}).run)
	if err != nil || !job.Installed || job.Loaded {
		t.Fatalf("unloaded: %+v %v", job, err)
	}
}

func TestInspectMissingJob(t *testing.T) {
	job, err := Inspect(context.Background(), "darwin", t.TempDir(), 501, (&fakeCmd{}).run)
	if err != nil || job.Installed || job.Method != "launchd" {
		t.Fatalf("%+v %v", job, err)
	}
}

func TestInspectLinuxFallsBackToCronWhenTheTimerIsMissing(t *testing.T) {
	s := spec(t, "linux")
	line, err := CronLine(s)
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeCmd{reply: map[string]struct {
		out string
		err error
	}{
		"systemctl --user --version": {},
		"crontab -l":                 {out: mergeCron("", line)},
	}}
	job, err := Inspect(context.Background(), "linux", s.Home, s.UID, f.run)
	if err != nil || !job.Installed || job.Method != "cron" || job.IntervalMinutes != 30 || !job.HasTriggerMarker {
		t.Fatalf("%+v %v", job, err)
	}
}

func TestInspectSystemdRequiresTheServiceFile(t *testing.T) {
	s := spec(t, "linux")
	dir := filepath.Join(s.Home, ".config", "systemd", "user")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	_, timer := SystemdUnits(s)
	if err := os.WriteFile(filepath.Join(dir, systemdUnit+".timer"), []byte(timer), 0o644); err != nil {
		t.Fatal(err)
	}
	f := &fakeCmd{reply: map[string]struct {
		out string
		err error
	}{"systemctl --user --version": {}}}
	job, err := Inspect(context.Background(), "linux", s.Home, s.UID, f.run)
	if err != nil || !job.Installed || job.Loaded || job.Detail != "the systemd service file is missing" {
		t.Fatalf("%+v %v", job, err)
	}
}
