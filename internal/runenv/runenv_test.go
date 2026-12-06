package runenv

import (
	"strings"
	"testing"
)

func envOf(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func toMap(env []string) map[string]string {
	out := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		out[k] = v
	}
	return out
}

func TestOnlyTheAllowListIsCopied(t *testing.T) {
	parent := map[string]string{
		"HOME": "/home/u", "PATH": "/usr/bin", "USER": "u", "LANG": "en_US.UTF-8", "TERM": "xterm",
		"EDITOR": "vim", "SECRET_THING": "x", "SQUAD_HOME": "/home/u/.squad", "PWD": "/somewhere",
	}
	got := toMap(Scrubbed(envOf(parent), Options{}))
	for _, k := range []string{"HOME", "PATH", "USER", "LANG", "TERM"} {
		if got[k] != parent[k] {
			t.Errorf("%s missing", k)
		}
	}
	for _, k := range []string{"EDITOR", "SECRET_THING", "SQUAD_HOME", "PWD"} {
		if _, ok := got[k]; ok {
			t.Errorf("%s must not be inherited", k)
		}
	}
}

func TestUserIsKeptForTheMacOSKeychainLogin(t *testing.T) {
	// Found in the M1a spike: without USER, Claude Code on macOS cannot find
	// its subscription login.
	got := toMap(Scrubbed(envOf(map[string]string{"HOME": "/h", "PATH": "/p", "USER": "alice"}), Options{}))
	if got["USER"] != "alice" {
		t.Fatal("USER must be passed")
	}
}

func TestCredentialsNeverPassed(t *testing.T) {
	parent := map[string]string{"PATH": "/usr/bin", "HOME": "/h"}
	creds := []string{"ANTHROPIC_API_KEY", "CURSOR_API_KEY", "GROK_BUILD_API_KEY", "GH_TOKEN", "GITHUB_TOKEN",
		"CLAUDE_CODE_OAUTH_TOKEN", "OPENAI_API_KEY", "SSH_AUTH_SOCK", "AWS_SECRET_ACCESS_KEY", "MY_SERVICE_TOKEN"}
	for _, k := range creds {
		parent[k] = "do-not-leak"
	}
	env := Scrubbed(envOf(parent), Options{})
	for _, kv := range env {
		if strings.Contains(kv, "do-not-leak") {
			t.Fatalf("credential leaked: %s", strings.Split(kv, "=")[0])
		}
	}
}

func TestExtraCannotSmuggleCredentials(t *testing.T) {
	env := toMap(Scrubbed(envOf(map[string]string{"PATH": "/p", "HOME": "/h"}), Options{Extra: map[string]string{
		"CURSOR_CONFIG_DIR": "/runner/cursor", "GH_TOKEN": "x", "ANYTHING_API_KEY": "y", "db_password": "z",
	}}))
	if env["CURSOR_CONFIG_DIR"] != "/runner/cursor" {
		t.Fatal("a plain extra variable must pass")
	}
	for _, k := range []string{"GH_TOKEN", "ANYTHING_API_KEY", "db_password"} {
		if _, ok := env[k]; ok {
			t.Errorf("%s must be refused", k)
		}
	}
}

func TestAPIKeyModeIsExplicitAndLimitedToTheNamedVariable(t *testing.T) {
	parent := map[string]string{"PATH": "/p", "HOME": "/h", "ANTHROPIC_API_KEY": "claude-key", "CURSOR_API_KEY": "cursor-key", "NOT_A_CREDENTIAL": "v"}
	env := toMap(Scrubbed(envOf(parent), Options{APIKeyMode: []string{"ANTHROPIC_API_KEY", "NOT_A_CREDENTIAL"}}))
	if env["ANTHROPIC_API_KEY"] != "claude-key" {
		t.Fatal("the opted-in key must pass")
	}
	if _, ok := env["CURSOR_API_KEY"]; ok {
		t.Fatal("other keys stay out")
	}
	if _, ok := env["NOT_A_CREDENTIAL"]; ok {
		t.Fatal("APIKeyMode must only carry credential variables")
	}
}

func TestPathFallbackAndSortedOutput(t *testing.T) {
	env := Scrubbed(envOf(map[string]string{"HOME": "/h"}), Options{})
	m := toMap(env)
	if m["PATH"] == "" {
		t.Fatal("a PATH fallback is needed")
	}
	for i := 1; i < len(env); i++ {
		if env[i-1] > env[i] {
			t.Fatalf("not sorted: %v", env)
		}
	}
}
