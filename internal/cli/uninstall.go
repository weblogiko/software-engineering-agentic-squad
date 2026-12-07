package cli

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/config"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/schedule"
)

// uninstallPlan is what the user chose to remove.
type uninstallPlan struct {
	schedule bool
	purge    bool
	binary   string // path to delete, or "" to keep it
}

// runUninstall is `squad uninstall`: it undoes `squad init` on this machine.
// On a terminal it is a short wizard that asks whether to remove the scheduled
// job, whether to keep or delete the data, and whether to delete the binary.
// For scripts, --yes takes the answers from flags: it removes the schedule and
// the binary, and with --purge also the squad home (config, Hub database, logs
// and secrets). Nothing on GitHub is touched. The binary goes last so a failure
// earlier leaves squad able to retry.
func runUninstall(ctx context.Context, e *Env, args []string) error {
	var purge, keepBinary, yes bool
	fs := newFlagSet("uninstall", e)
	fs.BoolVar(&purge, "purge", false, "delete the squad home too: config, Hub database, logs and secrets")
	fs.BoolVar(&keepBinary, "keep-binary", false, "leave the squad binary in place")
	fs.BoolVar(&yes, "yes", false, "do not ask anything; take the answers from the flags (for scripts)")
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
	userHome, err := e.UserHome()
	if err != nil {
		return err
	}
	wizard := !yes && e.IsTerminal != nil && e.IsTerminal()
	if !wizard && !yes {
		return usageErr("squad uninstall is a guided removal and needs a terminal. To run it from a script, pass --yes (with --purge and --keep-binary as wanted)")
	}
	u := &initUI{e: e, in: bufio.NewReader(e.Stdin)}

	var plan uninstallPlan
	if wizard {
		exe, exeErr := binaryToRemove(e)
		plan, err = uninstallWizard(u, p, userHome, purge, keepBinary, exe, exeErr)
		if errors.Is(err, errQuit) {
			u.say("")
			u.say("Okay, stopped. Nothing was changed.")
			return nil
		}
		if err != nil {
			return err
		}
		if !plan.schedule && !plan.purge && plan.binary == "" {
			u.say("")
			u.say("Nothing to remove. Nothing was changed.")
			return nil
		}
	} else {
		plan.schedule, plan.purge = true, purge
		if !keepBinary {
			if plan.binary, err = binaryToRemove(e); err != nil {
				return err
			}
		}
		if purge {
			if err := checkPurgeable(p, userHome); err != nil {
				return err
			}
		}
	}
	return applyUninstall(ctx, e, u, p, userHome, plan)
}

const uninstallSteps = 4

func (u *initUI) uninstallStep(n int, title string) {
	u.say("")
	u.say("── Step %d of %d: %s ──", n, uninstallSteps, title)
	u.say("(type back to return to the previous step, or quit to stop)")
	u.say("")
}

// uninstallWizard asks what to remove. It changes nothing: the caller applies
// the returned plan. Flags only suggest the first answer.
func uninstallWizard(u *initUI, p config.Paths, userHome string, purgeFlag, keepBinaryFlag bool, exe string, exeErr error) (uninstallPlan, error) {
	u.say("This will take squad off this machine, step by step.")
	u.say("")
	u.say("Some promises:")
	u.say("  - Nothing is changed until you confirm at the end.")
	u.say("  - Nothing on GitHub is touched. The board columns `squad init` added stay.")
	u.say("  - Type back at any question to return to the previous step; your answers are kept.")
	u.say("  - Type quit at any question to stop. Nothing is changed if you do (Ctrl-C works too).")

	plan := uninstallPlan{schedule: true, binary: exe}
	purgeErr := checkPurgeable(p, userHome)
	purgeDef, binaryDef := purgeFlag, !keepBinaryFlag
	steps := []func() error{
		func() error { // 1. the data
			u.uninstallStep(1, "Your data")
			u.say("The squad home holds your configuration, the Hub database and users, the logs")
			u.say("and your secrets (the GitHub token): %s", p.Root)
			u.say("")
			if purgeErr != nil {
				u.say("It will be kept: %v.", purgeErr)
				plan.purge = false
				return nil
			}
			u.say("Keep it if you may set squad up again: `squad init` will find your answers.")
			u.say("Removing it cannot be undone.")
			u.say("")
			def := "keep"
			if purgeDef {
				def = "remove"
			}
			for {
				ans, err := u.line(fmt.Sprintf("Keep the data in %s, or remove it? (keep/remove)", p.Root), def)
				if err != nil {
					return err
				}
				switch strings.ToLower(ans) {
				case "keep", "k":
					plan.purge, purgeDef = false, false
					return nil
				case "remove", "r":
					plan.purge, purgeDef = true, true
					return nil
				}
				u.say("Please answer keep or remove (or back, or quit).")
			}
		},
		func() error { // 1. the schedule
			u.uninstallStep(2, "Scheduled job")
			u.say("`squad init` installed a job that runs `squad sweep` on a timer (a launchd agent,")
			u.say("a systemd timer or a cron entry, whichever your system uses). Removing it stops")
			u.say("all Sweeps. Other entries in your crontab are left alone.")
			u.say("")
			ok, err := u.yesNo("Remove the scheduled job?", true)
			if err != nil {
				return err
			}
			plan.schedule = ok
			if !ok {
				u.say("The job will stay, so the binary stays too: the job runs it.")
			}
			return nil
		},
		func() error { // 3. the binary
			u.uninstallStep(3, "The squad program")
			switch {
			case !plan.schedule:
				u.say("Kept, because the scheduled job still runs it.")
				plan.binary = ""
				return nil
			case exeErr != nil:
				u.say("It will be kept: %v.", exeErr)
				plan.binary = ""
				return nil
			}
			u.say("The program you are running now is %s.", exe)
			u.say("")
			ok, err := u.yesNo("Delete it?", binaryDef)
			if err != nil {
				return err
			}
			binaryDef = ok
			plan.binary = ""
			if ok {
				plan.binary = exe
			}
			return nil
		},
		func() error { // 4. review
			u.uninstallStep(4, "Review")
			u.say("About to:")
			if plan.schedule {
				u.say("  - remove the scheduled job")
			} else {
				u.say("  - keep the scheduled job")
			}
			if plan.purge {
				u.say("  - DELETE the squad home, with secrets and the Hub database: %s", p.Root)
				u.say("    (stop `squad hub serve` first)")
			} else {
				u.say("  - keep the squad home: %s", p.Root)
			}
			if plan.binary != "" {
				u.say("  - delete the squad program: %s", plan.binary)
			} else {
				u.say("  - keep the squad program")
			}
			u.say("")
			ok, err := u.yesNo("Apply these changes?", !plan.purge)
			if err != nil {
				return err
			}
			if !ok {
				plan = uninstallPlan{}
				u.say("Nothing was changed.")
			}
			return nil
		},
	}
	for i := 0; i < len(steps); {
		err := steps[i]()
		switch {
		case err == nil:
			i++
		case errors.Is(err, errBack):
			if i == 0 {
				u.say("")
				u.say("This is the first question, so there is nothing to go back to.")
			} else {
				i--
			}
		default:
			return uninstallPlan{}, err
		}
	}
	return plan, nil
}

// applyUninstall carries out the plan: schedule first, data next, binary last.
func applyUninstall(ctx context.Context, e *Env, u *initUI, p config.Paths, userHome string, plan uninstallPlan) error {
	u.say("")
	goos := e.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	uid := e.UID
	if uid == 0 && goos == runtime.GOOS {
		uid = os.Getuid()
	}
	run := e.ScheduleCmd
	if run == nil {
		run = schedule.OSCmd
	}
	if plan.schedule {
		removed, err := schedule.Uninstall(ctx, goos, userHome, uid, run)
		if err != nil {
			return fmt.Errorf("remove the schedule: %w", err)
		}
		if len(removed) == 0 {
			u.say("  [unchanged] Schedule: none installed")
		}
		for _, r := range removed {
			if r.Path != "" {
				u.say("  [done] Schedule (%s): removed %s", r.Method, r.Path)
			} else {
				u.say("  [done] Schedule (%s): removed", r.Method)
			}
		}
	}
	if plan.purge {
		if _, err := os.Lstat(p.Root); os.IsNotExist(err) {
			u.say("  [unchanged] Squad home: %s does not exist", p.Root)
		} else if err := os.RemoveAll(p.Root); err != nil {
			return fmt.Errorf("remove the squad home: %w", err)
		} else {
			u.say("  [done] Squad home: removed %s", p.Root)
		}
	}
	if !plan.purge {
		u.say("  [kept] Squad home: %s", p.Root)
	}
	if plan.binary != "" {
		if err := os.Remove(plan.binary); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove the binary: %w", err)
		}
		u.say("  [done] Binary: removed %s", plan.binary)
	}
	u.say("Done.")
	return nil
}

// binaryToRemove returns the real path of the running squad binary. It refuses
// anything not named squad, so an unexpected launcher is never deleted.
func binaryToRemove(e *Env) (string, error) {
	var exe string
	var err error
	if e.Executable != nil {
		exe, err = e.Executable()
	} else {
		exe, err = os.Executable()
	}
	if err != nil {
		return "", fmt.Errorf("find the squad binary: %w", err)
	}
	if r, err := filepath.EvalSymlinks(exe); err == nil {
		exe = r
	}
	if b := filepath.Base(exe); b != "squad" {
		return "", fmt.Errorf("the running binary is %q, not squad: remove it yourself or pass --keep-binary", exe)
	}
	return exe, nil
}

// checkPurgeable stops --purge from deleting something that is not a squad
// home, for example when SQUAD_HOME points at a project or at the home folder.
func checkPurgeable(p config.Paths, userHome string) error {
	root := filepath.Clean(p.Root)
	if root == string(filepath.Separator) || root == filepath.Clean(userHome) || filepath.Dir(root) == root {
		return fmt.Errorf("refusing to delete %s: it is not a squad home", root)
	}
	if _, err := os.Lstat(root); os.IsNotExist(err) {
		return nil
	}
	for _, f := range []string{p.ConfigFile, p.SecretsDir, p.DataDir} {
		if _, err := os.Lstat(f); err == nil {
			return nil
		}
	}
	return fmt.Errorf("refusing to delete %s: it has no config.json, secrets or data folder, so it does not look like a squad home", root)
}
