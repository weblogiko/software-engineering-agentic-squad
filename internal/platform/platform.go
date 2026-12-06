// Package platform holds the free, no-LLM checks of the Platform Adapters
// that run in each Sweep's pre-flight: is the CLI really the one we expect,
// is its login valid, and how strong is the sandbox we can apply (ADR 0006).
// Launching Agent Runs is M1b and M1c.
package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
)

// Exec runs a command with exactly the given environment and returns its
// stdout and exit code. A non-zero exit is not an error.
type Exec func(ctx context.Context, path string, args []string, env []string) (stdout []byte, exit int, err error)

// OSExec is the real Exec: stdin is empty, the working directory is neutral,
// output is capped and a timeout applies.
func OSExec(dir string) Exec {
	return func(ctx context.Context, path string, args []string, env []string) ([]byte, int, error) {
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, path, args...)
		cmd.Env = env
		cmd.Dir = dir
		var out bytes.Buffer
		cmd.Stdout = &limitedWriter{w: &out, n: 1 << 20}
		err := cmd.Run()
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return out.Bytes(), ee.ExitCode(), nil
		}
		return out.Bytes(), 0, err
	}
}

type limitedWriter struct {
	w *bytes.Buffer
	n int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.w.Len()+len(p) > l.n {
		return 0, errors.New("output too large")
	}
	return l.w.Write(p)
}

// Sandbox strength labels reported by pre-flight (ADR 0006).
const (
	Strong  = "strong"
	Partial = "partial"
	None    = "none"
	Unknown = "unverified"
)

// Strength is the sandbox strength verified in the M1a spike for a platform
// on an OS, when launched the way ADR 0006 (as amended) prescribes. It is a
// statement about what can be enforced, not a test of a running Agent.
func Strength(kind, goos string) (strength, note string) {
	switch {
	case goos == "darwin" && kind == "claude":
		return Strong, "macOS Seatbelt; --restricted plus sandbox settings with a deny-read list (verified in the M1a spike)"
	case goos == "darwin" && kind == "cursor":
		return Strong, "macOS Seatbelt; needs the Runner-owned config (allowlist mode, sandbox enabled, readBoundary workspace, no interpreters allowlisted)"
	default:
		return Unknown, "not verified on " + goos + "; Linux and Raspberry Pi testing is deferred"
	}
}

// Claude checks the Claude CLI. path may be empty to use lookPath("claude").
func Claude(ctx context.Context, run Exec, lookPath func(string) (string, error), path string, env []string) []api.Check {
	if path == "" {
		p, err := lookPath("claude")
		if err != nil {
			return []api.Check{{Name: "claude: CLI", Status: api.CheckFail, Detail: "the claude CLI was not found on PATH; set platforms.claude.path in the config"}}
		}
		path = p
	}
	checks := []api.Check{}
	out, code, err := run(ctx, path, []string{"auth", "status", "--json"}, env)
	if err != nil {
		return append(checks, api.Check{Name: "claude: login", Status: api.CheckFail, Detail: "could not run " + path + ": " + short(err.Error())})
	}
	var st struct {
		LoggedIn       bool   `json:"loggedIn"`
		AuthMethod     string `json:"authMethod"`
		LoginExpiresAt string `json:"loginExpiresAt"`
	}
	if jerr := json.Unmarshal(out, &st); jerr != nil || code != 0 || !st.LoggedIn {
		return append(checks, api.Check{Name: "claude: login", Status: api.CheckFail, Detail: "not logged in; run: claude auth login"})
	}
	check := api.Check{Name: "claude: login", Status: api.CheckOK, Detail: "logged in (" + clean(st.AuthMethod) + ")"}
	if st.AuthMethod == "api_key" {
		check.Status, check.Detail = api.CheckWarn, "an API key is in use (billed per token); claude auth status does not validate the key itself"
	}
	if t, err := time.Parse(time.RFC3339, st.LoginExpiresAt); err == nil && time.Until(t) < 7*24*time.Hour {
		check.Status = api.CheckWarn
		check.Detail += "; the login expires " + t.Format("2006-01-02")
	}
	checks = append(checks, check)
	return append(checks, strengthCheck("claude", runtime.GOOS))
}

var cursorVersionRE = regexp.MustCompile(`^\d{4}\.\d{1,2}\.\d{1,2}-[0-9a-f]{5,}$`)

// grokAgentVersionRE matches the `agent` command when its channel is Grok.
// That command is the CLI used to talk to Cursor (`agent --version` prints
// "grok 2.0.13 ..."). The date form above is the same CLI on the Cursor channel.
var grokAgentVersionRE = regexp.MustCompile(`^grok \d+\.\d+\.\d+`)

func cliVersionLine(out []byte) string {
	v := strings.TrimSpace(string(out))
	if i := strings.IndexByte(v, '\n'); i >= 0 {
		v = v[:i]
	}
	return v
}

func isAgentCLIVersion(v string) bool {
	return cursorVersionRE.MatchString(v) || grokAgentVersionRE.MatchString(v)
}

// Cursor checks the `agent` command, the CLI used to talk to Cursor. A path
// is required so a different program named agent earlier on PATH is not used.
func Cursor(ctx context.Context, run Exec, path string, env []string) []api.Check {
	if path == "" {
		return []api.Check{{Name: "cursor: CLI", Status: api.CheckFail, Detail: "set platforms.cursor.path to the agent command"}}
	}
	out, code, err := run(ctx, path, []string{"--version"}, env)
	if err != nil {
		return []api.Check{{Name: "cursor: CLI", Status: api.CheckFail, Detail: "could not run " + path + ": " + short(err.Error())}}
	}
	version := cliVersionLine(out)
	if code != 0 || !isAgentCLIVersion(version) {
		return []api.Check{{Name: "cursor: CLI", Status: api.CheckFail,
			Detail: "this is not the Cursor agent CLI (its version reads " + clean(version) + "); point platforms.cursor.path at the agent command"}}
	}
	checks := []api.Check{{Name: "cursor: CLI", Status: api.CheckOK, Detail: "agent " + version}}
	out, _, err = run(ctx, path, []string{"status", "--format", "json"}, env)
	var st struct {
		IsAuthenticated bool `json:"isAuthenticated"`
	}
	// `agent status` exits 0 even when logged out, so read the field.
	if err != nil || json.Unmarshal(out, &st) != nil || !st.IsAuthenticated {
		return append(checks, api.Check{Name: "cursor: login", Status: api.CheckFail, Detail: "not logged in; run: agent login"})
	}
	checks = append(checks, api.Check{Name: "cursor: login", Status: api.CheckOK, Detail: "logged in"})
	return append(checks, strengthCheck("cursor", runtime.GOOS))
}

func strengthCheck(kind, goos string) api.Check {
	s, note := Strength(kind, goos)
	status := api.CheckOK
	if s != Strong {
		status = api.CheckWarn
	}
	return api.Check{Name: kind + ": sandbox strength", Status: status, Detail: s + ": " + note}
}

func short(s string) string {
	if len(s) > 160 {
		return s[:160]
	}
	return s
}

// clean makes untrusted CLI output safe to store and show as one line.
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	return fmt.Sprintf("%.60s", s)
}
