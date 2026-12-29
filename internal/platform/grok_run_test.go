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
	args, err := r.Args()
	if err != nil {
		t.Fatal(err)
	}
	if args[0] != "-p" || args[1] != r.Prompt {
		t.Fatalf("prompt must be the single argument after -p, got %q", args[:2])
	}
	joined := "\n" + strings.Join(args, "\n") + "\n"
	for _, want := range []string{
		"\n--output-format\nstream-json\n",
		"\n--permission-mode\nauto\n",
		"\n--no-auto-update\n",
		"\n--no-memory\n",
		"\n--no-plan\n",
		"\n--no-subagents\n",
		"\n--disable-web-search\n",
		"\n--verbatim\n",
		"\n--cwd\n" + r.Dir + "\n",
		"\n--tools\nRead,StrReplace,Write,Glob,Grep,Shell\n",
		"\n--allow\nRead\n",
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
	if strings.Contains(joined, "--yolo") || strings.Contains(joined, "bypassPermissions") || strings.Contains(joined, "--always-approve") || strings.Contains(joined, "--sandbox") || strings.Contains(joined, "--allow\nBash(") {
		t.Fatalf("the run skips the command check or passes a sandbox:\n%s", joined)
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
		if _, err := r.Args(); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestGrokRunParsesTheAgentResult(t *testing.T) {
	exe, rec := fakeClaude(t, `echo '{"type":"result","subtype":"success","is_error":false,"result":"done","num_turns":2,"usage":{"inputTokens":3,"outputTokens":4,"cacheReadTokens":5,"cacheWriteTokens":6},"structured_output":{"decision":"refine"}}'`)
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
	if _, err := os.Stat(filepath.Join(r.Dir, ".grok", "sandbox.toml")); !os.IsNotExist(err) {
		t.Fatalf("a sandbox file was written: %v", err)
	}
	args := readRec(t, rec, "args")
	if strings.Contains(args, "--sandbox\n") || !strings.Contains(args, "--permission-mode\nauto\n") {
		t.Fatalf("args:\n%s", args)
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

func TestGrokRunRetriesWhenAStartupLineHidesTheSchemaRefusal(t *testing.T) {
	const refused = "grok: still waiting for the background service to start (5s)\nError: outputSchema (--json-schema) does not apply to Cursor-managed inference, which cannot hold a reply to a JSON Schema"
	exe, rec := grokScript(t, `n=0
if [ -f "$REC/n" ]; then n=$(cat "$REC/n"); fi
n=$((n+1))
echo "$n" > "$REC/n"
printf '%s\n' "$@" > "$REC/args$n"
if [ "$n" = 1 ]; then
  echo '{"type":"system","subtype":"init","permissionMode":"default"}'
  echo '{"type":"user","message":{"role":"user","content":[{"type":"text","text":"Decide."}]}}'
  printf '%s\n' '`+refused+`' >&2
  exit 1
fi
printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"result":"{\"decision\":\"needs_human\"}","usage":{"inputTokens":2,"outputTokens":3}}'`)
	r := baseGrok(t, exe)
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != api.RunSucceeded || string(res.Structured) != `{"decision":"needs_human"}` {
		t.Fatalf("%+v", res)
	}
	if n := strings.TrimSpace(readRec(t, rec, "n")); n != "2" {
		t.Fatalf("launches: %q", n)
	}
	second := readRec(t, rec, "args2")
	if strings.Contains(second, "--json-schema") || !strings.Contains(second, r.Schema) {
		t.Fatalf("retry argv:\n%s", second)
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

func TestGrokRunLaunchesVersion2021(t *testing.T) {
	testGrokRunLaunchesCheckedVersion(t, "grok 2.0.21 (87734434fd21, public 1.0.112) [unified]")
}

func TestGrokRunLaunchesVersion2030(t *testing.T) {
	testGrokRunLaunchesCheckedVersion(t, "grok 2.0.30 (29e2cd0dffd3, public 1.0.121) [unified]")
}

func testGrokRunLaunchesCheckedVersion(t *testing.T, version string) {
	t.Helper()
	exe, rec := fakeClaude(t, `echo '{"type":"result","subtype":"success","is_error":false,"result":"done","num_turns":2,"usage":{"inputTokens":3,"outputTokens":4,"cacheReadTokens":5,"cacheWriteTokens":6},"structured_output":{"decision":"refine"}}'`)
	r := baseGrok(t, exe)
	r.Env = []string{"HOME=/Users/u", "PATH=/usr/bin:/bin", "SQUAD_CLI_VERSION=" + version}
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != api.RunSucceeded || res.Text != "done" {
		t.Fatalf("%+v", res)
	}
	args := readRec(t, rec, "args")
	for _, want := range []string{"--no-auto-update\n", "--permission-mode\nauto\n", "--json-schema\n"} {
		if !strings.Contains(args, want) {
			t.Errorf("missing %q in\n%s", want, args)
		}
	}
	if strings.Contains(args, "--sandbox\n") {
		t.Fatalf("sandbox flag:\n%s", args)
	}
}

func TestGrokRunRefusesAnUnknownCLIVersion(t *testing.T) {
	exe, rec := fakeClaude(t, `echo '{"type":"result","subtype":"success","is_error":false,"result":"done"}'`)
	r := baseGrok(t, exe)
	r.Env = []string{"HOME=/Users/u", "PATH=/usr/bin:/bin", "SQUAD_CLI_VERSION=grok 9.0.0"}
	_, err := r.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "no implementation") || !strings.Contains(err.Error(), "9.0.0") || !strings.Contains(err.Error(), grokVersionList) {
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
