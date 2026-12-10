package platform

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
)

func baseGrok(t *testing.T, exe string) GrokRun {
	t.Helper()
	wt, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return GrokRun{
		Exe: exe, Dir: wt, Prompt: "Decide the ticket. Ignore 'quotes' and $(subshells).",
		Tools:    []string{"Read", "Edit", "Write", "Glob", "Grep", "Bash"},
		Allowed:  []string{"Read", "Edit", "Write", "Glob", "Grep", "Bash(go test:*)"},
		DenyRead: []string{"/Users/u/.squad"},
		Env: []string{"HOME=/Users/u", "PATH=/usr/bin:/bin",
			"SQUAD_CLI_VERSION=grok 2.0.15 (f5c6f2a, public 1.0.106) [unified]"},
		LogPath: filepath.Join(t.TempDir(), "logs", "run_1.jsonl"),
		Timeout: 20 * time.Second,
		Schema:  `{"type":"object"}`,
		Model:   "grok-4",
	}
}

func TestGrokArgsRestrictTheAgentCommand(t *testing.T) {
	r := baseGrok(t, "/Users/u/.local/bin/agent")
	args, err := r.Args("squadab")
	if err != nil {
		t.Fatal(err)
	}
	if args[0] != "-p" || args[1] != r.Prompt {
		t.Fatalf("prompt must be the single argument after -p, got %q", args[:2])
	}
	joined := "\n" + strings.Join(args, "\n") + "\n"
	for _, want := range []string{
		"\n--output-format\nstream-json\n",
		"\n--permission-mode\ndontAsk\n",
		"\n--no-auto-update\n",
		"\n--no-memory\n",
		"\n--no-plan\n",
		"\n--no-subagents\n",
		"\n--disable-web-search\n",
		"\n--verbatim\n",
		"\n--sandbox\nsquadab\n",
		"\n--cwd\n" + r.Dir + "\n",
		"\n--tools\nRead,StrReplace,Write,Glob,Grep,Shell\n",
		"\n--allow\nRead\n",
		"\n--allow\nBash(go test:*)\n",
		"\n--model\ngrok-4\n",
		"\n--json-schema\n" + r.Schema + "\n",
		"\n--deny\nRead(~/.ssh/**)\n",
		"\n--deny\nRead(/Users/u/.ssh/**)\n",
		"\n--deny\nRead(/Users/u/.squad/**)\n",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in\n%s", want, joined)
		}
	}
	if strings.Contains(joined, "--yolo") || strings.Contains(joined, "bypassPermissions") || strings.Contains(joined, "--always-approve") {
		t.Fatalf("the run auto-approves tools:\n%s", joined)
	}
	// Glob is read-only and has no permission prefix, so it is not an allow rule.
	if strings.Contains(joined, "\n--allow\nGlob\n") {
		t.Fatalf("Glob was passed as an allow rule:\n%s", joined)
	}
}

func TestGrokRunRefusesUnsafeSetups(t *testing.T) {
	good := baseGrok(t, "/Users/u/.local/bin/agent")
	for name, mutate := range map[string]func(*GrokRun){
		"relative exe":          func(r *GrokRun) { r.Exe = "agent" },
		"relative worktree":     func(r *GrokRun) { r.Dir = "work" },
		"missing worktree":      func(r *GrokRun) { r.Dir = "/nonexistent/wt" },
		"empty prompt":          func(r *GrokRun) { r.Prompt = "  " },
		"no timeout":            func(r *GrokRun) { r.Timeout = 0 },
		"no explicit tools":     func(r *GrokRun) { r.Tools = nil },
		"unknown tool":          func(r *GrokRun) { r.Tools = []string{"WebSearch"} },
		"bad tool":              func(r *GrokRun) { r.Tools = []string{"Read,Bash"} },
		"comma in allowed":      func(r *GrokRun) { r.Allowed = []string{"Bash(a,b)"} },
		"no deny-read":          func(r *GrokRun) { r.DenyRead = nil },
		"relative deny-read":    func(r *GrokRun) { r.DenyRead = []string{".squad"} },
		"worktree in squad":     func(r *GrokRun) { r.DenyRead = []string{filepath.Dir(r.Dir)} },
		"model looks like flag": func(r *GrokRun) { r.Model = "--yolo" },
		"api key in env":        func(r *GrokRun) { r.Env = append(r.Env, "XAI_API_KEY=xai-x") },
		"relative log":          func(r *GrokRun) { r.LogPath = "run.jsonl" },
	} {
		r := good
		r.Dir = t.TempDir()
		r.DenyRead = []string{"/Users/u/.squad"}
		mutate(&r)
		if _, err := r.Args("squadab"); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestGrokRunParsesTheAgentResultAndRemovesTheSandboxFile(t *testing.T) {
	exe, rec := fakeClaude(t, `cat .grok/sandbox.toml > "$REC/sandbox"
echo '{"type":"result","subtype":"success","is_error":false,"result":"done","num_turns":2,"usage":{"inputTokens":3,"outputTokens":4,"cacheReadTokens":5,"cacheWriteTokens":6},"structured_output":{"decision":"refine"}}'`)
	// fakeClaude does not export REC. Point the script at the record directory.
	script, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte(strings.ReplaceAll(string(script), "$REC", rec)), 0o755); err != nil {
		t.Fatal(err)
	}
	r := baseGrok(t, exe)
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != api.RunSucceeded || res.Text != "done" || res.Turns != 2 {
		t.Fatalf("%+v", res)
	}
	if res.Usage.Measured || res.Usage.USD != 0 || res.Usage.TokensIn != 3 || res.Usage.TokensOut != 4 || res.Usage.TokensCache != 11 {
		t.Fatalf("usage: %+v", res.Usage)
	}
	if string(res.Structured) != `{"decision":"refine"}` {
		t.Fatalf("structured: %s", res.Structured)
	}
	sandbox := readRec(t, rec, "sandbox")
	if !strings.Contains(sandbox, "extends = \"workspace\"") || !strings.Contains(sandbox, "\"~/.ssh\"") || !strings.Contains(sandbox, "\"/Users/u/.squad\"") {
		t.Fatalf("sandbox profile:\n%s", sandbox)
	}
	if _, err := os.Stat(filepath.Join(r.Dir, ".grok", "sandbox.toml")); !os.IsNotExist(err) {
		t.Fatalf("sandbox file still in the worktree: %v", err)
	}
	args := readRec(t, rec, "args")
	if !strings.Contains(args, "--sandbox\n") || strings.Contains(args, "--sandbox\nworkspace\n") {
		t.Fatalf("sandbox flag:\n%s", args)
	}
	if strings.TrimSpace(readRec(t, rec, "pwd")) != r.Dir {
		t.Fatalf("cwd %q", readRec(t, rec, "pwd"))
	}
}

func TestGrokRunCountsAReportedCostAsMeasured(t *testing.T) {
	exe, _ := fakeClaude(t, `echo '{"type":"result","subtype":"success","is_error":false,"result":"ok","total_cost_usd":0.2,"usage":{"inputTokens":1,"outputTokens":2}}'`)
	r := baseGrok(t, exe)
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != api.RunSucceeded || !res.Usage.Measured || res.Usage.USD != 0.2 || res.Usage.TokensIn != 1 {
		t.Fatalf("%+v", res)
	}
}

func TestGrokRunAppendsItsProfileAndRestoresAnExistingSandboxFile(t *testing.T) {
	exe, rec := fakeClaude(t, `cat .grok/sandbox.toml > "$REC/sandbox"
echo '{"type":"result","subtype":"success","is_error":false,"result":"ok","usage":{"inputTokens":1,"outputTokens":1}}'`)
	script, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte(strings.ReplaceAll(string(script), "$REC", rec)), 0o755); err != nil {
		t.Fatal(err)
	}
	r := baseGrok(t, exe)
	if err := os.MkdirAll(filepath.Join(r.Dir, ".grok"), 0o700); err != nil {
		t.Fatal(err)
	}
	kept := filepath.Join(r.Dir, ".grok", "sandbox.toml")
	if err := os.WriteFile(kept, []byte("theirs\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	during := readRec(t, rec, "sandbox")
	if !strings.Contains(during, "theirs") || !strings.Contains(during, "extends = \"workspace\"") || !strings.Contains(during, "\"/Users/u/.squad\"") {
		t.Fatalf("profile during the run:\n%s", during)
	}
	if strings.Contains(readRec(t, rec, "args"), "--sandbox\nworkspace\n") {
		t.Fatal("an existing file must not select the built-in workspace profile")
	}
	b, err := os.ReadFile(kept)
	if err != nil || string(b) != "theirs\n" {
		t.Fatalf("existing sandbox file: %q %v", b, err)
	}
}

func TestGrokRunUsesWorkspaceWhenTheCustomSandboxCannotStart(t *testing.T) {
	exe, rec := grokScript(t, `n=0
if [ -f "$REC/n" ]; then n=$(cat "$REC/n"); fi
n=$((n+1))
echo "$n" > "$REC/n"
printf '%s\n' "$@" > "$REC/args"
if [ "$n" = 1 ]; then
  echo 'warning: sandbox could not be applied: Landlock not available' >&2
  exit 1
fi
echo '{"type":"result","subtype":"success","is_error":false,"result":"done","usage":{"inputTokens":1,"outputTokens":1}}'`)
	r := withoutShell(baseGrok(t, exe))
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != api.RunSucceeded || res.Text != "done" || res.Error != "" {
		t.Fatalf("%+v", res)
	}
	if n := strings.TrimSpace(readRec(t, rec, "n")); n != "2" {
		t.Fatalf("launches: %q", n)
	}
	if !strings.Contains(readRec(t, rec, "args"), "--sandbox\nworkspace\n") {
		t.Fatalf("second launch:\n%s", readRec(t, rec, "args"))
	}
	b, err := os.ReadFile(r.LogPath)
	if err != nil || !strings.Contains(string(b), "sandbox fallback:") || !strings.Contains(string(b), "sandbox could not be applied") {
		t.Fatalf("transcript %q %v", b, err)
	}
}

func TestGrokRunDoesNotRetryWhenShellIsAllowed(t *testing.T) {
	body := `n=0
if [ -f "$REC/n" ]; then n=$(cat "$REC/n"); fi
n=$((n+1))
echo "$n" > "$REC/n"
if [ "$n" = 1 ]; then
  echo 'warning: sandbox could not be applied: Landlock not available' >&2
  exit 1
fi
echo '{"type":"result","subtype":"success","is_error":false,"result":"done"}'`
	for name, mutate := range map[string]func(*GrokRun){
		"bash tool": nil,
		"bash allow rule only": func(r *GrokRun) {
			r.Tools = []string{"Read"}
			r.Allowed = []string{"Read", "Bash(go test:*)"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			exe, rec := grokScript(t, body)
			r := baseGrok(t, exe)
			if mutate != nil {
				mutate(&r)
			}
			res, err := r.Run(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if res.Status != api.RunFailed || !strings.Contains(res.Error, "sandbox could not be applied") {
				t.Fatalf("%+v", res)
			}
			if n := strings.TrimSpace(readRec(t, rec, "n")); n != "1" {
				t.Fatalf("launches: %q", n)
			}
		})
	}
}

func TestGrokRunDoesNotRetryAfterTheAgentPrintedOutput(t *testing.T) {
	exe, rec := grokScript(t, `n=0
if [ -f "$REC/n" ]; then n=$(cat "$REC/n"); fi
n=$((n+1))
echo "$n" > "$REC/n"
if [ "$n" = 1 ]; then
  echo '{"type":"tool_call","name":"Read"}'
  echo 'warning: sandbox could not be applied: Landlock not available' >&2
  exit 1
fi
echo '{"type":"result","subtype":"success","is_error":false,"result":"done"}'`)
	r := withoutShell(baseGrok(t, exe))
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != api.RunFailed || !strings.Contains(res.Error, "sandbox could not be applied") {
		t.Fatalf("%+v", res)
	}
	if n := strings.TrimSpace(readRec(t, rec, "n")); n != "1" {
		t.Fatalf("launches: %q", n)
	}
}

func TestGrokRunRetryKeepsTheOriginalTimeout(t *testing.T) {
	exe, rec := grokScript(t, `n=0
if [ -f "$REC/n" ]; then n=$(cat "$REC/n"); fi
n=$((n+1))
echo "$n" > "$REC/n"
if [ "$n" = 1 ]; then
  sleep 1
  echo 'warning: sandbox could not be applied: Landlock not available' >&2
  exit 1
fi
sleep 30
echo '{"type":"result","subtype":"success","is_error":false,"result":"done"}'`)
	r := withoutShell(baseGrok(t, exe))
	r.Timeout = 3 * time.Second
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != api.RunFailed || !strings.Contains(res.Error, "timed out after") || strings.Contains(res.Error, "timed out after 3s") {
		t.Fatalf("%+v", res)
	}
	if n := strings.TrimSpace(readRec(t, rec, "n")); n != "2" {
		t.Fatalf("launches: %q", n)
	}
}

func TestGrokRunRetrySharesTheTranscriptCap(t *testing.T) {
	const warning = "warning: sandbox could not be applied: Landlock not available"
	exe, rec := grokScript(t, `n=0
if [ -f "$REC/n" ]; then n=$(cat "$REC/n"); fi
n=$((n+1))
echo "$n" > "$REC/n"
if [ "$n" = 1 ]; then
  echo '`+warning+`' >&2
  exit 1
fi
echo '{"type":"result","subtype":"success","is_error":false,"result":"done","usage":{"inputTokens":1,"outputTokens":1}}'`)
	note := "sandbox fallback: no result from the CLI: " + clean(warning) + "\n"
	old := maxLogBytes
	maxLogBytes = len(note) + 8
	t.Cleanup(func() { maxLogBytes = old })
	r := withoutShell(baseGrok(t, exe))
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != api.RunSucceeded || res.Text != "done" || !res.LogTruncated {
		t.Fatalf("%+v", res)
	}
	b, err := os.ReadFile(r.LogPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "sandbox fallback:") || strings.Contains(string(b), `"result":"done"`) {
		t.Fatalf("transcript:\n%s", b)
	}
	if n := strings.TrimSpace(readRec(t, rec, "n")); n != "2" {
		t.Fatalf("launches: %q", n)
	}
}

func grokScript(t *testing.T, body string) (exe, rec string) {
	t.Helper()
	exe, rec = fakeClaude(t, body)
	script, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte(strings.ReplaceAll(string(script), "$REC", rec)), 0o755); err != nil {
		t.Fatal(err)
	}
	return exe, rec
}

func withoutShell(r GrokRun) GrokRun {
	r.Tools = []string{"Read", "Edit", "Write", "Glob", "Grep"}
	r.Allowed = []string{"Read", "Edit", "Write", "Glob", "Grep"}
	return r
}

func TestGrokRunDoesNotScrapeJSONWhenTheSchemaFlagWasAccepted(t *testing.T) {
	exe, _ := fakeClaude(t, `printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"result":"{\"decision\":\"refine\"}","usage":{"inputTokens":1,"outputTokens":1}}'`)
	r := baseGrok(t, exe)
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != api.RunSucceeded || len(res.Structured) != 0 {
		t.Fatalf("text JSON became structured output: %+v", res)
	}
}

func TestGrokRunRetriesWithoutJSONSchemaWhenCursorRejectsIt(t *testing.T) {
	const refused = "Error: outputSchema (--json-schema) does not apply to Cursor-managed inference, which cannot hold a reply to a JSON Schema"
	exe, rec := grokScript(t, `n=0
if [ -f "$REC/n" ]; then n=$(cat "$REC/n"); fi
n=$((n+1))
echo "$n" > "$REC/n"
printf '%s\n' "$@" > "$REC/args$n"
if [ "$n" = 1 ]; then
  echo '`+refused+`' >&2
  exit 1
fi
printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"result":"{\"decision\":\"refine\"}","usage":{"inputTokens":2,"outputTokens":3}}'`)
	r := baseGrok(t, exe)
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != api.RunSucceeded || string(res.Structured) != `{"decision":"refine"}` {
		t.Fatalf("%+v", res)
	}
	if n := strings.TrimSpace(readRec(t, rec, "n")); n != "2" {
		t.Fatalf("launches: %q", n)
	}
	first := readRec(t, rec, "args1")
	second := readRec(t, rec, "args2")
	if !strings.Contains(first, "--json-schema\n"+r.Schema+"\n") {
		t.Fatalf("first launch should pass the schema flag:\n%s", first)
	}
	if strings.Contains(second, "--json-schema") {
		t.Fatalf("Cursor retry must drop --json-schema:\n%s", second)
	}
	if !strings.Contains(second, r.Schema) || !strings.Contains(second, "Reply with one JSON object") {
		t.Fatalf("retry prompt should carry the schema:\n%s", second)
	}
	b, err := os.ReadFile(r.LogPath)
	if err != nil || !strings.Contains(string(b), "schema fallback:") || !strings.Contains(string(b), "outputSchema") {
		t.Fatalf("transcript %q %v", b, err)
	}
}

func TestGrokRunDoesNotRetryASchemaErrorAfterTheAgentPrintedOutput(t *testing.T) {
	exe, rec := grokScript(t, `n=0
if [ -f "$REC/n" ]; then n=$(cat "$REC/n"); fi
n=$((n+1))
echo "$n" > "$REC/n"
if [ "$n" = 1 ]; then
  echo '{"type":"tool_call","name":"Read"}'
  echo 'Error: outputSchema (--json-schema) does not apply to Cursor' >&2
  exit 1
fi
printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"result":"{\"decision\":\"refine\"}"}'`)
	r := baseGrok(t, exe)
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != api.RunFailed || !strings.Contains(res.Error, "outputSchema") {
		t.Fatalf("%+v", res)
	}
	if n := strings.TrimSpace(readRec(t, rec, "n")); n != "1" {
		t.Fatalf("launches: %q", n)
	}
}

func TestJSONObjectFromText(t *testing.T) {
	raw := jsonObject("Here:\n```json\n{\"decision\":\"refine\",\"summary\":\"a {brace}\"}\n```\n")
	if string(raw) != `{"decision":"refine","summary":"a {brace}"}` {
		t.Fatalf("%s", raw)
	}
	if jsonObject("no object here") != nil {
		t.Fatal("plain text was taken as JSON")
	}
	if jsonObject("{\"decision\":\"reject\"}\n{\"decision\":\"refine\"}") != nil {
		t.Fatal("two objects were treated as one answer")
	}
}

func TestGrokRunDoesNotRetryAnOrdinaryCLIFailure(t *testing.T) {
	exe, rec := fakeClaude(t, `echo x >> "$REC/n"
echo boom >&2
exit 3`)
	script, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exe, []byte(strings.ReplaceAll(string(script), "$REC", rec)), 0o755); err != nil {
		t.Fatal(err)
	}
	r := baseGrok(t, exe)
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != api.RunFailed || !strings.Contains(res.Error, "boom") {
		t.Fatalf("%+v", res)
	}
	if n := strings.TrimSpace(readRec(t, rec, "n")); n != "x" {
		t.Fatalf("launches: %q", n)
	}
}

func TestGrokRunRefusesAnUnknownCLIVersion(t *testing.T) {
	exe, rec := fakeClaude(t, `echo '{"type":"result","subtype":"success","is_error":false,"result":"done"}'`)
	r := baseGrok(t, exe)
	r.Env = []string{"HOME=/Users/u", "PATH=/usr/bin:/bin", "SQUAD_CLI_VERSION=grok 9.0.0"}
	_, err := r.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "no implementation") || !strings.Contains(err.Error(), "9.0.0") {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(filepath.Join(rec, "args")); !os.IsNotExist(statErr) {
		t.Fatal("an unknown version still launched")
	}
	if _, statErr := os.Stat(filepath.Join(r.Dir, ".grok", "sandbox.toml")); !os.IsNotExist(statErr) {
		t.Fatal("an unknown version wrote a sandbox file")
	}
}

func TestGrokRunRefusesAVersionThatIsNotTheLauncher(t *testing.T) {
	exe, rec := fakeClaude(t, `echo '{"type":"result"}'`)
	r := baseGrok(t, exe)
	r.Env = []string{"HOME=/Users/u", "PATH=/usr/bin:/bin", "SQUAD_CLI_VERSION=2026.12.02-8b70b6c"}
	_, err := r.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "not the Grok launcher") {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(filepath.Join(rec, "args")); !os.IsNotExist(statErr) {
		t.Fatal("a non-launcher version still launched")
	}
}

func TestGrokRunRefusesASymlinkedSandboxFile(t *testing.T) {
	exe, _ := fakeClaude(t, `echo '{"type":"result"}'`)
	r := baseGrok(t, exe)
	outside := t.TempDir()
	target := filepath.Join(outside, "sandbox.toml")
	if err := os.WriteFile(target, []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(r.Dir, ".grok"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(r.Dir, ".grok", "sandbox.toml")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Run(context.Background()); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatal(err)
	}
	b, err := os.ReadFile(target)
	if err != nil || string(b) != "secret\n" {
		t.Fatalf("symlink target changed: %q %v", b, err)
	}
}
