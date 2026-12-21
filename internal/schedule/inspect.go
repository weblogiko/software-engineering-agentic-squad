package schedule

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Job is the Sweep schedule as it sits on this machine. Inspect never writes.
type Job struct {
	Method           string // launchd, systemd, cron, or empty if none
	Installed        bool
	Loaded           bool
	IntervalMinutes  int
	HasTriggerMarker bool
	Detail           string
}

// Inspect reports whether the OS job is installed and loaded, the interval it
// would fire at, and whether it sets SQUAD_SWEEP_TRIGGER. It uses the same
// method choice as Install: launchd on macOS, systemd on Linux when present,
// otherwise cron.
func Inspect(ctx context.Context, goos, home string, uid int, run Cmd) (Job, error) {
	if home == "" || !filepath.IsAbs(home) {
		return Job{}, errHome
	}
	switch goos {
	case "darwin":
		return inspectLaunchd(ctx, home, uid, run)
	case "linux":
		if _, err := run(ctx, "", "systemctl", "--user", "--version"); err == nil {
			job, err := inspectSystemd(ctx, home, run)
			if err != nil {
				return job, err
			}
			if job.Installed {
				return job, nil
			}
			// Install falls back to cron, and a machine may have changed method.
			cronJob, cronErr := inspectCron(ctx, run)
			if cronErr != nil {
				return cronJob, cronErr
			}
			if cronJob.Installed {
				return cronJob, nil
			}
			return job, nil
		}
		return inspectCron(ctx, run)
	default:
		return inspectCron(ctx, run)
	}
}

var errHome = errString("schedule: the home directory must be absolute")

type errString string

func (e errString) Error() string { return string(e) }

func inspectLaunchd(ctx context.Context, home string, uid int, run Cmd) (Job, error) {
	path := filepath.Join(home, "Library", "LaunchAgents", Label+".plist")
	j := Job{Method: "launchd"}
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			j.Detail = "the launchd agent is not installed"
			return j, nil
		}
		return j, err
	}
	j.Installed = true
	text := string(b)
	j.HasTriggerMarker = strings.Contains(text, "SQUAD_SWEEP_TRIGGER")
	if n, ok := plistInt(text, "StartInterval"); ok && n >= 60 {
		j.IntervalMinutes = n / 60
	}
	_, loadedErr := run(ctx, "", "launchctl", "print", "gui/"+strconv.Itoa(uid)+"/"+Label)
	j.Loaded = loadedErr == nil
	if !j.Loaded {
		j.Detail = "the launchd agent is installed but not loaded"
	}
	return j, nil
}

func inspectSystemd(ctx context.Context, home string, run Cmd) (Job, error) {
	dir := filepath.Join(home, ".config", "systemd", "user")
	timer := filepath.Join(dir, systemdUnit+".timer")
	service := filepath.Join(dir, systemdUnit+".service")
	j := Job{Method: "systemd"}
	tb, err := os.ReadFile(timer)
	if err != nil {
		if os.IsNotExist(err) {
			j.Detail = "the systemd timer is not installed"
			return j, nil
		}
		return j, err
	}
	j.Installed = true
	if n, ok := systemdMinutes(string(tb)); ok {
		j.IntervalMinutes = n
	}
	sb, err := os.ReadFile(service)
	if err != nil {
		if os.IsNotExist(err) {
			j.Loaded = false
			j.Detail = "the systemd service file is missing"
			return j, nil
		}
		return j, err
	}
	j.HasTriggerMarker = strings.Contains(string(sb), "SQUAD_SWEEP_TRIGGER")
	_, enabledErr := run(ctx, "", "systemctl", "--user", "is-enabled", systemdUnit+".timer")
	_, activeErr := run(ctx, "", "systemctl", "--user", "is-active", systemdUnit+".timer")
	j.Loaded = enabledErr == nil && activeErr == nil
	if !j.Loaded {
		j.Detail = "the systemd timer is installed but not enabled and active"
	}
	return j, nil
}

func inspectCron(ctx context.Context, run Cmd) (Job, error) {
	j := Job{Method: "cron"}
	existing, err := run(ctx, "", "crontab", "-l")
	if err != nil {
		msg := strings.TrimSpace(string(existing))
		if strings.HasPrefix(msg, "no crontab") {
			j.Detail = "the cron job is not installed"
			return j, nil
		}
		return j, err
	}
	block, found := cronBlock(string(existing))
	if !found {
		j.Detail = "the cron job is not installed"
		return j, nil
	}
	j.Installed = true
	j.Loaded = true // cron has no separate load step
	j.HasTriggerMarker = strings.Contains(block, "SQUAD_SWEEP_TRIGGER")
	if n, ok := cronMinutes(block); ok {
		j.IntervalMinutes = n
	}
	return j, nil
}

func cronBlock(existing string) (string, bool) {
	var lines []string
	in, found := false, false
	for _, l := range strings.Split(existing, "\n") {
		switch l {
		case cronBegin:
			in, found = true, true
		case cronEnd:
			in = false
		default:
			if in {
				lines = append(lines, l)
			}
		}
	}
	return strings.Join(lines, "\n"), found
}

var (
	plistIntRE     = regexp.MustCompile(`<key>StartInterval</key>\s*<integer>([0-9]+)</integer>`)
	systemdMinRE   = regexp.MustCompile(`OnUnitActiveSec=([0-9]+)min`)
	cronEveryMinRE = regexp.MustCompile(`^\*/([0-9]+) \* \* \* \*`)
	cronEveryHrRE  = regexp.MustCompile(`^0 \*/([0-9]+) \* \* \*`)
)

func plistInt(text, key string) (int, bool) {
	if key != "StartInterval" {
		return 0, false
	}
	m := plistIntRE.FindStringSubmatch(text)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	return n, err == nil
}

func systemdMinutes(text string) (int, bool) {
	m := systemdMinRE.FindStringSubmatch(text)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	return n, err == nil
}

func cronMinutes(block string) (int, bool) {
	for _, l := range strings.Split(block, "\n") {
		l = strings.TrimSpace(l)
		if m := cronEveryMinRE.FindStringSubmatch(l); m != nil {
			n, err := strconv.Atoi(m[1])
			return n, err == nil
		}
		if m := cronEveryHrRE.FindStringSubmatch(l); m != nil {
			n, err := strconv.Atoi(m[1])
			return n * 60, err == nil
		}
	}
	return 0, false
}
