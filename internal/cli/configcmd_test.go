package cli

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/config"
)

func configEnv(t *testing.T) (*Env, *strings.Builder, *strings.Builder, config.Paths) {
	t.Helper()
	home := t.TempDir()
	var out, errb strings.Builder
	e := &Env{
		Stdin: strings.NewReader(""), Stdout: &out, Stderr: &errb,
		Getenv: func(k string) string {
			return map[string]string{"SQUAD_HOME": home, "ANTHROPIC_API_KEY": "sk-secret"}[k]
		},
		UserHome:   func() (string, error) { return t.TempDir(), nil },
		IsTerminal: func() bool { return false },
		LookPath:   func(string) (string, error) { return "/usr/local/bin/claude", nil },
		Exec: func(_ context.Context, _ string, args []string, env []string) ([]byte, int, error) {
			for _, kv := range env {
				if strings.Contains(kv, "sk-secret") {
					t.Error("an API key reached a child process")
				}
			}
			switch strings.Join(args, " ") {
			case "auth status --json":
				return []byte(`{"loggedIn":true,"authMethod":"claude.ai"}`), 0, nil
			case "--version":
				return []byte("grok 2.0.15\n"), 0, nil
			case "status --format json":
				return []byte(`{"isAuthenticated":true}`), 0, nil
			}
			return nil, 127, errors.New("unexpected command")
		},
	}
	p, err := e.Paths()
	if err != nil {
		t.Fatal(err)
	}
	return e, &out, &errb, p
}

func savePlatforms(t *testing.T, p config.Paths, platforms map[string]config.PlatformConfig) {
	t.Helper()
	cfg := config.Default()
	cfg.Platforms = platforms
	if err := config.Save(p.ConfigFile, cfg); err != nil {
		t.Fatal(err)
	}
}

func TestConfigPlatformShowsTheEnabledOne(t *testing.T) {
	e, out, errb, p := configEnv(t)
	savePlatforms(t, p, map[string]config.PlatformConfig{
		"claude": {Enabled: true, Path: "/usr/bin/claude"},
		"grok":   {Enabled: false, Path: "/opt/grok/agent"},
	})
	if code := Run(context.Background(), []string{"config", "platform"}, e); code != 0 {
		t.Fatalf("%d %s", code, errb.String())
	}
	if out.String() != "claude\n/usr/bin/claude\n" {
		t.Fatalf("%q", out.String())
	}
}

func TestConfigPlatformSwitchesAndKeepsTheOtherPath(t *testing.T) {
	e, out, errb, p := configEnv(t)
	savePlatforms(t, p, map[string]config.PlatformConfig{
		"claude": {Enabled: true, Path: "/usr/bin/claude"},
	})
	if code := Run(context.Background(), []string{"config", "platform", "grok", "--path", "/opt/grok/agent"}, e); code != 0 {
		t.Fatalf("%d\n%s\n%s", code, out.String(), errb.String())
	}
	if !strings.Contains(out.String(), "[OK] grok: login") || !strings.Contains(out.String(), "AI platform is grok") {
		t.Fatalf("%s", out.String())
	}
	host, _, err := config.Load(p.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	if host.Platforms["grok"].Enabled != true || host.Platforms["grok"].Path != "/opt/grok/agent" {
		t.Fatalf("grok: %+v", host.Platforms["grok"])
	}
	if host.Platforms["claude"].Enabled || host.Platforms["claude"].Path != "/usr/bin/claude" {
		t.Fatalf("claude path was not kept: %+v", host.Platforms["claude"])
	}
	on := host.EnabledPlatforms()
	if len(on) != 1 || on[0] != "grok" {
		t.Fatal(on)
	}
}

func TestConfigPlatformDoesNotSaveWhenTheCheckFails(t *testing.T) {
	e, _, _, p := configEnv(t)
	e.Exec = func(context.Context, string, []string, []string) ([]byte, int, error) {
		return []byte(`{"loggedIn":false}`), 1, nil
	}
	savePlatforms(t, p, map[string]config.PlatformConfig{
		"claude": {Enabled: true, Path: "/usr/bin/claude"},
	})
	if code := Run(context.Background(), []string{"config", "platform", "claude"}, e); code != 1 {
		t.Fatalf("code %d", code)
	}
	host, _, err := config.Load(p.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	if !host.Platforms["claude"].Enabled || host.Platforms["claude"].Path != "/usr/bin/claude" {
		t.Fatalf("%+v", host.Platforms)
	}
}

func TestConfigPlatformUsage(t *testing.T) {
	e, _, errb, _ := configEnv(t)
	cases := [][]string{
		{"config"},
		{"config", "frob"},
		{"config", "platform", "gemini"},
		{"config", "platform", "--path", "/usr/bin/claude"},
		{"config", "platform", "claude", "--path", "claude"},
		{"config", "platform", "grok", "extra"},
		{"config", "timeout", "6h", "extra"},
		{"config", "timeout", "30s"},
	}
	for _, args := range cases {
		errb.Reset()
		if code := Run(context.Background(), args, e); code != 2 {
			t.Errorf("%v: exit %d, want 2 (%s)", args, code, errb.String())
		}
	}
	if code := Run(context.Background(), []string{"config", "platform"}, e); code != 1 || !strings.Contains(errb.String(), "squad init") {
		t.Fatalf("missing config: %d %s", code, errb.String())
	}
}

func TestConfigTimeoutShowsAndSets(t *testing.T) {
	e, out, errb, p := configEnv(t)
	if code := Run(context.Background(), []string{"config", "timeout"}, e); code != 1 || !strings.Contains(errb.String(), "squad init") {
		t.Fatalf("missing config: %d %s", code, errb.String())
	}
	savePlatforms(t, p, map[string]config.PlatformConfig{
		"claude": {Enabled: true, Path: "/usr/bin/claude"},
	})
	errb.Reset()
	if code := Run(context.Background(), []string{"config", "timeout"}, e); code != 0 {
		t.Fatalf("%d %s", code, errb.String())
	}
	if out.String() != "6h\n" {
		t.Fatalf("%q", out.String())
	}
	out.Reset()
	if code := Run(context.Background(), []string{"config", "timeout", "90m"}, e); code != 0 {
		t.Fatalf("%d\n%s\n%s", code, out.String(), errb.String())
	}
	if out.String() != "One agent may run for 1h30m\n" {
		t.Fatalf("%q", out.String())
	}
	host, _, err := config.Load(p.ConfigFile)
	if err != nil || host.RunTimeoutMinutes != 90 || !host.Platforms["claude"].Enabled || host.Platforms["claude"].Path != "/usr/bin/claude" {
		t.Fatalf("%+v %v", host, err)
	}
	errb.Reset()
	if code := Run(context.Background(), []string{"config", "timeout", "25h"}, e); code != 2 {
		t.Fatalf("code %d %s", code, errb.String())
	}
	host, _, _ = config.Load(p.ConfigFile)
	if host.RunTimeoutMinutes != 90 {
		t.Fatalf("a refused value was saved: %d", host.RunTimeoutMinutes)
	}
}
