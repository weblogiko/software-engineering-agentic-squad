// Package runenv builds the scrubbed environment every child process of the
// Runner gets (ADR 0006). Nothing is inherited by default: only a short
// allow-list of variables is copied, so a token or API key in the Runner's own
// environment can never reach an Agent.
package runenv

import (
	"runtime"
	"sort"
	"strings"
)

// allowed are the variables a CLI needs to start and find its login.
// USER is required on macOS: without it Claude Code cannot find its keychain
// login (verified in the M1a spike).
var allowed = []string{"HOME", "PATH", "USER", "LANG", "LC_ALL", "TMPDIR", "TERM"}

// credentialVars are never passed, whatever else is configured. They are
// listed so a mistake in an allow-list cannot re-admit them, and so tests can
// prove it.
var credentialVars = []string{
	"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN",
	"CURSOR_API_KEY", "GROK_BUILD_API_KEY", "XAI_API_KEY", "OPENAI_API_KEY", "GEMINI_API_KEY", "GOOGLE_API_KEY",
	"GITHUB_TOKEN", "GH_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN",
	"SSH_AUTH_SOCK", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN",
}

// Options tune the environment for one child process.
type Options struct {
	// Extra are additional KEY=VALUE pairs the caller deliberately adds, such
	// as CURSOR_CONFIG_DIR. Credential variables are refused.
	Extra map[string]string
	// APIKeyMode lets the named credential variables through for a platform
	// the user explicitly configured for API-key billing.
	APIKeyMode []string
}

// Scrubbed returns the environment (as KEY=VALUE, sorted) for a child process
// given the parent's environment lookup.
func Scrubbed(getenv func(string) string, o Options) []string {
	out := map[string]string{}
	for _, k := range allowed {
		if v := getenv(k); v != "" {
			out[k] = v
		}
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "linux" {
		if out["PATH"] == "" {
			out["PATH"] = "/usr/bin:/bin"
		}
	}
	for _, k := range o.APIKeyMode {
		if isCredential(k) {
			if v := getenv(k); v != "" {
				out[k] = v
			}
		}
	}
	for k, v := range o.Extra {
		if isCredential(k) {
			continue
		}
		out[k] = v
	}
	env := make([]string, 0, len(out))
	for k, v := range out {
		env = append(env, k+"="+v)
	}
	sort.Strings(env)
	return env
}

// IsCredential reports whether an environment variable name looks like a
// credential. Launchers use it to refuse an environment that was not built by
// Scrubbed.
func IsCredential(k string) bool { return isCredential(k) }

func isCredential(k string) bool {
	for _, c := range credentialVars {
		if strings.EqualFold(c, k) {
			return true
		}
	}
	u := strings.ToUpper(k)
	return strings.HasSuffix(u, "_TOKEN") || strings.HasSuffix(u, "_API_KEY") || strings.HasSuffix(u, "_SECRET") || strings.HasSuffix(u, "_PASSWORD")
}
