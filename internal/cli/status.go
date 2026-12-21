package cli

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/config"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/hub"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/runner"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/schedule"
)

const needsHumanShow = 10

// runStatus is `squad status`: last Sweep, schedule, and Needs Human.
func runStatus(ctx context.Context, e *Env, args []string) error {
	fs := newFlagSet("status", e)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return usageErr("takes no arguments")
	}
	p, err := e.Paths()
	if err != nil {
		return err
	}
	now := e.now()
	host, hostExists, err := config.Load(p.ConfigFile)
	if err != nil {
		return err
	}

	fmt.Fprintln(e.Stdout, "Last Sweep")
	var store *hub.Store
	historyReadable := true
	dbExists := false
	if _, err := os.Stat(p.HubDB); err == nil {
		dbExists = true
		store, err = hub.OpenReadOnly(p.HubDB)
		if err != nil {
			historyReadable = false
			fmt.Fprintf(e.Stdout, "  Hub database: cannot read %s: %v\n", p.HubDB, err)
		} else {
			defer store.Close()
		}
	} else if os.IsNotExist(err) {
		fmt.Fprintln(e.Stdout, "  none recorded (no Hub database yet)")
	} else {
		historyReadable = false
		fmt.Fprintf(e.Stdout, "  Hub database: %v\n", err)
	}

	var latest *hub.SweepRow
	if store != nil {
		latest, err = store.LatestSweep()
		if err != nil {
			return err
		}
		if latest == nil {
			fmt.Fprintln(e.Stdout, "  none recorded")
		} else {
			fmt.Fprintf(e.Stdout, "  started: %s (%s ago)\n", fmtUTC(latest.Started), age(now, latest.Started))
			status := latest.Status
			if latest.Status == "running" && latest.LeaseExpiresAt > 0 && now.Unix() > latest.LeaseExpiresAt {
				status = "running (lease expired)"
			}
			fmt.Fprintf(e.Stdout, "  status: %s\n", status)
			fmt.Fprintf(e.Stdout, "  trigger: %s\n", latest.StartedBy)
			if latest.Finished > 0 {
				fmt.Fprintf(e.Stdout, "  duration: %s\n", time.Duration(latest.Finished-latest.Started)*time.Second)
			}
		}
	}

	attempt, aerr := runner.ReadLastAttempt(p.LastSweepFile)
	if aerr != nil {
		fmt.Fprintf(e.Stdout, "\nLast attempt\n  cannot read %s: %v\n", p.LastSweepFile, aerr)
	} else if attempt != nil {
		fmt.Fprintln(e.Stdout, "\nLast attempt")
		fmt.Fprintf(e.Stdout, "  started: %s (%s ago)\n", fmtUTC(attempt.StartedAt), age(now, attempt.StartedAt))
		fmt.Fprintf(e.Stdout, "  trigger: %s\n", attempt.Trigger)
		fmt.Fprintf(e.Stdout, "  outcome: %s\n", attempt.Outcome)
		if attempt.Detail != "" {
			fmt.Fprintf(e.Stdout, "  detail: %s\n", oneLineStatus(attempt.Detail))
		}
		inProgress := attemptInProgress(attempt, host.Schedule.IntervalMinutes, now)
		if latest != nil && attempt.StartedAt >= latest.Started && attempt.Outcome != runner.AttemptFinished && !inProgress {
			fmt.Fprintln(e.Stdout, "  note: the last attempt did not record a Sweep")
		} else if latest == nil && attempt.Outcome != runner.AttemptFinished && !inProgress {
			fmt.Fprintln(e.Stdout, "  note: the last attempt did not record a Sweep")
		}
	}

	fmt.Fprintln(e.Stdout, "\nSchedule")
	if !hostExists {
		fmt.Fprintln(e.Stdout, "  host config: missing (run `squad init`)")
	}
	fmt.Fprintf(e.Stdout, "  interval: every %d minutes\n", host.Schedule.IntervalMinutes)

	goos := e.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	uid := e.UID
	if uid == 0 && goos == runtime.GOOS {
		uid = os.Getuid()
	}
	home, herr := e.UserHome()
	cmd := e.ScheduleCmd
	if cmd == nil {
		cmd = schedule.OSCmd
	}
	var job schedule.Job
	var inspectErr error
	if herr != nil {
		inspectErr = herr
		fmt.Fprintf(e.Stdout, "  job: cannot find the home directory: %v\n", herr)
	} else {
		job, inspectErr = schedule.Inspect(ctx, goos, home, uid, cmd)
		if inspectErr != nil {
			fmt.Fprintf(e.Stdout, "  job: %v\n", inspectErr)
		} else {
			printJob(e, job, host.Schedule.IntervalMinutes)
		}
	}

	paused := false
	pauseKnown := true
	if store != nil {
		paused, err = store.Paused()
		if err != nil {
			return err
		}
	} else if dbExists || !historyReadable {
		pauseKnown = false
	}
	switch {
	case !pauseKnown:
		fmt.Fprintln(e.Stdout, "  Hub pause: unknown")
	case paused:
		fmt.Fprintln(e.Stdout, "  Hub pause: paused")
	default:
		fmt.Fprintln(e.Stdout, "  Hub pause: not paused")
	}

	problems := scheduleProblems(job, inspectErr, host.Schedule.IntervalMinutes, pauseKnown, paused, historyReadable, latest, attempt, now)
	if len(problems) == 0 && inspectErr == nil && job.Installed {
		fmt.Fprintln(e.Stdout, "  working: yes")
	} else {
		fmt.Fprintln(e.Stdout, "  working: no")
		for _, pbl := range problems {
			fmt.Fprintf(e.Stdout, "  - %s\n", pbl)
		}
	}

	fmt.Fprintln(e.Stdout, "\nNeeds Human")
	if store == nil {
		if !historyReadable {
			fmt.Fprintln(e.Stdout, "  unknown (Hub database cannot be read)")
		} else {
			fmt.Fprintln(e.Stdout, "  unknown (no Hub database)")
		}
		return nil
	}
	items, err := store.NeedsHuman()
	if err != nil {
		return err
	}
	if len(items) == 0 {
		fmt.Fprintln(e.Stdout, "  none")
		return nil
	}
	fmt.Fprintf(e.Stdout, "  %d\n", len(items))
	show := items
	if len(show) > needsHumanShow {
		show = show[:needsHumanShow]
	}
	for _, it := range show {
		reason := it.Reason
		if reason == "" {
			reason = "(no reason recorded)"
		}
		fmt.Fprintf(e.Stdout, "  %s  %s  %s\n", it.Ticket, it.Source, reason)
	}
	if extra := len(items) - len(show); extra > 0 {
		fmt.Fprintf(e.Stdout, "  and %d more\n", extra)
	}
	return nil
}

func printJob(e *Env, job schedule.Job, wantInterval int) {
	if job.Method != "" {
		fmt.Fprintf(e.Stdout, "  method: %s\n", job.Method)
	}
	switch {
	case !job.Installed:
		if job.Detail != "" {
			fmt.Fprintf(e.Stdout, "  job: %s\n", job.Detail)
		} else {
			fmt.Fprintln(e.Stdout, "  job: not installed")
		}
	case !job.Loaded:
		fmt.Fprintf(e.Stdout, "  job: installed, not loaded")
		if job.Detail != "" {
			fmt.Fprintf(e.Stdout, " (%s)", job.Detail)
		}
		fmt.Fprintln(e.Stdout)
	default:
		fmt.Fprintln(e.Stdout, "  job: loaded")
	}
	if job.Installed && job.IntervalMinutes > 0 {
		fmt.Fprintf(e.Stdout, "  job interval: every %d minutes\n", job.IntervalMinutes)
		if job.IntervalMinutes != wantInterval {
			fmt.Fprintf(e.Stdout, "  job interval does not match host config (%d minutes)\n", wantInterval)
		}
	} else if job.Installed {
		fmt.Fprintln(e.Stdout, "  job interval: cannot be read")
	}
	if job.Installed && !job.HasTriggerMarker {
		fmt.Fprintln(e.Stdout, "  trigger marker: missing; re-run `squad init` so scheduled Sweeps are recorded as scheduled")
	} else if job.Installed {
		fmt.Fprintln(e.Stdout, "  trigger marker: present")
	}
}

func scheduleProblems(job schedule.Job, inspectErr error, interval int, pauseKnown, paused, historyReadable bool, latest *hub.SweepRow, attempt *runner.LastAttempt, now time.Time) []string {
	var out []string
	if inspectErr != nil {
		out = append(out, "the schedule could not be inspected: "+inspectErr.Error())
	} else if !job.Installed {
		out = append(out, "the schedule is not installed")
	} else if !job.Loaded {
		if job.Detail != "" {
			out = append(out, job.Detail)
		} else {
			out = append(out, "the schedule is installed but not loaded")
		}
	}
	if inspectErr == nil && job.Installed && job.IntervalMinutes == 0 {
		out = append(out, "the job interval cannot be read")
	} else if inspectErr == nil && job.Installed && job.IntervalMinutes != interval {
		out = append(out, fmt.Sprintf("the job interval is %d minutes and host config is %d minutes", job.IntervalMinutes, interval))
	}
	if !pauseKnown {
		out = append(out, "the Hub pause state is unknown")
	} else if paused {
		out = append(out, "the Hub is paused")
	}
	if !historyReadable {
		out = append(out, "Hub history cannot be read")
	}
	window := scheduleWindow(interval)
	inProgress := attemptInProgress(attempt, interval, now)
	switch {
	case !historyReadable:
		// Freshness needs the Hub row; the unreadable-history problem already covers this.
	case latest == nil && !inProgress:
		out = append(out, "no Sweep has run yet")
	case latest != nil && now.Unix()-latest.Started > int64(window/time.Second):
		out = append(out, fmt.Sprintf("the last Sweep started more than %s ago", window))
	}
	if attempt != nil && attempt.Trigger == "scheduled" && attempt.Outcome != runner.AttemptFinished && !inProgress {
		if latest == nil || attempt.StartedAt >= latest.Started {
			detail := attempt.Detail
			if detail == "" {
				detail = attempt.Outcome
			}
			out = append(out, "the last scheduled attempt did not record a Sweep: "+oneLineStatus(detail))
		}
	}
	return out
}

// attemptInProgress is true while a last attempt is still marked started and
// younger than the schedule window. A killed Sweep leaves started behind, and
// after that window it is an attempt that did not record a Sweep.
func attemptInProgress(attempt *runner.LastAttempt, intervalMinutes int, now time.Time) bool {
	if attempt == nil || attempt.Outcome != runner.AttemptStarted {
		return false
	}
	return now.Unix()-attempt.StartedAt <= int64(scheduleWindow(intervalMinutes)/time.Second)
}

// scheduleWindow is the last interval plus slack: one extra interval, or 2
// minutes, whichever is larger.
func scheduleWindow(intervalMinutes int) time.Duration {
	if intervalMinutes < 1 {
		intervalMinutes = 1
	}
	slack := intervalMinutes
	if slack < 2 {
		slack = 2
	}
	return time.Duration(intervalMinutes+slack) * time.Minute
}

func fmtUTC(unix int64) string {
	if unix <= 0 {
		return "-"
	}
	return time.Unix(unix, 0).UTC().Format("2006-01-02 15:04:05") + " UTC"
}

func age(now time.Time, unix int64) string {
	if unix <= 0 {
		return "-"
	}
	d := now.Sub(time.Unix(unix, 0)).Truncate(time.Second)
	if d < 0 {
		d = 0
	}
	return d.String()
}

func oneLineStatus(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 200 {
		s = s[:200] + "…"
	}
	return s
}
