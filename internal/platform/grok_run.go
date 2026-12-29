package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/runenv"
)

// GrokRun is one headless run of the agent command (the Grok launcher).
// The prompt is one argument, never a shell. Tools are an allowlist.
// Permission mode is auto, so a tool call that is not already allowed or
// denied is checked before it runs. A headless run refuses a call that
// check will not allow. Deny rules block the squad home and ~/.ssh for
// Read, Edit, Write and Grep. There is no --sandbox profile.
// Grok has no spend-cap flag; the Run's timeout and the Hub's daily budget
// are the limits. Every field is host-controlled except Prompt.
type GrokRun struct {
	Exe    string // absolute path of the agent command
	Dir    string // the Run's working directory; must be outside DenyRead
	Prompt string
	Model  string // optional
	// Tools and Allowed use the same names as ClaudeRun (Read, Edit, Write,
	// Glob, Grep, Bash). They are translated to the agent command's names.
	Tools   []string
	Allowed []string
	Schema  string
	// omitSchema drops --json-schema. Cursor-managed inference rejects that
	// flag, so the retry puts the schema in the prompt and reads the JSON
	// object from the reply.
	omitSchema bool
	// DenyRead are absolute paths the Run must not read: at least the squad
	// home. ~/.ssh is always added.
	DenyRead []string
	Env      []string
	LogPath  string
	Timeout  time.Duration
	Progress func()
}

func (r GrokRun) validate() error {
	switch {
	case !filepath.IsAbs(r.Exe):
		return errors.New("grok run: the agent path must be absolute")
	case !filepath.IsAbs(r.Dir):
		return errors.New("grok run: the worktree path must be absolute")
	case strings.TrimSpace(r.Prompt) == "" || len(r.Prompt) > maxPromptBytes || strings.ContainsRune(r.Prompt, 0):
		return fmt.Errorf("grok run: the prompt must be non-empty, under %d bytes and have no NUL", maxPromptBytes)
	case r.Timeout <= 0:
		return errors.New("grok run: a timeout is required")
	case len(r.Tools) == 0:
		return errors.New("grok run: the tool set must be explicit")
	case len(r.DenyRead) == 0:
		return errors.New("grok run: the deny-read list must name at least the squad home")
	case r.LogPath == "" || !filepath.IsAbs(r.LogPath):
		return errors.New("grok run: the log path must be absolute")
	}
	for _, t := range r.Tools {
		if _, err := grokToolName(t); err != nil {
			return err
		}
	}
	for _, a := range r.Allowed {
		if _, _, err := grokAllow(a); err != nil {
			return err
		}
	}
	if strings.ContainsAny(r.Model, " \t\r\n\x00") || strings.HasPrefix(r.Model, "-") {
		return fmt.Errorf("grok run: bad model %q", r.Model)
	}
	dir := filepath.Clean(r.Dir)
	for _, d := range r.DenyRead {
		if !filepath.IsAbs(d) || strings.ContainsAny(d, "\r\n\x00()*?[]") {
			return fmt.Errorf("grok run: deny-read path %q must be an absolute path", d)
		}
		if within(dir, d) {
			return fmt.Errorf("grok run: the worktree %s is inside the protected path %s", dir, d)
		}
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return fmt.Errorf("grok run: the worktree %s does not exist", dir)
	}
	for _, kv := range r.Env {
		k, _, _ := strings.Cut(kv, "=")
		if runenv.IsCredential(k) {
			return fmt.Errorf("grok run: the environment contains %s; build it with runenv.Scrubbed", k)
		}
	}
	return nil
}

// grokToolName maps a Claude tool name to one the agent command allowlists.
// An unknown name is refused: a --tools entry the CLI does not know leaves
// every other tool available.
func grokToolName(name string) (string, error) {
	switch name {
	case "Read", "Grep", "Glob", "Write":
		return name, nil
	case "Edit":
		return "StrReplace", nil
	case "Bash":
		return "Shell", nil
	default:
		if name == "" || strings.ContainsAny(name, ", \t\r\n\x00()") {
			return "", fmt.Errorf("grok run: bad tool name %q", name)
		}
		return "", fmt.Errorf("grok run: tool %q has no Grok equivalent", name)
	}
}

// grokAllow maps one Claude allowed-tool entry to a --allow rule. Glob has
// no permission prefix; it is a read-only tool and needs no rule. A Bash
// prefix is not pre-approved: permission mode auto checks that command
// before it runs. The bool is false when the entry is intentionally dropped.
func grokAllow(a string) (string, bool, error) {
	if a == "" || strings.ContainsAny(a, ",\r\n\x00") {
		return "", false, fmt.Errorf("grok run: bad allowed-tool entry %q", a)
	}
	switch a {
	case "Read", "Edit", "Write", "Grep":
		return a, true, nil
	case "Glob":
		return "", false, nil
	}
	if strings.HasPrefix(a, "Bash(") && strings.HasSuffix(a, ")") && len(a) > len("Bash()") {
		return "", false, nil
	}
	return "", false, fmt.Errorf("grok run: bad allowed-tool entry %q", a)
}

// Args is the command line for grok 2.0.15, 2.0.21 and 2.0.30, without the
// executable. Those builds accept the same flags. Run reads `agent --version`
// and calls this only for those versions. Shell commands are not passed as
// --allow; --permission-mode auto checks each one before it runs.
func (r GrokRun) Args() ([]string, error) {
	if err := r.validate(); err != nil {
		return nil, err
	}
	tools := make([]string, len(r.Tools))
	for i, t := range r.Tools {
		name, err := grokToolName(t)
		if err != nil {
			return nil, err
		}
		tools[i] = name
	}
	args := []string{
		"-p", r.Prompt,
		"--output-format", "stream-json",
		"--permission-mode", "auto",
		"--no-auto-update",
		"--no-memory",
		"--no-plan",
		"--no-subagents",
		"--disable-web-search",
		"--verbatim",
		"--cwd", filepath.Clean(r.Dir),
		"--tools", strings.Join(tools, ","),
	}
	for _, a := range r.Allowed {
		rule, ok, err := grokAllow(a)
		if err != nil {
			return nil, err
		}
		if ok {
			args = append(args, "--allow", rule)
		}
	}
	for _, rule := range r.denyRules() {
		args = append(args, "--deny", rule)
	}
	if r.Model != "" {
		args = append(args, "--model", r.Model)
	}
	if r.Schema != "" && !r.omitSchema {
		args = append(args, "--json-schema", r.Schema)
	}
	return args, nil
}

// schemaPrompt is the retry prompt: the same instruction, then the schema the
// CLI would not accept as --json-schema. ok is false when that would pass
// the prompt-size limit.
func (r GrokRun) schemaPrompt() (string, bool) {
	const lead = "\n\nReply with one JSON object and no other text. It must match this JSON Schema:\n"
	if r.Schema == "" || len(r.Prompt)+len(lead)+len(r.Schema)+1 > maxPromptBytes {
		return "", false
	}
	return r.Prompt + lead + r.Schema + "\n", true
}

func (r GrokRun) denyRules() []string {
	var rules []string
	for _, p := range r.protectedPaths() {
		for _, kind := range []string{"Read", "Edit", "Write", "Grep"} {
			rules = append(rules, kind+"("+p+"/**)")
		}
	}
	return rules
}

func (r GrokRun) protectedPaths() []string {
	paths := []string{"~/.ssh"}
	if home := envValue(r.Env, "HOME"); home != "" {
		paths = append(paths, filepath.Join(home, ".ssh"))
	}
	return append(paths, r.DenyRead...)
}

func envValue(env []string, key string) string {
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if ok && k == key {
			return v
		}
	}
	return ""
}

// Run launches the agent command. A Run that fails, times out or is
// cancelled still returns a result; an error means it could not start.
func (r GrokRun) Run(ctx context.Context) (RunResult, error) {
	if err := r.validate(); err != nil {
		return RunResult{}, err
	}
	started := time.Now()
	line, err := execVersion(ctx, "grok run", r.Exe, r.Env, r.Timeout)
	if err != nil {
		return probeErr(ctx, r.Timeout, started, err)
	}
	v, err := parseGrokVersion(line)
	if err != nil {
		return RunResult{}, err
	}
	if r.Timeout-time.Since(started) <= 0 {
		return RunResult{Status: api.RunFailed, Error: fmt.Sprintf("timed out after %s", r.Timeout)}, nil
	}
	switch {
	case supportedGrok(v):
		return r.runGrok2015(ctx, started)
	default:
		return RunResult{}, fmt.Errorf("grok run: no implementation for CLI %s; known versions are %s", v, grokVersionList)
	}
}

// runGrok2015 launches grok 2.0.15, 2.0.21 and 2.0.30. Those builds accept
// --json-schema, and Cursor-managed inference rejects it before the agent
// starts. The retry drops the flag, puts the schema in the prompt, and reads
// the JSON object from the reply.
func (r GrokRun) runGrok2015(ctx context.Context, started time.Time) (RunResult, error) {
	if err := r.validate(); err != nil {
		return RunResult{}, err
	}
	omitSchema := false
	appendLog := false
	schemaRetried := false
	prior := followLog{}
	var res RunResult
	for {
		run := r
		run.omitSchema = omitSchema
		if omitSchema {
			prompt, ok := r.schemaPrompt()
			if !ok {
				return res, nil
			}
			run.Prompt = prompt
		}
		args, err := run.Args()
		if err != nil {
			if appendLog {
				return res, err
			}
			return RunResult{}, err
		}
		// The attempts share one timeout, including the version probe. A second
		// full budget would let the run last almost twice as long as r.Timeout.
		budget := r.Timeout - time.Since(started)
		if budget <= 0 {
			if appendLog {
				return res, nil
			}
			return RunResult{Status: api.RunFailed, Error: fmt.Sprintf("timed out after %s", r.Timeout)}, nil
		}
		res, err = follow(ctx, "grok run", r.Exe, filepath.Clean(r.Dir), args, r.Env, r.LogPath, budget, r.Progress, true, appendLog, prior)
		if err != nil {
			return res, err
		}
		if omitSchema {
			res = withStructuredFromText(res, r.Schema)
		}
		if res.LogTruncated {
			prior.truncated = true
		}
		switch {
		case !schemaRetried && r.canFallbackSchema(res):
			// Cursor-managed inference rejects --json-schema before the model
			// acts. A startup progress line and the echoed prompt can come
			// first. Retry once without that flag. The schema is in the
			// prompt, and the JSON object is read from the reply.
			if _, ok := r.schemaPrompt(); !ok {
				return res, nil
			}
			schemaRetried = true
			omitSchema = true
			if err := appendFallbackNote(res.LogPath, "schema fallback", res.Error, &prior); err != nil {
				return res, nil
			}
			appendLog = true
		default:
			return res, nil
		}
	}
}

// canFallbackSchema is the startup refusal from Cursor-managed inference.
// The model has not acted. A later attempt drops --json-schema only, not
// the tool allowlist.
func (r GrokRun) canFallbackSchema(res RunResult) bool {
	return r.Schema != "" && !r.omitSchema && schemaRefused(res)
}

// schemaRefused reports the CLI stopped before the model acted because
// --json-schema does not apply to Cursor-managed inference. Grok 2.0.21
// and 2.0.30 write a startup progress line before that refusal, and they
// echo a system init and the user prompt first. The stored error keeps only
// the first 60 characters of stderr, so the progress line hides the refusal
// there. The check reads the full stderr and ignores that echo.
func schemaRefused(res RunResult) bool {
	return res.Status == api.RunFailed && !res.agentActed &&
		strings.Contains(res.stderrText, "outputSchema") && strings.Contains(res.stderrText, "Cursor")
}

// appendFallbackNote records why an attempt was skipped. A note that would
// cross maxLogBytes is omitted and the cap is marked used.
func appendFallbackNote(path, kind, warning string, prior *followLog) error {
	line := kind + ": " + warning + "\n"
	if prior.n+len(line) > maxLogBytes {
		prior.truncated = true
		return nil
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.WriteString(line); err != nil {
		return err
	}
	prior.n += len(line)
	return nil
}

// withStructuredFromText fills Structured from the reply when the CLI did
// not return structured_output. Cursor-managed inference has no schema flag,
// so the object is in the result text.
func withStructuredFromText(res RunResult, schema string) RunResult {
	if schema == "" || len(res.Structured) > 0 {
		return res
	}
	if raw := jsonObject(res.Text); raw != nil {
		res.Structured = raw
	}
	return res
}

// jsonObject returns the only JSON object in text, including one wrapped in
// a markdown fence. It returns nil when the text has no object or more than
// one: a reply that offers two objects does not say which is the answer.
func jsonObject(text string) json.RawMessage {
	s := strings.TrimSpace(text)
	if strings.HasPrefix(s, "```") {
		rest := strings.TrimPrefix(s, "```")
		rest = strings.TrimPrefix(rest, "json")
		rest = strings.TrimPrefix(rest, "JSON")
		if i := strings.LastIndex(rest, "```"); i >= 0 {
			rest = rest[:i]
		}
		s = strings.TrimSpace(rest)
	}
	var found json.RawMessage
	for i := 0; i < len(s); {
		if s[i] != '{' {
			i++
			continue
		}
		raw := scanObject(s[i:])
		if raw == nil {
			i++
			continue
		}
		if found != nil {
			return nil
		}
		found = raw
		i += len(raw)
	}
	return found
}

// scanObject returns the JSON object at the start of s when the braces
// balance and the bytes are valid JSON.
func scanObject(s string) json.RawMessage {
	if s == "" || s[0] != '{' {
		return nil
	}
	depth := 0
	inStr := false
	esc := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if inStr {
			if esc {
				esc = false
				continue
			}
			switch c {
			case '\\':
				esc = true
			case '"':
				inStr = false
			}
			continue
		}
		switch c {
		case '"':
			inStr = true
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				raw := json.RawMessage(s[:i+1])
				if json.Valid(raw) {
					return raw
				}
				return nil
			}
		}
	}
	return nil
}
