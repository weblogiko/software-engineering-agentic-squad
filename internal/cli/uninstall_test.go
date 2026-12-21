package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// uninstallEnv fakes the machine: a squad home, a binary and a user home, with
// every scheduler command recorded and answered with success.
func uninstallEnv(t *testing.T, stdin string, terminal bool) (e *Env, out *strings.Builder, home, exe string, cmds *[]string) {
	t.Helper()
	home = homeDir(t)
	if err := os.WriteFile(filepath.Join(home, "config.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, "secrets"), 0o700); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	exe = filepath.Join(bin, "squad")
	if err := os.WriteFile(exe, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	userHome := t.TempDir()
	te, o, _ := testEnv(home)
	te.Stdin = strings.NewReader(stdin)
	te.IsTerminal = func() bool { return terminal }
	if terminal {
		te.Prompt = &scriptPrompter{e: te}
	}
	te.UserHome = func() (string, error) { return userHome, nil }
	te.GOOS = "darwin"
	te.UID = 501
	te.Executable = func() (string, error) { return exe, nil }
	var calls []string
	te.ScheduleCmd = func(_ context.Context, _ string, name string, args ...string) ([]byte, error) {
		calls = append(calls, name+" "+strings.Join(args, " "))
		return nil, nil
	}
	sb := &strings.Builder{}
	te.Stdout = sb
	_ = o
	return te, sb, home, exe, &calls
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func TestUninstallRemovesScheduleAndBinaryButKeepsHome(t *testing.T) {
	e, out, home, exe, cmds := uninstallEnv(t, "", false)
	if c := Run(context.Background(), []string{"uninstall", "--yes"}, e); c != 0 {
		t.Fatalf("code %d: %s", c, out)
	}
	if exists(exe) {
		t.Error("binary still there")
	}
	if !exists(filepath.Join(home, "config.json")) {
		t.Error("squad home was deleted without --purge")
	}
	if len(*cmds) == 0 || !strings.Contains(strings.Join(*cmds, "\n"), "launchctl bootout") {
		t.Errorf("schedule not removed: %v", *cmds)
	}
	if !strings.Contains(out.String(), "[kept] Squad home") {
		t.Errorf("should say the home was kept: %s", out)
	}
}

func TestUninstallPurgeAndKeepBinary(t *testing.T) {
	e, out, home, exe, _ := uninstallEnv(t, "", false)
	if c := Run(context.Background(), []string{"uninstall", "--yes", "--purge", "--keep-binary"}, e); c != 0 {
		t.Fatalf("code %d: %s", c, out)
	}
	if exists(home) {
		t.Error("squad home still there")
	}
	if !exists(exe) {
		t.Error("binary removed despite --keep-binary")
	}
}

func TestUninstallNeedsYesWithoutTerminal(t *testing.T) {
	e, _, home, exe, cmds := uninstallEnv(t, "", false)
	if c := Run(context.Background(), []string{"uninstall"}, e); c != 2 {
		t.Fatalf("code %d", c)
	}
	if !exists(exe) || !exists(home) || len(*cmds) != 0 {
		t.Error("changed something without confirmation")
	}
}

func TestUninstallWizardKeepData(t *testing.T) {
	// data: keep, schedule yes, delete binary yes, apply yes.
	e, out, home, exe, cmds := uninstallEnv(t, "keep\ny\ny\ny\n", true)
	if c := Run(context.Background(), []string{"uninstall"}, e); c != 0 {
		t.Fatalf("code %d: %s", c, out)
	}
	if exists(exe) || !exists(home) || !strings.Contains(strings.Join(*cmds, "\n"), "launchctl bootout") {
		t.Errorf("exe %v home %v cmds %v\n%s", exists(exe), exists(home), *cmds, out)
	}
	for _, want := range []string{"Step 1 of 4", "Step 4 of 4", "Your data", "Keep the data in " + home + ", or remove it?"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q", want)
		}
	}
	if !strings.Contains(out.String(), "b back · q quit") {
		t.Errorf("select questions should show the back/quit keys: %s", out)
	}
}

func TestUninstallWizardPurge(t *testing.T) {
	// --purge only changes the default of the data question, which is still asked.
	e, out, home, exe, _ := uninstallEnv(t, "\n\n\ny\n", true)
	if c := Run(context.Background(), []string{"uninstall", "--purge"}, e); c != 0 {
		t.Fatalf("code %d: %s", c, out)
	}
	if exists(home) || exists(exe) {
		t.Errorf("home %v exe %v", exists(home), exists(exe))
	}
}

func TestUninstallWizardKeepScheduleKeepsBinary(t *testing.T) {
	// data: remove, schedule no, (binary step is skipped), apply yes.
	e, out, home, exe, cmds := uninstallEnv(t, "remove\nn\ny\n", true)
	if c := Run(context.Background(), []string{"uninstall"}, e); c != 0 {
		t.Fatalf("code %d: %s", c, out)
	}
	if !exists(exe) || exists(home) || len(*cmds) != 0 {
		t.Errorf("exe %v home %v cmds %v", exists(exe), exists(home), *cmds)
	}
}

func TestUninstallWizardBackQuitAndDecline(t *testing.T) {
	for name, in := range map[string]string{
		"decline at review": "keep\ny\ny\nn\n",
		"quit at once":      "quit\n",
		"quit later":        "keep\ny\nquit\n",
	} {
		e, out, home, exe, cmds := uninstallEnv(t, in, true)
		if c := Run(context.Background(), []string{"uninstall"}, e); c != 0 {
			t.Fatalf("%s: code %d", name, c)
		}
		if !exists(exe) || !exists(home) || len(*cmds) != 0 || !strings.Contains(out.String(), "Nothing was changed") {
			t.Errorf("%s: changed something: %s", name, out)
		}
	}
	// back from step 2 returns to step 1.
	e, out, home, exe, _ := uninstallEnv(t, "keep\nback\nkeep\ny\ny\ny\n", true)
	if c := Run(context.Background(), []string{"uninstall"}, e); c != 0 || exists(exe) || !exists(home) {
		t.Fatalf("code %d exe %v home %v\n%s", c, exists(exe), exists(home), out)
	}
	if strings.Count(out.String(), "Step 1 of 4") != 2 {
		t.Errorf("step 1 should be shown twice:\n%s", out)
	}
}

func TestUninstallRefusesToDeleteWhatIsNotASquadHome(t *testing.T) {
	e, _, home, exe, cmds := uninstallEnv(t, "", false)
	// An empty directory with no squad files in it.
	other := filepath.Join(t.TempDir(), "project")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}
	e.Getenv = func(k string) string {
		if k == "SQUAD_HOME" {
			return other
		}
		return ""
	}
	if c := Run(context.Background(), []string{"uninstall", "--yes", "--purge"}, e); c != 1 {
		t.Fatalf("code %d", c)
	}
	if !exists(other) || !exists(exe) || !exists(home) || len(*cmds) != 0 {
		t.Error("deleted or changed something it should have refused")
	}
	// The user's home folder itself.
	uh, _ := e.UserHome()
	e.Getenv = func(k string) string {
		if k == "SQUAD_HOME" {
			return uh
		}
		return ""
	}
	if c := Run(context.Background(), []string{"uninstall", "--yes", "--purge"}, e); c != 1 || !exists(uh) {
		t.Fatalf("code %d", c)
	}
}

func TestUninstallRefusesToDeleteAnotherBinary(t *testing.T) {
	e, _, _, exe, cmds := uninstallEnv(t, "", false)
	other := filepath.Join(filepath.Dir(exe), "launcher")
	if err := os.WriteFile(other, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	e.Executable = func() (string, error) { return other, nil }
	if c := Run(context.Background(), []string{"uninstall", "--yes"}, e); c != 1 || !exists(other) || len(*cmds) != 0 {
		t.Fatalf("code %d", c)
	}
	// --keep-binary lets it carry on with the rest.
	if c := Run(context.Background(), []string{"uninstall", "--yes", "--keep-binary"}, e); c != 0 || !exists(other) {
		t.Fatalf("code %d", c)
	}
}

func TestUninstallHelpPrintsUsage(t *testing.T) {
	e, out, _, _, _ := uninstallEnv(t, "", false)
	if c := Run(context.Background(), []string{"uninstall", "--help"}, e); c != 0 || !strings.Contains(out.String(), "usage: squad uninstall") {
		t.Fatalf("code %d: %s", c, out)
	}
}

func TestUninstallWizardAsksKeepOrRemoveFirst(t *testing.T) {
	// An unknown answer is asked again; the question never talks about purge.
	e, out, home, _, _ := uninstallEnv(t, "maybe\nremove\ny\ny\ny\n", true)
	if c := Run(context.Background(), []string{"uninstall"}, e); c != 0 || exists(home) {
		t.Fatalf("code %d home %v\n%s", c, exists(home), out)
	}
	o := out.String()
	if !strings.Contains(o, "Please choose one of the listed answers.") || strings.Contains(strings.ToLower(o), "purge") {
		t.Errorf("unexpected output:\n%s", o)
	}
	if i, j := strings.Index(o, "Step 1 of 4: Your data"), strings.Index(o, "Step 2 of 4: Scheduled job"); i < 0 || j < i {
		t.Errorf("data must be the first step:\n%s", o)
	}
}
