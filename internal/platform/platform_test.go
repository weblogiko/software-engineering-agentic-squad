package platform

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
)

// script maps "arg1 arg2" to a canned result.
type result struct {
	out  string
	exit int
	err  error
}

func fake(m map[string]result) (Exec, *[]string) {
	var calls []string
	return func(_ context.Context, path string, args []string, env []string) ([]byte, int, error) {
		key := strings.Join(args, " ")
		calls = append(calls, path+" "+key)
		r, ok := m[key]
		if !ok {
			return nil, 127, errors.New("unexpected command: " + key)
		}
		return []byte(r.out), r.exit, r.err
	}, &calls
}

func find(checks []api.Check, name string) *api.Check {
	for i := range checks {
		if checks[i].Name == name {
			return &checks[i]
		}
	}
	return nil
}

func lookOK(string) (string, error)   { return "/usr/local/bin/claude", nil }
func lookMiss(string) (string, error) { return "", exec.ErrNotFound }

var ctx = context.Background()

func TestClaudeNotFoundAndNotLoggedIn(t *testing.T) {
	run, _ := fake(nil)
	c := Claude(ctx, run, lookMiss, "", nil)
	if len(c) != 1 || c[0].Status != api.CheckFail || !strings.Contains(c[0].Detail, "platforms.claude.path") {
		t.Fatalf("%+v", c)
	}
	run, _ = fake(map[string]result{"auth status --json": {out: `{"loggedIn":false,"authMethod":"none"}`, exit: 1}})
	c = Claude(ctx, run, lookOK, "", nil)
	if l := find(c, "claude: login"); l == nil || l.Status != api.CheckFail || !strings.Contains(l.Detail, "claude auth login") {
		t.Fatalf("%+v", c)
	}
	// Garbage output is a failure, not a pass.
	run, _ = fake(map[string]result{"auth status --json": {out: "<html>", exit: 0}})
	if l := find(Claude(ctx, run, lookOK, "", nil), "claude: login"); l == nil || l.Status != api.CheckFail {
		t.Fatal("garbage must fail")
	}
}

func TestClaudeLoggedInVariants(t *testing.T) {
	soon := time.Now().Add(48 * time.Hour).Format(time.RFC3339)
	later := time.Now().Add(30 * 24 * time.Hour).Format(time.RFC3339)
	cases := map[string]struct {
		out  string
		want string
	}{
		"subscription":      {fmt.Sprintf(`{"loggedIn":true,"authMethod":"claude.ai","loginExpiresAt":%q,"email":"a@b.c","orgName":"Secret Org"}`, later), api.CheckOK},
		"api key":           {`{"loggedIn":true,"authMethod":"api_key"}`, api.CheckWarn},
		"expiring login":    {fmt.Sprintf(`{"loggedIn":true,"authMethod":"claude.ai","loginExpiresAt":%q}`, soon), api.CheckWarn},
		"logged in no date": {`{"loggedIn":true,"authMethod":"claude.ai"}`, api.CheckOK},
	}
	for name, tc := range cases {
		run, calls := fake(map[string]result{
			"auth status --json": {out: tc.out},
			"--version":          {out: "2.1.337 (Claude Code)\n"},
		})
		checks := Claude(ctx, run, lookOK, "", nil)
		l := find(checks, "claude: login")
		if l == nil || l.Status != tc.want {
			t.Errorf("%s: %+v", name, checks)
		}
		if l != nil && (strings.Contains(l.Detail, "a@b.c") || strings.Contains(l.Detail, "Secret Org")) {
			t.Errorf("%s: personal details leaked into the check: %q", name, l.Detail)
		}
		if find(checks, "claude: sandbox strength") == nil {
			t.Errorf("%s: no sandbox strength reported", name)
		}
		if len(*calls) != 2 || !strings.HasPrefix((*calls)[0], "/usr/local/bin/claude ") {
			t.Errorf("%s: calls %v", name, *calls)
		}
	}
}

func TestGrokPathIsRequiredAndVersionIdentityIsChecked(t *testing.T) {
	run, calls := fake(nil)
	if c := Grok(ctx, run, "", nil); len(c) != 1 || c[0].Status != api.CheckFail || len(*calls) != 0 {
		t.Fatalf("%+v calls %v", c, *calls)
	}
	run, _ = fake(map[string]result{
		"--version":            {out: "grok 2.0.15 (c886b8920efa, public 1.0.104) [unified]\n"},
		"status --format json": {out: `{"isAuthenticated":true}`},
	})
	c := Grok(ctx, run, "/Users/a/.local/bin/agent", nil)
	if find(c, "grok: CLI").Status != api.CheckOK || find(c, "grok: login").Status != api.CheckOK || find(c, "grok: sandbox strength") == nil {
		t.Fatalf("%+v", c)
	}
	run, _ = fake(map[string]result{
		"--version":            {out: "grok 2.0.21 (87734434fd21, public 1.0.112) [unified]\n"},
		"status --format json": {out: `{"isAuthenticated":true}`},
	})
	c = Grok(ctx, run, "/Users/a/.local/bin/agent", nil)
	if find(c, "grok: CLI").Status != api.CheckOK || find(c, "grok: login").Status != api.CheckOK {
		t.Fatalf("2.0.21 was refused: %+v", c)
	}
	run, _ = fake(map[string]result{
		"--version":            {out: "grok 2.0.30 (29e2cd0dffd3, public 1.0.121) [unified]\n"},
		"status --format json": {out: `{"isAuthenticated":true}`},
	})
	c = Grok(ctx, run, "/Users/a/.local/bin/agent", nil)
	if find(c, "grok: CLI").Status != api.CheckOK || find(c, "grok: login").Status != api.CheckOK {
		t.Fatalf("2.0.30 was refused: %+v", c)
	}
	run, _ = fake(map[string]result{"--version": {out: "grok 2.0.13\n"}})
	c = Grok(ctx, run, "/Users/a/.local/bin/agent", nil)
	if find(c, "grok: CLI").Status != api.CheckFail || !strings.Contains(find(c, "grok: CLI").Detail, "2.0.13") || find(c, "grok: login") != nil {
		t.Fatalf("an unimplemented launcher passed preflight: %+v", c)
	}
	run, _ = fake(map[string]result{"--version": {out: "2026.12.04-3564be9\n"}})
	c = Grok(ctx, run, "/opt/cursor-agent", nil)
	if len(c) != 1 || c[0].Status != api.CheckFail || !strings.Contains(c[0].Detail, "not the Grok launcher") {
		t.Fatalf("%+v", c)
	}
}

func TestGrokLoggedOutExitsZeroButMustFail(t *testing.T) {
	run, _ := fake(map[string]result{
		"--version":            {out: "grok 2.0.15\n"},
		"status --format json": {out: `{"status":"unauthenticated","isAuthenticated":false,"message":"Not logged in"}`, exit: 0},
	})
	c := Grok(ctx, run, "/Users/a/.local/bin/agent", nil)
	if l := find(c, "grok: login"); l == nil || l.Status != api.CheckFail {
		t.Fatalf("%+v", c)
	}
	if find(c, "grok: sandbox strength") != nil {
		t.Fatal("no strength claim for a platform that cannot log in")
	}
}

func TestClaude233IsPartialOnMacOS(t *testing.T) {
	s := claudeStrengthCheck("2.1.233", "darwin")
	if s.Status != api.CheckWarn || !strings.Contains(s.Detail, "2.1.233") || !strings.Contains(s.Detail, Partial) {
		t.Fatalf("%+v", s)
	}
	if s := claudeStrengthCheck("2.1.337", "darwin"); s.Status != api.CheckOK || !strings.Contains(s.Detail, Strong) {
		t.Fatalf("%+v", s)
	}
	run, _ := fake(map[string]result{
		"auth status --json": {out: `{"loggedIn":true,"authMethod":"claude.ai"}`},
		"--version":          {out: "2.1.999 (Claude Code)\n"},
	})
	c := Claude(ctx, run, lookOK, "", nil)
	if find(c, "claude: CLI").Status != api.CheckFail || find(c, "claude: sandbox strength") != nil {
		t.Fatalf("%+v", c)
	}
}

func TestStrengthIsOnlyClaimedWhereVerified(t *testing.T) {
	if s, _ := Strength("claude", "darwin"); s != Strong {
		t.Fatal("claude on darwin")
	}
	for _, goos := range []string{"darwin", "linux"} {
		if s, note := Strength("grok", goos); s != None || !strings.Contains(note, "auto-review") {
			t.Fatalf("grok on %s: %s %q", goos, s, note)
		}
	}
	for _, k := range []string{"claude"} {
		if s, note := Strength(k, "linux"); s != Unknown || !strings.Contains(note, "deferred") {
			t.Errorf("%s on linux must be unverified, got %s %q", k, s, note)
		}
	}
	if c := strengthCheck("claude", "linux"); c.Status != api.CheckWarn {
		t.Fatal("unverified strength must warn")
	}
}

func TestUntrustedOutputIsCleaned(t *testing.T) {
	run, _ := fake(map[string]result{"--version": {out: "evil\x1b[31m\nversion\n"}})
	c := Grok(ctx, run, "/x", nil)
	if strings.ContainsAny(c[0].Detail, "\x1b\n") {
		t.Fatalf("control characters survived: %q", c[0].Detail)
	}
}

func TestOSExecUsesOnlyTheGivenEnvironment(t *testing.T) {
	envBin, err := exec.LookPath("env")
	if err != nil {
		t.Skip("no env binary")
	}
	out, code, err := OSExec(t.TempDir())(ctx, envBin, nil, []string{"ONLY=this"})
	if err != nil || code != 0 {
		t.Fatal(code, err)
	}
	if strings.TrimSpace(string(out)) != "ONLY=this" {
		t.Fatalf("child saw %q", out)
	}
	_, code, err = OSExec(t.TempDir())(ctx, "/bin/sh", []string{"-c", "exit 3"}, nil)
	if err != nil || code != 3 {
		t.Fatalf("exit code passthrough: %d %v", code, err)
	}
	if _, _, err := OSExec(t.TempDir())(ctx, "/nonexistent/binary", nil, nil); err == nil {
		t.Fatal("missing binary must be an error")
	}
}
