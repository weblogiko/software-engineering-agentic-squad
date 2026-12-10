package platform

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/runenv"
)

// GrokRun is one headless run of the agent command (the Grok launcher).
// The prompt is one argument, never a shell. Tools are an allowlist, permission
// mode is dontAsk, and a sandbox profile written for this run denies the
// squad home and ~/.ssh. Grok has no spend-cap flag; the Run's timeout and
// the Hub's daily budget are the limits. Every field is host-controlled
// except Prompt.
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
// no permission prefix; it is a read-only tool and needs no rule. The bool
// is false when the entry is intentionally dropped.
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
		return a, true, nil
	}
	return "", false, fmt.Errorf("grok run: bad allowed-tool entry %q", a)
}

// Args is the grok 2.0.15 command line, without the executable. profile is
// the sandbox profile name, usually one installSandbox just wrote. Run reads
// `agent --version` and calls this only for that version.
func (r GrokRun) Args(profile string) ([]string, error) {
	if err := r.validate(); err != nil {
		return nil, err
	}
	if profile == "" || strings.ContainsAny(profile, " \t\r\n\x00") || strings.HasPrefix(profile, "-") {
		return nil, fmt.Errorf("grok run: bad sandbox profile %q", profile)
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
		"--permission-mode", "dontAsk",
		"--no-auto-update",
		"--no-memory",
		"--no-plan",
		"--no-subagents",
		"--disable-web-search",
		"--verbatim",
		"--sandbox", profile,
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

// Run launches the agent command. It writes a sandbox profile into the
// worktree for this run and removes that file before returning, so a later
// commit does not pick it up. A Run that fails, times out or is cancelled
// still returns a result; an error means it could not start.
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
		return RunResult{}, fmt.Errorf("grok run: no implementation for CLI %s; the known version is 2.0.15", v)
	}
}

// runGrok2015 launches grok 2.0.15. That build accepts --json-schema, and
// Cursor-managed inference rejects it before the agent starts. The retry
// drops the flag, puts the schema in the prompt, and reads the JSON object
// from the reply.
func (r GrokRun) runGrok2015(ctx context.Context, started time.Time) (RunResult, error) {
	if err := r.validate(); err != nil {
		return RunResult{}, err
	}
	profile, cleanup, err := r.installSandbox()
	if err != nil {
		return RunResult{}, err
	}
	if cleanup != nil {
		defer cleanup()
	}
	omitSchema := false
	appendLog := false
	sandboxRetried := false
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
		args, err := run.Args(profile)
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
		case !sandboxRetried && r.canFallbackSandbox(res):
			// A custom profile with a deny list refuses to start when the
			// kernel cannot enforce it (Landlock missing on Linux, bubblewrap
			// missing for the deny mounts). A built-in profile warns and
			// continues. Retry once with workspace so a read-only Run is not
			// dead on that machine. The --deny permission rules are still
			// passed. The first warning is written into the transcript.
			sandboxRetried = true
			profile = "workspace"
			if err := appendFallbackNote(res.LogPath, "sandbox fallback", res.Error, &prior); err != nil {
				return res, nil
			}
			appendLog = true
		case !schemaRetried && r.canFallbackSchema(res):
			// Cursor-managed inference rejects --json-schema before the agent
			// starts. Retry once without that flag. The schema is in the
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

// canFallbackSandbox is the startup refusal that a built-in profile can
// survive. It is not a retry after the agent has acted, and it is not a
// retry for a run that can execute shell commands: workspace drops the
// kernel deny list, and the --deny rules do not cover Shell, so go test
// could read the protected paths.
func (r GrokRun) canFallbackSandbox(res RunResult) bool {
	return sandboxRefused(res) && res.stdoutBytes == 0 && !r.allowsShell()
}

// canFallbackSchema is the startup refusal from Cursor-managed inference.
// The agent has not acted: stdout is still empty. A later attempt drops
// --json-schema only, not the sandbox or the tool allowlist.
func (r GrokRun) canFallbackSchema(res RunResult) bool {
	return r.Schema != "" && !r.omitSchema && schemaRefused(res)
}

// schemaRefused reports the CLI stopped before a result because
// --json-schema does not apply to Cursor-managed inference. The stored
// error keeps only the first 60 characters of stderr.
func schemaRefused(res RunResult) bool {
	return res.Status == api.RunFailed && res.stdoutBytes == 0 &&
		strings.Contains(res.Error, "outputSchema") && strings.Contains(res.Error, "Cursor")
}

// allowsShell reports a tool list or allow rule that can run a shell command.
func (r GrokRun) allowsShell() bool {
	for _, t := range r.Tools {
		if t == "Bash" {
			return true
		}
	}
	for _, a := range r.Allowed {
		if strings.HasPrefix(a, "Bash(") {
			return true
		}
	}
	return false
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

// sandboxRefused reports the CLI stopped before a result because the
// requested sandbox could not be applied.
func sandboxRefused(res RunResult) bool {
	return res.Status == api.RunFailed && strings.Contains(res.Error, "sandbox could not be applied")
}

// installSandbox writes this run's sandbox profile into the worktree and
// returns its name. A repository file is not a profile we will run: the
// built-in workspace profile can read the whole host, and a project file can
// replace a custom name. An existing regular file is kept, our profile is
// appended for the run, and the original bytes are restored before return.
// A symlink is refused so the write cannot land outside the worktree.
func (r GrokRun) installSandbox() (profile string, cleanup func(), err error) {
	dir := filepath.Join(filepath.Clean(r.Dir), ".grok")
	path := filepath.Join(dir, "sandbox.toml")
	if err := refuseSymlink(dir); err != nil {
		return "", nil, err
	}
	if err := refuseSymlink(path); err != nil {
		return "", nil, err
	}
	var id [4]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", nil, fmt.Errorf("grok run: sandbox profile: %w", err)
	}
	name := "squad" + hex.EncodeToString(id[:])
	body := []byte(sandboxTOML(name, r.protectedPaths()))

	fi, err := os.Lstat(path)
	if err != nil && !os.IsNotExist(err) {
		return "", nil, fmt.Errorf("grok run: sandbox profile: %w", err)
	}
	if err == nil {
		if !fi.Mode().IsRegular() {
			return "", nil, fmt.Errorf("grok run: %s is not a regular file", path)
		}
		original, err := os.ReadFile(path)
		if err != nil {
			return "", nil, fmt.Errorf("grok run: sandbox profile: %w", err)
		}
		merged := append([]byte{}, original...)
		if len(merged) > 0 && merged[len(merged)-1] != '\n' {
			merged = append(merged, '\n')
		}
		merged = append(merged, body...)
		if err := os.WriteFile(path, merged, 0o600); err != nil {
			return "", nil, fmt.Errorf("grok run: sandbox profile: %w", err)
		}
		if err := sandboxStaysInWorktree(r.Dir, path); err != nil {
			_ = os.WriteFile(path, original, fi.Mode().Perm())
			return "", nil, err
		}
		return name, func() { _ = os.WriteFile(path, original, fi.Mode().Perm()) }, nil
	}

	dirInfo, dirErr := os.Lstat(dir)
	createdDir := os.IsNotExist(dirErr)
	if dirErr != nil && !createdDir {
		return "", nil, fmt.Errorf("grok run: sandbox profile: %w", dirErr)
	}
	if dirErr == nil && !dirInfo.IsDir() {
		return "", nil, fmt.Errorf("grok run: %s is not a directory", dir)
	}
	if createdDir {
		if err := os.Mkdir(dir, 0o700); err != nil {
			return "", nil, fmt.Errorf("grok run: sandbox profile: %w", err)
		}
	}
	if err := os.WriteFile(path, body, 0o600); err != nil {
		if createdDir {
			_ = os.Remove(dir)
		}
		return "", nil, fmt.Errorf("grok run: sandbox profile: %w", err)
	}
	if err := sandboxStaysInWorktree(r.Dir, path); err != nil {
		_ = os.Remove(path)
		if createdDir {
			_ = os.Remove(dir)
		}
		return "", nil, err
	}
	return name, func() {
		_ = os.Remove(path)
		if createdDir {
			_ = os.Remove(dir)
		}
	}, nil
}

func refuseSymlink(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("grok run: sandbox profile: %w", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("grok run: %s is a symlink; refusing to write a sandbox profile through it", path)
	}
	return nil
}

func sandboxStaysInWorktree(work, path string) error {
	root, err := filepath.EvalSymlinks(work)
	if err != nil {
		return fmt.Errorf("grok run: sandbox profile: %w", err)
	}
	got, err := filepath.EvalSymlinks(path)
	if err != nil {
		return fmt.Errorf("grok run: sandbox profile: %w", err)
	}
	rel, err := filepath.Rel(root, got)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("grok run: sandbox profile %s is outside the worktree", path)
	}
	return nil
}

func sandboxTOML(name string, deny []string) string {
	var b strings.Builder
	b.WriteString("[profiles." + name + "]\n")
	b.WriteString("extends = \"workspace\"\n")
	b.WriteString("deny = [\n")
	for _, p := range deny {
		b.WriteString("  " + strconv.Quote(p) + ",\n")
	}
	b.WriteString("]\n")
	return b.String()
}
