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

// runUninstall is `squad uninstall`: it undoes `squad init` on this machine.
// It removes the scheduled job and the squad binary. With --purge it also
// removes the squad home, which holds the config, the Hub database and the
// secrets. Nothing on GitHub is touched. It asks first unless given --yes, and
// the binary goes last so a failure earlier leaves squad able to retry.
func runUninstall(ctx context.Context, e *Env, args []string) error {
	var purge, keepBinary, yes bool
	fs := newFlagSet("uninstall", e)
	fs.BoolVar(&purge, "purge", false, "also delete the squad home: config, Hub database, logs and secrets")
	fs.BoolVar(&keepBinary, "keep-binary", false, "leave the squad binary in place")
	fs.BoolVar(&yes, "yes", false, "do not ask for confirmation (required without a terminal)")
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

	var exe string
	if !keepBinary {
		if exe, err = binaryToRemove(e); err != nil {
			return err
		}
	}
	if purge {
		if err := checkPurgeable(p, userHome); err != nil {
			return err
		}
	}

	say := func(format string, a ...any) { fmt.Fprintf(e.Stdout, format+"\n", a...) }
	say("This will remove:")
	say("  - the scheduled Sweep job (launchd, systemd timer or cron entry, whichever is installed)")
	if exe != "" {
		say("  - the squad binary: %s", exe)
	}
	if purge {
		say("  - the squad home, including secrets and the Hub database: %s", p.Root)
		say("    (stop `squad hub serve` first; this cannot be undone)")
	} else {
		say("  The squad home %s is kept; add --purge to delete it.", p.Root)
	}
	say("Nothing on GitHub is changed.")

	if !yes {
		if e.IsTerminal == nil || !e.IsTerminal() {
			return errors.New("not a terminal: pass --yes to confirm")
		}
		fmt.Fprintf(e.Stdout, "Go ahead? [y/N] %s: ", navHint)
		ans, _ := bufio.NewReader(e.Stdin).ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(ans)); a != "y" && a != "yes" {
			say("Nothing was changed.")
			return nil
		}
	}

	removed, err := schedule.Uninstall(ctx, goos, userHome, uid, run)
	if err != nil {
		return fmt.Errorf("remove the schedule: %w", err)
	}
	if len(removed) == 0 {
		say("  [unchanged] Schedule: none installed")
	}
	for _, r := range removed {
		if r.Path != "" {
			say("  [done] Schedule (%s): removed %s", r.Method, r.Path)
		} else {
			say("  [done] Schedule (%s): removed", r.Method)
		}
	}

	if purge {
		if _, err := os.Lstat(p.Root); os.IsNotExist(err) {
			say("  [unchanged] Squad home: %s does not exist", p.Root)
		} else if err := os.RemoveAll(p.Root); err != nil {
			return fmt.Errorf("remove the squad home: %w", err)
		} else {
			say("  [done] Squad home: removed %s", p.Root)
		}
	}

	if exe != "" {
		if err := os.Remove(exe); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove the binary: %w", err)
		}
		say("  [done] Binary: removed %s", exe)
	}
	say("Uninstalled.")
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
