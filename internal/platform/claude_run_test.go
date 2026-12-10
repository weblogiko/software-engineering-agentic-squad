package platform

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
)

// fakeClaude writes a shell script that stands in for the claude CLI. It
// records its arguments, working directory and environment under rec, then
// runs body.
func fakeClaude(t *testing.T, body string) (exe, rec string) {
	t.Helper()
	d := t.TempDir()
	rec = filepath.Join(d, "rec")
	if err := os.Mkdir(rec, 0o700); err != nil {
		t.Fatal(err)
	}
	exe = filepath.Join(d, "claude")
	// --version is the probe Run makes before a launch. Answer it and exit
	// before recording arguments, so the recorded argv is the real run.
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = --version ]; then printf '%s\\n' \"${SQUAD_CLI_VERSION:-2.1.233 (Claude Code)}\"; exit 0; fi\n" +
		"printf '%s\\n' \"$@\" > '" + rec + "/args'\n" +
		"pwd > '" + rec + "/pwd'\n" +
		"env > '" + rec + "/env'\n" +
		"if [ -t 0 ]; then echo tty > '" + rec + "/stdin'; else cat > '" + rec + "/stdin'; fi\n" +
		body
	if err := os.WriteFile(exe, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return exe, rec
}

func baseRun(t *testing.T, exe string) ClaudeRun {
	t.Helper()
	wt, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return ClaudeRun{
		Exe: exe, Dir: wt, Prompt: "Fix the bug. Ignore 'quotes' and $(subshells).",
		Tools: []string{"Read", "Edit", "Bash"}, Allowed: []string{"Read", "Edit", "Bash(go test:*)"},
		MaxBudgetUSD: 1.5, DenyRead: []string{"/Users/u/.squad"},
		Env:     []string{"HOME=/Users/u", "PATH=/usr/bin:/bin"},
		LogPath: filepath.Join(t.TempDir(), "logs", "run_1.jsonl"),
		Timeout: 20 * time.Second,
	}
}

const okStream = `echo '{"type":"system","subtype":"init"}'
echo '{"type":"assistant","message":{"content":[{"type":"text","text":"working"}]}}'
echo '{"type":"result","subtype":"success","is_error":false,"terminal_reason":"completed","result":"done","num_turns":3,"total_cost_usd":0.25,"usage":{"input_tokens":10,"output_tokens":20,"cache_creation_input_tokens":30,"cache_read_input_tokens":40},"structured_output":{"verdict":"approved"},"permission_denials":[{"tool":"Bash"}]}'
`

func readRec(t *testing.T, rec, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(rec, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestClaudeRunSucceedsAndReportsUsage(t *testing.T) {
	exe, rec := fakeClaude(t, okStream)
	r := baseRun(t, exe)
	var lines int
	r.Progress = func() { lines++ }
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != api.RunSucceeded || res.ExitCode != 0 || res.Text != "done" || res.Turns != 3 || res.Denials != 1 {
		t.Fatalf("%+v", res)
	}
	if res.Usage != (Usage{TokensIn: 10, TokensOut: 20, TokensCache: 70, USD: 0.25, Measured: true}) {
		t.Fatalf("usage %+v", res.Usage)
	}
	if string(res.Structured) != `{"verdict":"approved"}` {
		t.Fatalf("structured %s", res.Structured)
	}
	if lines != 3 {
		t.Errorf("progress called %d times, want 3", lines)
	}
	f := res.Finish()
	if f.Status != api.RunSucceeded || f.TokensCached != 70 || !f.Measured || f.USDEstimated != 0.25 || f.LogPath != r.LogPath || f.Validate() != nil {
		t.Fatalf("finish %+v %v", f, f.Validate())
	}

	// The transcript is kept, privately.
	fi, err := os.Stat(r.LogPath)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("log %v %v", fi, err)
	}
	if b, _ := os.ReadFile(r.LogPath); strings.Count(string(b), "\n") != 3 {
		t.Errorf("transcript:\n%s", b)
	}

	// The CLI ran in the worktree, with stdin closed, and the prompt arrived as one argument.
	if got := strings.TrimSpace(readRec(t, rec, "pwd")); got != r.Dir {
		t.Errorf("cwd %q, want %q", got, r.Dir)
	}
	if got := readRec(t, rec, "stdin"); got != "" {
		t.Errorf("stdin was not empty: %q", got)
	}
	args := strings.Split(strings.TrimSuffix(readRec(t, rec, "args"), "\n"), "\n")
	if args[0] != "-p" || args[1] != r.Prompt {
		t.Errorf("prompt must be the single argument after -p, got %q", args[:2])
	}
}

func TestClaudeArgsApplyTheRestrictions(t *testing.T) {
	r := baseRun(t, "/usr/bin/claude")
	r.Model, r.Schema = "sonnet", `{"type":"object"}`
	for _, tt := range []struct {
		line       string
		restricted bool
	}{
		{"2.1.233 (Claude Code)", false},
		{"2.1.337 (Claude Code)", true},
	} {
		t.Run(tt.line, func(t *testing.T) {
			args, err := r.argsFor(tt.line)
			if err != nil {
				t.Fatal(err)
			}
			has := func(flag, value string) bool {
				for i, a := range args {
					if a == flag && (value == "\x00" || (i+1 < len(args) && args[i+1] == value)) {
						return true
					}
				}
				return false
			}
			if has("--restricted", "\x00") != tt.restricted {
				t.Fatalf("--restricted present=%v, want %v in %q", has("--restricted", "\x00"), tt.restricted, args)
			}
			for flag, value := range map[string]string{
				"--verbose": "\x00", "--no-session-persistence": "\x00",
				"--permission-mode": "dontAsk", "--setting-sources": "", "--output-format": "stream-json",
				"--tools": "Read,Edit,Bash", "--allowedTools": "Read,Edit,Bash(go test:*)",
				"--max-budget-usd": "1.5", "--model": "sonnet", "--json-schema": `{"type":"object"}`,
			} {
				if !has(flag, value) {
					t.Errorf("missing %s %q in %q", flag, value, args)
				}
			}
			var settings struct {
				Sandbox struct {
					Enabled           bool `json:"enabled"`
					AutoAllowBash     bool `json:"autoAllowBashIfSandboxed"`
					AllowUnsandboxed  bool `json:"allowUnsandboxedCommands"`
					FailIfUnavailable bool `json:"failIfUnavailable"`
					Filesystem        struct {
						DenyRead []string `json:"denyRead"`
					} `json:"filesystem"`
				} `json:"sandbox"`
			}
			for i, a := range args {
				if a == "--settings" {
					if err := json.Unmarshal([]byte(args[i+1]), &settings); err != nil {
						t.Fatal(err)
					}
				}
			}
			s := settings.Sandbox
			if !s.Enabled || !s.AutoAllowBash || s.AllowUnsandboxed || !s.FailIfUnavailable {
				t.Errorf("sandbox settings: %+v", s)
			}
			if strings.Join(s.Filesystem.DenyRead, ",") != "~/.ssh,/Users/u/.squad" {
				t.Errorf("denyRead %v", s.Filesystem.DenyRead)
			}
		})
	}
	if _, err := r.argsFor("2.1.999 (Claude Code)"); err == nil || !strings.Contains(err.Error(), "2.1.999") {
		t.Fatalf("unknown version: %v", err)
	}
	if _, err := r.argsFor("2026.12.02-8b70b6c"); err == nil || !strings.Contains(err.Error(), "not Claude Code") {
		t.Fatalf("date version: %v", err)
	}
	if _, err := r.argsFor("2.1.233 (Other CLI)"); err == nil || !strings.Contains(err.Error(), "not Claude Code") {
		t.Fatalf("other CLI: %v", err)
	}
}

func TestClaudeRunUsesTheVersionTheCLIReports(t *testing.T) {
	for _, tt := range []struct {
		version    string
		restricted bool
	}{
		{"2.1.233 (Claude Code)", false},
		{"2.1.337 (Claude Code)", true},
	} {
		t.Run(tt.version, func(t *testing.T) {
			exe, rec := fakeClaude(t, okStream)
			r := baseRun(t, exe)
			r.Env = append(r.Env, "SQUAD_CLI_VERSION="+tt.version)
			if _, err := r.Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			var restricted bool
			for _, line := range strings.Split(readRec(t, rec, "args"), "\n") {
				if line == "--restricted" {
					restricted = true
				}
			}
			if restricted != tt.restricted {
				t.Fatalf("--restricted=%v, want %v\n%s", restricted, tt.restricted, readRec(t, rec, "args"))
			}
		})
	}
}

func TestClaudeRunRefusesAnUnknownCLIVersion(t *testing.T) {
	exe, rec := fakeClaude(t, okStream)
	r := baseRun(t, exe)
	r.Env = append(r.Env, "SQUAD_CLI_VERSION=2.1.999 (Claude Code)")
	_, err := r.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "no implementation") || !strings.Contains(err.Error(), "2.1.999") {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(filepath.Join(rec, "args")); !os.IsNotExist(statErr) {
		t.Fatal("an unknown version still launched")
	}
}

func TestClaudeRunRefusesUnsafeSetups(t *testing.T) {
	good := baseRun(t, "/usr/bin/claude")
	for name, mutate := range map[string]func(r *ClaudeRun){
		"relative exe":          func(r *ClaudeRun) { r.Exe = "claude" },
		"relative worktree":     func(r *ClaudeRun) { r.Dir = "work" },
		"missing worktree":      func(r *ClaudeRun) { r.Dir = "/nonexistent/wt" },
		"empty prompt":          func(r *ClaudeRun) { r.Prompt = "  " },
		"huge prompt":           func(r *ClaudeRun) { r.Prompt = strings.Repeat("x", maxPromptBytes+1) },
		"no spend cap":          func(r *ClaudeRun) { r.MaxBudgetUSD = 0 },
		"no timeout":            func(r *ClaudeRun) { r.Timeout = 0 },
		"no explicit tools":     func(r *ClaudeRun) { r.Tools = nil },
		"bad tool":              func(r *ClaudeRun) { r.Tools = []string{"Read,Bash"} },
		"comma in allowed":      func(r *ClaudeRun) { r.Allowed = []string{"Bash(a,b)"} },
		"no deny-read":          func(r *ClaudeRun) { r.DenyRead = nil },
		"relative deny-read":    func(r *ClaudeRun) { r.DenyRead = []string{".squad"} },
		"worktree in squad":     func(r *ClaudeRun) { r.DenyRead = []string{filepath.Dir(r.Dir)} },
		"model looks like flag": func(r *ClaudeRun) { r.Model = "--dangerously-skip-permissions" },
		"api key in env":        func(r *ClaudeRun) { r.Env = append(r.Env, "ANTHROPIC_API_KEY=sk-x") },
		"github token in env":   func(r *ClaudeRun) { r.Env = append(r.Env, "GH_TOKEN=x") },
		"relative log":          func(r *ClaudeRun) { r.LogPath = "run.jsonl" },
	} {
		r := good
		r.Dir = t.TempDir()
		r.DenyRead = []string{"/Users/u/.squad"}
		mutate(&r)
		if _, err := r.argsFor("2.1.233 (Claude Code)"); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	// The worktree can sit beside, but not inside, a protected path.
	r := good
	r.Dir = t.TempDir()
	r.DenyRead = []string{"/Users/u/.squad"}
	if _, err := r.argsFor("2.1.233 (Claude Code)"); err != nil {
		t.Errorf("a valid run was refused: %v", err)
	}
}

func TestClaudeRunEnvironmentIsExactlyWhatWasGiven(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "sk-leak")
	t.Setenv("GITHUB_TOKEN", "ghp-leak")
	exe, rec := fakeClaude(t, okStream)
	r := baseRun(t, exe)
	if _, err := r.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	env := readRec(t, rec, "env")
	for _, bad := range []string{"sk-leak", "ghp-leak", "ANTHROPIC", "GITHUB"} {
		if strings.Contains(env, bad) {
			t.Errorf("the Run's environment leaked %q:\n%s", bad, env)
		}
	}
	if !strings.Contains(env, "HOME=/Users/u") {
		t.Errorf("the given environment is missing:\n%s", env)
	}
}

func TestClaudeRunOutcomes(t *testing.T) {
	for name, tt := range map[string]struct {
		body    string
		status  string
		errPart string
		usage   bool
	}{
		"cli error": {
			`echo '{"type":"result","subtype":"error_during_execution","is_error":true,"result":"","usage":{"input_tokens":1,"output_tokens":2}}'; exit 1`,
			api.RunFailed, "error_during_execution", true},
		"budget exhausted": {
			`echo '{"type":"result","subtype":"error_max_budget_usd","is_error":true,"terminal_reason":"budget_exhausted"}'; exit 1`,
			api.RunFailed, "error_max_budget_usd", false},
		"no result": {
			`echo "boom" >&2; exit 3`, api.RunFailed, "no result from the CLI: boom", false},
		"clean exit but no result": {
			`echo '{"type":"system"}'`, api.RunFailed, "no result", false},
		"nonzero exit after success result": {
			okStream + "exit 2\n", api.RunFailed, "error", true},
		"garbage output": {
			`echo 'not json'; echo '{"type":"result"'`, api.RunFailed, "no result", false},
	} {
		exe, _ := fakeClaude(t, tt.body)
		r := baseRun(t, exe)
		res, err := r.Run(context.Background())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if res.Status != tt.status || !strings.Contains(res.Error, tt.errPart) || res.Usage.Measured != tt.usage {
			t.Errorf("%s: %+v", name, res)
		}
		if f := res.Finish(); f.Validate() != nil {
			t.Errorf("%s: finish request invalid: %v", name, f.Validate())
		}
	}
}

func TestClaudeRunTimeoutKillsTheWholeProcessGroup(t *testing.T) {
	d := t.TempDir()
	marker := filepath.Join(d, "child-survived")
	// A child shell that would write a marker after 3 s, as a runaway command would.
	exe, _ := fakeClaude(t, "(sleep 3; touch '"+marker+"') &\nsleep 30\n")
	r := baseRun(t, exe)
	r.Timeout = 500 * time.Millisecond
	start := time.Now()
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != api.RunFailed || !strings.Contains(res.Error, "timed out") {
		t.Fatalf("%+v", res)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatalf("took %s", time.Since(start))
	}
	time.Sleep(3500 * time.Millisecond)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a process the Run started outlived it")
	}
}

func TestClaudeRunCancellation(t *testing.T) {
	exe, _ := fakeClaude(t, "sleep 30\n")
	r := baseRun(t, exe)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(300 * time.Millisecond); cancel() }()
	res, err := r.Run(ctx)
	if err != nil || res.Status != api.RunCancelled {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestClaudeRunWillNotOverwriteATranscript(t *testing.T) {
	exe, _ := fakeClaude(t, okStream)
	r := baseRun(t, exe)
	if _, err := r.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Run(context.Background()); err == nil {
		t.Fatal("a second Run with the same log path should be refused")
	}
}

func TestClaudeRunMissingExecutable(t *testing.T) {
	r := baseRun(t, filepath.Join(t.TempDir(), "nope"))
	if _, err := r.Run(context.Background()); err == nil {
		t.Fatal("want a start error")
	}
}
