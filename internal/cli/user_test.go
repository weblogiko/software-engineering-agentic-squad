package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/hub"
)

const cliPW = "correct horse battery"

func homeDir(t *testing.T) string {
	// The squad home must be private, as `squad init` will make it.
	d := filepath.Join(t.TempDir(), "squad")
	if err := os.Mkdir(d, 0o700); err != nil {
		t.Fatal(err)
	}
	return d
}

func runCLI(t *testing.T, home, stdin string, args ...string) (code int, out, errOut string) {
	t.Helper()
	e, o, er := testEnv(home)
	e.Stdin = strings.NewReader(stdin)
	code = Run(context.Background(), args, e)
	return code, o.String(), er.String()
}

func TestUserAddListPasswdRemove(t *testing.T) {
	home := homeDir(t)
	if c, out, er := runCLI(t, home, cliPW+"\n", "user", "add", "alice", "--role", "operator", "--password-stdin"); c != 0 || !strings.Contains(out, "added alice (operator)") {
		t.Fatalf("add: %d %q %q", c, out, er)
	}
	if c, out, _ := runCLI(t, home, "", "user", "list"); c != 0 || !strings.Contains(out, "alice") || !strings.Contains(out, "operator") {
		t.Fatalf("list: %d %q", c, out)
	}
	// Name after the flags also works.
	if c, _, er := runCLI(t, home, cliPW+"\n", "user", "add", "--role", "viewer", "--password-stdin", "bob"); c != 0 {
		t.Fatalf("add bob: %d %q", c, er)
	}
	if c, out, er := runCLI(t, home, "a brand new password\n", "user", "passwd", "alice", "--password-stdin"); c != 0 || !strings.Contains(out, "sessions were ended") {
		t.Fatalf("passwd: %d %q %q", c, out, er)
	}
	if c, out, _ := runCLI(t, home, "", "user", "role", "bob", "--role", "operator"); c != 0 || !strings.Contains(out, "bob is now operator") {
		t.Fatalf("role: %d %q", c, out)
	}
	if c, out, _ := runCLI(t, home, "", "user", "remove", "bob"); c != 0 || !strings.Contains(out, "removed bob") {
		t.Fatalf("remove: %d %q", c, out)
	}
	if c, out, _ := runCLI(t, home, "", "user", "list"); c != 0 || strings.Contains(out, "bob") {
		t.Fatalf("list after remove: %d %q", c, out)
	}

	// The stored password works for the hub and the old one does not.
	s, err := hub.Open(filepath.Join(home, "data", "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.Authenticate("alice", "a brand new password"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Authenticate("alice", cliPW); err == nil {
		t.Fatal("old password still valid")
	}
}

func TestUserErrors(t *testing.T) {
	home := homeDir(t)
	cases := []struct {
		name  string
		stdin string
		args  []string
		code  int
		want  string
	}{
		{"no subcommand", "", []string{"user"}, 2, "missing subcommand"},
		{"unknown subcommand", "", []string{"user", "frob"}, 2, "unknown subcommand"},
		{"missing name", "", []string{"user", "remove"}, 2, "missing user name"},
		{"bad role", cliPW + "\n", []string{"user", "add", "x1", "--role", "admin", "--password-stdin"}, 2, "role must be"},
		{"weak password", "short\n", []string{"user", "add", "x2", "--password-stdin"}, 1, "password must be"},
		{"no terminal and no stdin flag", "", []string{"user", "add", "x3"}, 2, "--password-stdin"},
		{"empty stdin", "", []string{"user", "add", "x4", "--password-stdin"}, 1, "no password"},
		{"bad name", cliPW + "\n", []string{"user", "add", "Bad Name", "--password-stdin"}, 1, "username must be"},
		{"remove unknown", "", []string{"user", "remove", "ghost"}, 1, "no such user"},
		{"extra args", "", []string{"user", "list", "a", "b"}, 2, "unexpected arguments"},
		{"unknown flag", "", []string{"user", "add", "x5", "--bogus"}, 2, "bogus"},
	}
	for _, tc := range cases {
		code, _, er := runCLI(t, home, tc.stdin, tc.args...)
		if code != tc.code || !strings.Contains(er, tc.want) {
			t.Errorf("%s: code %d (want %d), stderr %q (want %q)", tc.name, code, tc.code, er, tc.want)
		}
	}
	// A duplicate is refused.
	runCLI(t, home, cliPW+"\n", "user", "add", "dup", "--password-stdin")
	if code, _, er := runCLI(t, home, cliPW+"\n", "user", "add", "dup", "--password-stdin"); code != 1 || !strings.Contains(er, "already exists") {
		t.Errorf("duplicate: %d %q", code, er)
	}
}

func TestPasswordNeverEchoedOrAcceptedAsArgument(t *testing.T) {
	home := homeDir(t)
	_, out, er := runCLI(t, home, "very secret pass phrase\n", "user", "add", "carol", "--password-stdin")
	if strings.Contains(out+er, "very secret pass phrase") {
		t.Fatal("password was echoed")
	}
	// There is no --password flag, so a password cannot end up in `ps` output.
	if code, _, er := runCLI(t, home, "", "user", "add", "dan", "--password", "x"); code != 2 || !strings.Contains(er, "password") {
		t.Fatalf("--password must not exist: %d %q", code, er)
	}
}

func TestUserDataLivesInAPrivateDirectory(t *testing.T) {
	home := homeDir(t)
	runCLI(t, home, cliPW+"\n", "user", "add", "erin", "--password-stdin")
	for path, want := range map[string]os.FileMode{
		filepath.Join(home, "data"):           0o700,
		filepath.Join(home, "data", "hub.db"): 0o600,
	} {
		fi, err := os.Stat(path)
		if err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: %v %v", path, fi, err)
		}
	}
}

func TestUserRefusesAnOpenHomeDirectory(t *testing.T) {
	home := filepath.Join(t.TempDir(), "open")
	_ = os.Mkdir(home, 0o755)
	if code, _, er := runCLI(t, home, cliPW+"\n", "user", "add", "x", "--password-stdin"); code != 1 || !strings.Contains(er, "chmod 700") {
		t.Fatalf("code %d %q", code, er)
	}
}
