// Package schedule installs the OS job that runs `squad sweep` every few
// minutes: a launchd agent on macOS, a systemd user timer on Linux, with cron
// as the fallback. Installing is idempotent: running it again with the same
// settings changes nothing, and a changed interval rewrites the one job rather
// than adding a second.
package schedule

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	// Label identifies the job on every platform.
	Label       = "com.weblogiko.squad.sweep"
	systemdUnit = "squad-sweep"
	cronBegin   = "# BEGIN squad sweep (managed by squad init; do not edit)"
	cronEnd     = "# END squad sweep"
)

// Spec says what to schedule.
type Spec struct {
	Exe             string // absolute path of the squad binary
	SquadHome       string // absolute SQUAD_HOME, passed to the job
	LogsDir         string
	IntervalMinutes int
	Home            string // the user's home directory
	UID             int
	GOOS            string
}

// Cmd runs a command, optionally with stdin, and returns its combined output.
// A non-zero exit is an error.
type Cmd func(ctx context.Context, stdin string, name string, args ...string) ([]byte, error)

// OSCmd runs real commands.
func OSCmd(ctx context.Context, stdin string, name string, args ...string) ([]byte, error) {
	c := exec.CommandContext(ctx, name, args...)
	if stdin != "" {
		c.Stdin = strings.NewReader(stdin)
	}
	return c.CombinedOutput()
}

// Result describes what Install did.
type Result struct {
	Method  string // launchd, systemd or cron
	Changed bool
	Path    string // the file written, if any
}

func (s Spec) validate() error {
	switch {
	case !filepath.IsAbs(s.Exe):
		return errors.New("schedule: the squad binary path must be absolute")
	case !filepath.IsAbs(s.SquadHome):
		return errors.New("schedule: SQUAD_HOME must be absolute")
	case s.IntervalMinutes < 2:
		return errors.New("schedule: interval must be at least 2 minutes")
	case s.Home == "" || !filepath.IsAbs(s.Home):
		return errors.New("schedule: the home directory must be absolute")
	case strings.ContainsAny(s.Exe+s.SquadHome+s.LogsDir, "\n\r\x00"):
		return errors.New("schedule: paths must not contain control characters")
	}
	return nil
}

// Install puts the job in place. Call it last, after everything it depends on
// has been checked.
func Install(ctx context.Context, s Spec, run Cmd) (Result, error) {
	if err := s.validate(); err != nil {
		return Result{}, err
	}
	switch s.GOOS {
	case "darwin":
		return installLaunchd(ctx, s, run)
	case "linux":
		if _, err := run(ctx, "", "systemctl", "--user", "--version"); err == nil {
			return installSystemd(ctx, s, run)
		}
		return installCron(ctx, s, run)
	default:
		return installCron(ctx, s, run)
	}
}

func writeIfChanged(path, content string) (bool, error) {
	if old, err := os.ReadFile(path); err == nil && string(old) == content {
		return false, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(content), 0o644); err != nil {
		return false, err
	}
	return true, os.Rename(tmp, path)
}

// ---- launchd ----

var xmlEscape = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace

// LaunchdPlist renders the agent definition.
func LaunchdPlist(s Spec) string {
	return fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key><string>%s</string>
	<key>ProgramArguments</key>
	<array>
		<string>%s</string>
		<string>sweep</string>
	</array>
	<key>EnvironmentVariables</key>
	<dict>
		<key>SQUAD_HOME</key><string>%s</string>
		<key>SQUAD_SWEEP_TRIGGER</key><string>scheduled</string>
	</dict>
	<key>StartInterval</key><integer>%d</integer>
	<key>RunAtLoad</key><false/>
	<key>ProcessType</key><string>Background</string>
	<key>StandardOutPath</key><string>%s</string>
	<key>StandardErrorPath</key><string>%s</string>
</dict>
</plist>
`, Label, xmlEscape(s.Exe), xmlEscape(s.SquadHome), s.IntervalMinutes*60,
		xmlEscape(filepath.Join(s.LogsDir, "sweep.log")), xmlEscape(filepath.Join(s.LogsDir, "sweep.log")))
}

func installLaunchd(ctx context.Context, s Spec, run Cmd) (Result, error) {
	path := filepath.Join(s.Home, "Library", "LaunchAgents", Label+".plist")
	res := Result{Method: "launchd", Path: path}
	changed, err := writeIfChanged(path, LaunchdPlist(s))
	if err != nil {
		return res, err
	}
	res.Changed = changed
	domain := "gui/" + strconv.Itoa(s.UID)
	_, loadedErr := run(ctx, "", "launchctl", "print", domain+"/"+Label)
	if !changed && loadedErr == nil {
		return res, nil
	}
	if loadedErr == nil { // loaded with the old definition: replace it
		_, _ = run(ctx, "", "launchctl", "bootout", domain+"/"+Label)
	}
	if out, err := run(ctx, "", "launchctl", "bootstrap", domain, path); err != nil {
		return res, fmt.Errorf("launchctl bootstrap: %v: %s", err, strings.TrimSpace(string(out)))
	}
	res.Changed = true
	return res, nil
}

// ---- systemd ----

// SystemdUnits renders the service and the timer.
func SystemdUnits(s Spec) (service, timer string) {
	q := func(v string) string {
		return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`).Replace(v) + `"`
	}
	service = fmt.Sprintf(`[Unit]
Description=Squad Sweep

[Service]
Type=oneshot
Environment=SQUAD_HOME=%s
Environment=SQUAD_SWEEP_TRIGGER=scheduled
ExecStart=%s sweep
`, q(s.SquadHome), q(s.Exe))
	timer = fmt.Sprintf(`[Unit]
Description=Run a Squad Sweep every %d minutes

[Timer]
OnBootSec=2min
OnUnitActiveSec=%dmin
AccuracySec=15s

[Install]
WantedBy=timers.target
`, s.IntervalMinutes, s.IntervalMinutes)
	return
}

func installSystemd(ctx context.Context, s Spec, run Cmd) (Result, error) {
	dir := filepath.Join(s.Home, ".config", "systemd", "user")
	res := Result{Method: "systemd", Path: filepath.Join(dir, systemdUnit+".timer")}
	svc, tm := SystemdUnits(s)
	c1, err := writeIfChanged(filepath.Join(dir, systemdUnit+".service"), svc)
	if err != nil {
		return res, err
	}
	c2, err := writeIfChanged(res.Path, tm)
	if err != nil {
		return res, err
	}
	res.Changed = c1 || c2
	if res.Changed {
		if out, err := run(ctx, "", "systemctl", "--user", "daemon-reload"); err != nil {
			return res, fmt.Errorf("systemctl daemon-reload: %v: %s", err, strings.TrimSpace(string(out)))
		}
	}
	_, enabledErr := run(ctx, "", "systemctl", "--user", "is-enabled", systemdUnit+".timer")
	if res.Changed || enabledErr != nil {
		if out, err := run(ctx, "", "systemctl", "--user", "enable", "--now", systemdUnit+".timer"); err != nil {
			return res, fmt.Errorf("systemctl enable: %v: %s", err, strings.TrimSpace(string(out)))
		}
		if res.Changed {
			_, _ = run(ctx, "", "systemctl", "--user", "restart", systemdUnit+".timer")
		}
		res.Changed = true
	}
	return res, nil
}

// ---- cron ----

func shQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// CronLine renders the crontab entry, or an error if the interval cannot be
// expressed in cron.
func CronLine(s Spec) (string, error) {
	var when string
	switch n := s.IntervalMinutes; {
	case n < 60:
		when = fmt.Sprintf("*/%d * * * *", n)
	case n%60 == 0 && n <= 24*60:
		when = fmt.Sprintf("0 */%d * * *", n/60)
	default:
		return "", fmt.Errorf("cron cannot express every %d minutes; use a value below 60 or a whole number of hours", n)
	}
	return fmt.Sprintf("%s SQUAD_HOME=%s SQUAD_SWEEP_TRIGGER=scheduled %s sweep >> %s 2>&1", when, shQuote(s.SquadHome), shQuote(s.Exe),
		shQuote(filepath.Join(s.LogsDir, "sweep.log"))), nil
}

// mergeCron replaces (or appends) the managed block in a crontab.
func mergeCron(existing, line string) string {
	var out []string
	skipping := false
	for _, l := range strings.Split(strings.TrimRight(existing, "\n"), "\n") {
		switch {
		case l == cronBegin:
			skipping = true
		case l == cronEnd:
			skipping = false
		case !skipping && l != "":
			out = append(out, l)
		}
	}
	out = append(out, cronBegin, line, cronEnd)
	return strings.Join(out, "\n") + "\n"
}

func installCron(ctx context.Context, s Spec, run Cmd) (Result, error) {
	res := Result{Method: "cron"}
	line, err := CronLine(s)
	if err != nil {
		return res, err
	}
	// `crontab -l` fails when the user has no crontab yet. Any other failure
	// must stop us: writing over a crontab we could not read would destroy it.
	existing, err := run(ctx, "", "crontab", "-l")
	if err != nil {
		if !strings.HasPrefix(strings.TrimSpace(string(existing)), "no crontab") {
			return res, fmt.Errorf("crontab -l: %v: %s", err, strings.TrimSpace(string(existing)))
		}
		existing = nil
	}
	want := mergeCron(string(existing), line)
	if want == strings.TrimRight(string(existing), "\n")+"\n" {
		return res, nil
	}
	if out, err := run(ctx, want, "crontab", "-"); err != nil {
		return res, fmt.Errorf("crontab: %v: %s", err, strings.TrimSpace(string(out)))
	}
	res.Changed = true
	return res, nil
}

// ---- uninstall ----

// Removal says what Uninstall took away.
type Removal struct {
	Method string // launchd, systemd or cron
	Path   string // the file removed, if any
}

// Uninstall removes the job, whichever way Install put it there. It is
// idempotent: with nothing installed it removes nothing and returns no error.
// Only what squad created is touched; the rest of a crontab is left alone.
func Uninstall(ctx context.Context, goos, home string, uid int, run Cmd) ([]Removal, error) {
	if home == "" || !filepath.IsAbs(home) {
		return nil, errors.New("schedule: the home directory must be absolute")
	}
	switch goos {
	case "darwin":
		return uninstallLaunchd(ctx, home, uid, run)
	case "linux":
		var all []Removal
		if _, err := run(ctx, "", "systemctl", "--user", "--version"); err == nil {
			r, err := uninstallSystemd(ctx, home, run)
			if err != nil {
				return r, err
			}
			all = append(all, r...)
		}
		// Install falls back to cron, and a machine may have changed method.
		r, err := uninstallCron(ctx, run)
		return append(all, r...), err
	default:
		return uninstallCron(ctx, run)
	}
}

func removeFile(path string) (bool, error) {
	if err := os.Remove(path); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func uninstallLaunchd(ctx context.Context, home string, uid int, run Cmd) ([]Removal, error) {
	path := filepath.Join(home, "Library", "LaunchAgents", Label+".plist")
	target := "gui/" + strconv.Itoa(uid) + "/" + Label
	_, loadedErr := run(ctx, "", "launchctl", "print", target)
	if loadedErr == nil {
		if out, err := run(ctx, "", "launchctl", "bootout", target); err != nil {
			return nil, fmt.Errorf("launchctl bootout: %v: %s", err, strings.TrimSpace(string(out)))
		}
	}
	removed, err := removeFile(path)
	if err != nil {
		return nil, err
	}
	if !removed && loadedErr != nil {
		return nil, nil
	}
	return []Removal{{Method: "launchd", Path: path}}, nil
}

func uninstallSystemd(ctx context.Context, home string, run Cmd) ([]Removal, error) {
	dir := filepath.Join(home, ".config", "systemd", "user")
	timer := filepath.Join(dir, systemdUnit+".timer")
	service := filepath.Join(dir, systemdUnit+".service")
	_, enabledErr := run(ctx, "", "systemctl", "--user", "is-enabled", systemdUnit+".timer")
	if enabledErr == nil {
		_, _ = run(ctx, "", "systemctl", "--user", "disable", "--now", systemdUnit+".timer")
	}
	var got []Removal
	for _, p := range []string{timer, service} {
		ok, err := removeFile(p)
		if err != nil {
			return got, err
		}
		if ok {
			got = append(got, Removal{Method: "systemd", Path: p})
		}
	}
	if len(got) > 0 {
		if out, err := run(ctx, "", "systemctl", "--user", "daemon-reload"); err != nil {
			return got, fmt.Errorf("systemctl daemon-reload: %v: %s", err, strings.TrimSpace(string(out)))
		}
	} else if enabledErr == nil {
		got = append(got, Removal{Method: "systemd"})
	}
	return got, nil
}

// stripCron drops the managed block from a crontab and reports whether there
// was one.
func stripCron(existing string) (string, bool) {
	var out []string
	skipping, found := false, false
	for _, l := range strings.Split(strings.TrimRight(existing, "\n"), "\n") {
		switch {
		case l == cronBegin:
			skipping, found = true, true
		case l == cronEnd:
			skipping = false
		case !skipping:
			out = append(out, l)
		}
	}
	if !found {
		return existing, false
	}
	rest := strings.TrimSpace(strings.Join(out, "\n"))
	if rest == "" {
		return "", true
	}
	return strings.Join(out, "\n") + "\n", true
}

func uninstallCron(ctx context.Context, run Cmd) ([]Removal, error) {
	existing, err := run(ctx, "", "crontab", "-l")
	if err != nil {
		// No crontab, or no crontab command: nothing of ours to remove. Any
		// other failure must stop us rather than risk the user's entries.
		msg := strings.TrimSpace(string(existing))
		if strings.HasPrefix(msg, "no crontab") || errors.Is(err, exec.ErrNotFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("crontab -l: %v: %s", err, msg)
	}
	rest, found := stripCron(string(existing))
	if !found {
		return nil, nil
	}
	if rest == "" {
		if out, err := run(ctx, "", "crontab", "-r"); err != nil {
			return nil, fmt.Errorf("crontab -r: %v: %s", err, strings.TrimSpace(string(out)))
		}
	} else if out, err := run(ctx, rest, "crontab", "-"); err != nil {
		return nil, fmt.Errorf("crontab: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return []Removal{{Method: "cron"}}, nil
}
