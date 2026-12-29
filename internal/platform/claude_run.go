package platform

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/runenv"
)

// Limits that keep one Run bounded whatever the Agent prints.
const (
	maxPromptBytes = 200 << 10
	maxLineBytes   = 32 << 20 // one stream-json line, a large tool result at most
	maxStderrBytes = 64 << 10
)

// maxLogBytes caps the transcript file. Parsing continues past it. A sandbox
// retry keeps counting against the same cap; tests lower it to prove that.
var maxLogBytes = 64 << 20

// ClaudeRun is one headless Claude Run: the OS sandbox on with a deny-read
// list, nothing prompted, no user settings, and a hard spend cap. The command
// line is chosen from `claude --version` (see argsFor). Every field is
// host-controlled; Prompt is the only one that carries untrusted text, and it
// is passed as one argument, never through a shell.
type ClaudeRun struct {
	Exe    string // absolute path of the claude CLI
	Dir    string // the Run's git worktree; must be outside DenyRead
	Prompt string
	Model  string // optional
	// Tools is the tool set the Agent is given (--tools); Allowed is what may
	// run without asking (--allowedTools). In dontAsk mode anything else is denied.
	Tools   []string
	Allowed []string
	// MaxBudgetUSD stops the Run when exceeded. It is required.
	MaxBudgetUSD float64
	// Schema is an optional JSON schema for a validated structured_output.
	Schema string
	// DenyRead are absolute paths the Run must not read: at least the squad
	// home (config.Paths.ProtectedPaths). ~/.ssh is always added.
	DenyRead []string
	// Env is the full environment, built by runenv.Scrubbed.
	Env []string
	// LogPath is where the full transcript (stream-json) is written, 0600.
	LogPath string
	Timeout time.Duration
	// Progress is called for every line the CLI prints, so the caller can
	// renew the Run's lease. It must not block.
	Progress func()
}

func (r ClaudeRun) validate() error {
	switch {
	case !filepath.IsAbs(r.Exe):
		return errors.New("claude run: the claude path must be absolute")
	case !filepath.IsAbs(r.Dir):
		return errors.New("claude run: the worktree path must be absolute")
	case strings.TrimSpace(r.Prompt) == "" || len(r.Prompt) > maxPromptBytes || strings.ContainsRune(r.Prompt, 0):
		return fmt.Errorf("claude run: the prompt must be non-empty, under %d bytes and have no NUL", maxPromptBytes)
	case r.MaxBudgetUSD <= 0:
		return errors.New("claude run: a spend cap (MaxBudgetUSD) is required")
	case r.Timeout <= 0:
		return errors.New("claude run: a timeout is required")
	case len(r.Tools) == 0:
		return errors.New("claude run: the tool set must be explicit")
	case len(r.DenyRead) == 0:
		return errors.New("claude run: the deny-read list must name at least the squad home")
	case r.LogPath == "" || !filepath.IsAbs(r.LogPath):
		return errors.New("claude run: the log path must be absolute")
	}
	for _, t := range r.Tools {
		if t == "" || strings.ContainsAny(t, ", \t\r\n\x00()") {
			return fmt.Errorf("claude run: bad tool name %q", t)
		}
	}
	for _, a := range r.Allowed {
		if a == "" || strings.ContainsAny(a, ",\r\n\x00") {
			return fmt.Errorf("claude run: bad allowed-tool entry %q", a)
		}
	}
	if strings.ContainsAny(r.Model, " \t\r\n\x00") || strings.HasPrefix(r.Model, "-") {
		return fmt.Errorf("claude run: bad model %q", r.Model)
	}
	dir := filepath.Clean(r.Dir)
	for _, d := range r.DenyRead {
		if !filepath.IsAbs(d) || strings.ContainsAny(d, "\r\n\x00") {
			return fmt.Errorf("claude run: deny-read path %q must be absolute", d)
		}
		if within(dir, d) {
			return fmt.Errorf("claude run: the worktree %s is inside the protected path %s", dir, d)
		}
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return fmt.Errorf("claude run: the worktree %s does not exist", dir)
	}
	for _, kv := range r.Env {
		k, _, _ := strings.Cut(kv, "=")
		if runenv.IsCredential(k) {
			return fmt.Errorf("claude run: the environment contains %s; build it with runenv.Scrubbed", k)
		}
	}
	return nil
}

// within reports whether path is dir or below it.
func within(path, dir string) bool {
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// argsFor is the command line for a `claude --version` line, without the
// executable. An unknown version is refused: its flags have not been checked.
func (r ClaudeRun) argsFor(versionLine string) ([]string, error) {
	if err := r.validate(); err != nil {
		return nil, err
	}
	v, err := parseClaudeVersion(versionLine)
	if err != nil {
		return nil, err
	}
	switch {
	case v.String() == "2.1.233":
		return r.claudeV2_1_233()
	case v.String() == "2.1.337":
		return r.claudeV2_1_337()
	default:
		return nil, fmt.Errorf("claude run: no implementation for CLI %s; known versions are 2.1.233 and 2.1.337", v)
	}
}

// claudeV2_1_233 is Claude Code 2.1.233. That build rejects --restricted.
// File tools stay inside the working directory without the flag, and --add-dir
// is how a run would open another directory. These runs do not pass it.
func (r ClaudeRun) claudeV2_1_233() ([]string, error) {
	return r.claudeArgs(false)
}

// claudeV2_1_337 is Claude Code 2.1.337, the build checked in the M1a spike.
// --restricted confines the file tools to the working directories.
func (r ClaudeRun) claudeV2_1_337() ([]string, error) {
	return r.claudeArgs(true)
}

func (r ClaudeRun) claudeArgs(restricted bool) ([]string, error) {
	deny := append([]string{"~/.ssh"}, r.DenyRead...)
	settings, err := json.Marshal(map[string]any{"sandbox": map[string]any{
		"enabled":                  true,
		"autoAllowBashIfSandboxed": true,
		"allowUnsandboxedCommands": false,
		"failIfUnavailable":        true,
		"filesystem":               map[string]any{"denyRead": deny},
	}})
	if err != nil {
		return nil, err
	}
	args := []string{
		"-p", r.Prompt,
		"--output-format", "stream-json", "--verbose",
	}
	if restricted {
		args = append(args, "--restricted")
	}
	args = append(args,
		"--tools", strings.Join(r.Tools, ","),
		"--permission-mode", "dontAsk",
		"--setting-sources", "",
		"--no-session-persistence",
		"--settings", string(settings),
		"--max-budget-usd", strconv.FormatFloat(r.MaxBudgetUSD, 'f', -1, 64),
	)
	if len(r.Allowed) > 0 {
		args = append(args, "--allowedTools", strings.Join(r.Allowed, ","))
	}
	if r.Model != "" {
		args = append(args, "--model", r.Model)
	}
	if r.Schema != "" {
		args = append(args, "--json-schema", r.Schema)
	}
	return args, nil
}

// Usage is what a Run consumed, as the CLI reported it.
type Usage struct {
	TokensIn    int64
	TokensOut   int64
	TokensCache int64 // cache reads and writes together
	USD         float64
	// Measured is false when the CLI reported no cost. Token counts may still
	// be set. Those runs stay in the unmeasured bucket.
	Measured bool
}

// RunResult is the outcome of a Run. Text and Structured are the Agent's own
// words: untrusted, never to be put in a shell command or rendered unescaped.
type RunResult struct {
	Status         string // api.RunSucceeded, RunFailed or RunCancelled
	ExitCode       int
	Error          string
	Text           string
	Structured     json.RawMessage
	Usage          Usage
	Turns          int
	Subtype        string
	TerminalReason string
	Denials        int // tool calls the permission mode refused
	LogPath        string
	LogTruncated   bool
	// stdoutBytes is how much this attempt wrote to stdout. It is not part
	// of the Hub finish request.
	stdoutBytes int
	// stderrText is the start of the CLI's stderr, before the stored error
	// keeps only the first 60 characters. A Grok schema retry reads it,
	// because a startup progress line can hide the refusal.
	stderrText string
	// agentActed is true when stdout has a line from the model or a tool.
	// A system init and the echoed user prompt are not the agent acting.
	agentActed bool
}

// Finish builds the Hub's finish request.
func (r RunResult) Finish() api.RunFinishRequest {
	code := r.ExitCode
	return api.RunFinishRequest{
		Status: r.Status, ExitCode: &code,
		TokensIn: r.Usage.TokensIn, TokensOut: r.Usage.TokensOut, TokensCached: r.Usage.TokensCache,
		USDEstimated: r.Usage.USD, Measured: r.Usage.Measured,
		LogPath: r.LogPath, Error: r.Error,
	}
}

// resultLine is the final object of a stream-json transcript.
type resultLine struct {
	Type           string          `json:"type"`
	Subtype        string          `json:"subtype"`
	IsError        bool            `json:"is_error"`
	TerminalReason string          `json:"terminal_reason"`
	Result         string          `json:"result"`
	StructuredOut  json.RawMessage `json:"structured_output"`
	NumTurns       int             `json:"num_turns"`
	TotalCostUSD   float64         `json:"total_cost_usd"`
	Usage          *struct {
		InputTokens         int64 `json:"input_tokens"`
		OutputTokens        int64 `json:"output_tokens"`
		CacheCreationTokens int64 `json:"cache_creation_input_tokens"`
		CacheReadTokens     int64 `json:"cache_read_input_tokens"`
		// The agent command's stream-json result uses camelCase counts.
		InputCamel      int64 `json:"inputTokens"`
		OutputCamel     int64 `json:"outputTokens"`
		CacheReadCamel  int64 `json:"cacheReadTokens"`
		CacheWriteCamel int64 `json:"cacheWriteTokens"`
	} `json:"usage"`
	PermissionDenials []json.RawMessage `json:"permission_denials"`
	// hasCost is true when the result line carried total_cost_usd. A float
	// cannot tell an omitted cost from a reported zero.
	hasCost bool
}

// Run launches Claude, follows its output until it exits, and returns the
// outcome. A Run that fails, times out or is cancelled still returns a
// result (with Status failed or cancelled); an error means it could not start.
func (r ClaudeRun) Run(ctx context.Context) (RunResult, error) {
	if err := r.validate(); err != nil {
		return RunResult{}, err
	}
	started := time.Now()
	line, err := execVersion(ctx, "claude run", r.Exe, r.Env, r.Timeout)
	if err != nil {
		return probeErr(ctx, r.Timeout, started, err)
	}
	args, err := r.argsFor(line)
	if err != nil {
		return RunResult{}, err
	}
	remain := r.Timeout - time.Since(started)
	if remain <= 0 {
		return RunResult{Status: api.RunFailed, Error: fmt.Sprintf("timed out after %s", r.Timeout)}, nil
	}
	return follow(ctx, "claude run", r.Exe, filepath.Clean(r.Dir), args, r.Env, r.LogPath, remain, r.Progress, false, false, followLog{})
}

// probeErr is the version probe's failure. Cancellation is a cancelled Run,
// the same outcome as cancelling during the agent. Using up the Run's timeout
// is a failed Run. Any other probe error means the Run could not start.
func probeErr(ctx context.Context, timeout time.Duration, started time.Time, err error) (RunResult, error) {
	if ctx.Err() != nil {
		return RunResult{Status: api.RunCancelled, Error: "the Run was cancelled"}, nil
	}
	if time.Since(started) >= timeout {
		return RunResult{Status: api.RunFailed, Error: fmt.Sprintf("timed out after %s", timeout)}, nil
	}
	return RunResult{}, err
}

// followLog is transcript bytes already stored for this Run. A sandbox retry
// appends to the same file and keeps the same cap.
type followLog struct {
	n         int
	truncated bool
}

// follow runs one headless CLI and folds a stream-json transcript into a
// RunResult. label prefixes errors. unmeasuredWithoutCost records the usage
// as unmeasured when the result line has no total_cost_usd: the agent
// command often reports tokens and omits the dollar cost, and an omitted
// cost is not a free run. appendLog continues a transcript that this Run
// already opened. prior is that transcript's cap, so a retry cannot grow
// the file past maxLogBytes or forget an earlier truncation.
func follow(ctx context.Context, label, exe, dir string, args, env []string, logPath string, timeout time.Duration, progress func(), unmeasuredWithoutCost, appendLog bool, prior followLog) (RunResult, error) {
	res := RunResult{LogPath: logPath, LogTruncated: prior.truncated}

	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		return res, fmt.Errorf("%s: log directory: %w", label, err)
	}
	flag := os.O_WRONLY | os.O_CREATE | os.O_EXCL
	if appendLog {
		flag = os.O_WRONLY | os.O_CREATE | os.O_APPEND
	}
	logf, err := os.OpenFile(logPath, flag, 0o600)
	if err != nil {
		return res, fmt.Errorf("%s: open the transcript: %w", label, err)
	}
	defer logf.Close()

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(runCtx, exe, args...)
	cmd.Dir = dir
	cmd.Env = env
	cmd.Stdin = nil // /dev/null: otherwise the CLI waits for input
	cmd.WaitDelay = 5 * time.Second
	ownProcessGroup(cmd)
	var stderr limitedBuf
	stderr.n = maxStderrBytes
	cmd.Stderr = &stderr
	out, err := cmd.StdoutPipe()
	if err != nil {
		return res, err
	}
	if err := cmd.Start(); err != nil {
		return res, fmt.Errorf("%s: start %s: %w", label, exe, err)
	}

	var final *resultLine
	logged := prior.n
	var stdoutBytes int
	var scanErr error
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 0, 64<<10), maxLineBytes)
	for sc.Scan() {
		line := sc.Bytes()
		stdoutBytes += len(line) + 1
		if progress != nil {
			progress()
		}
		if logged+len(line)+1 <= maxLogBytes {
			_, _ = logf.Write(append(append([]byte{}, line...), '\n'))
			logged += len(line) + 1
		} else {
			res.LogTruncated = true
		}
		if !streamPreamble(line) {
			res.agentActed = true
		}
		if bytes.Contains(line, []byte(`"type":"result"`)) {
			var rl resultLine
			if json.Unmarshal(line, &rl) == nil && rl.Type == "result" {
				var cost struct {
					Cost json.RawMessage `json:"total_cost_usd"`
				}
				if json.Unmarshal(line, &cost) == nil && len(cost.Cost) > 0 && string(cost.Cost) != "null" {
					rl.hasCost = true
				}
				final = &rl
			}
		}
	}
	res.stdoutBytes = stdoutBytes
	if err := sc.Err(); err != nil {
		scanErr = err
		cancel() // an unreadable stream: stop the Run
		_, _ = io.Copy(io.Discard, out)
	}
	waitErr := cmd.Wait()
	res.stderrText = stderr.String()
	var ee *exec.ExitError
	if errors.As(waitErr, &ee) {
		res.ExitCode = ee.ExitCode()
	}

	switch {
	case ctx.Err() != nil:
		res.Status, res.Error = api.RunCancelled, "the Run was cancelled"
	case errors.Is(runCtx.Err(), context.DeadlineExceeded):
		res.Status, res.Error = api.RunFailed, fmt.Sprintf("timed out after %s", timeout)
	case scanErr != nil:
		res.Status, res.Error = api.RunFailed, "unreadable output: "+clean(scanErr.Error())
	case final == nil:
		res.Status, res.Error = api.RunFailed, "no result from the CLI"
		if s := strings.TrimSpace(stderr.String()); s != "" {
			res.Error += ": " + clean(s)
		}
	}
	if final != nil {
		res.Text, res.Structured = final.Result, final.StructuredOut
		if string(res.Structured) == "null" {
			res.Structured = nil
		}
		res.Turns, res.Subtype, res.TerminalReason = final.NumTurns, final.Subtype, final.TerminalReason
		res.Denials = len(final.PermissionDenials)
		if final.Usage != nil {
			in, out, cache := final.tokens()
			measured := !unmeasuredWithoutCost || final.hasCost
			usd := final.TotalCostUSD
			if !measured {
				usd = 0
			}
			res.Usage = Usage{TokensIn: in, TokensOut: out, TokensCache: cache, USD: usd, Measured: measured}
		}
		if res.Status == "" {
			switch {
			case final.IsError || res.ExitCode != 0:
				res.Status = api.RunFailed
				res.Error = "the CLI reported an error: " + clean(firstNonEmpty(final.Subtype, final.TerminalReason, "error"))
			default:
				res.Status = api.RunSucceeded
			}
		}
	}
	return res, nil
}

// tokens prefers the snake_case counts Claude prints. When those are all
// zero, it uses the camelCase counts the agent command prints.
func (r *resultLine) tokens() (in, out, cache int64) {
	if r == nil || r.Usage == nil {
		return 0, 0, 0
	}
	u := r.Usage
	in, out = u.InputTokens, u.OutputTokens
	cache = u.CacheCreationTokens + u.CacheReadTokens
	if in == 0 && out == 0 && cache == 0 {
		in, out = u.InputCamel, u.OutputCamel
		cache = u.CacheReadCamel + u.CacheWriteCamel
	}
	return in, out, cache
}

// streamPreamble reports a CLI envelope written before the model acts.
// Grok prints a system init and the user prompt, then may refuse
// --json-schema without the model having run. Any other line, including
// one that is not JSON, counts as the agent having acted.
func streamPreamble(line []byte) bool {
	if len(bytes.TrimSpace(line)) == 0 {
		return true
	}
	var head struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(line, &head) != nil || head.Type == "" {
		return false
	}
	return head.Type == "system" || head.Type == "user"
}

func firstNonEmpty(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}

// limitedBuf keeps the first n bytes written and drops the rest.
type limitedBuf struct {
	b bytes.Buffer
	n int
}

func (l *limitedBuf) Write(p []byte) (int, error) {
	if room := l.n - l.b.Len(); room > 0 {
		l.b.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (l *limitedBuf) String() string { return l.b.String() }
