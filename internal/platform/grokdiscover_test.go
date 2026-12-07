package platform

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func installNamed(t *testing.T, dir, name string, mode os.FileMode) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("x"), mode); err != nil {
		t.Fatal(err)
	}
	return p
}

func unixHost(home string) Host {
	return Host{GOOS: "darwin", Home: home}
}

func versionExec(reads map[string]string) Exec {
	return func(_ context.Context, path string, _ []string, _ []string) ([]byte, int, error) {
		if v, ok := reads[path]; ok {
			return []byte(v + "\n"), 0, nil
		}
		return nil, 127, os.ErrNotExist
	}
}

func TestDiscoverGrokPrefersTheAgentCommand(t *testing.T) {
	home := t.TempDir()
	agent := installNamed(t, filepath.Join(home, ".local", "bin"), "agent", 0o755)
	hostBin := installNamed(t, filepath.Join(home, ".grok", "bin"), "agent-host", 0o755)
	grok := "grok 2.0.13 (c886b8920efa, public 1.0.104) [unified]"
	run := versionExec(map[string]string{agent: grok, hostBin: grok})
	if got := DiscoverGrok(context.Background(), run, unixHost(home), nil); got != agent {
		t.Fatalf("got %q want the agent command %q", got, agent)
	}
}

func TestDiscoverGrokSkipsALauncherThatIsNotGrok(t *testing.T) {
	home := t.TempDir()
	agent := installNamed(t, filepath.Join(home, ".local", "bin"), "agent", 0o755)
	hostBin := installNamed(t, filepath.Join(home, ".grok", "bin"), "agent-host", 0o755)
	run := versionExec(map[string]string{agent: "2026.12.04-3564be9", hostBin: "grok 2.0.13"})
	if got := DiscoverGrok(context.Background(), run, unixHost(home), nil); got != hostBin {
		t.Fatalf("got %q want %q", got, hostBin)
	}
}

func TestDiscoverGrokFindsNothing(t *testing.T) {
	if got := DiscoverGrok(context.Background(), versionExec(nil), unixHost(t.TempDir()), nil); got != "" {
		t.Fatalf("got %q", got)
	}
	home := t.TempDir()
	agent := installNamed(t, filepath.Join(home, ".local", "bin"), "agent", 0o755)
	if got := DiscoverGrok(context.Background(), versionExec(map[string]string{agent: "2026.12.04-3564be9"}), unixHost(home), nil); got != "" {
		t.Fatalf("a non-Grok version must not qualify: %q", got)
	}
}

func TestDiscoverGrokSkipsAUnixLauncherThatIsNotExecutable(t *testing.T) {
	home := t.TempDir()
	agent := installNamed(t, filepath.Join(home, ".local", "bin"), "agent", 0o644)
	if got := DiscoverGrok(context.Background(), versionExec(map[string]string{agent: "grok 2.0.13"}), unixHost(home), nil); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestDiscoverGrokWindowsUsesTheHomeLauncher(t *testing.T) {
	home := t.TempDir()
	agent := installNamed(t, filepath.Join(home, ".grok", "bin"), "agent-host.exe", 0o644)
	run := versionExec(map[string]string{agent: "grok 2.0.13"})
	h := Host{GOOS: "windows", Home: home}
	if got := DiscoverGrok(context.Background(), run, h, nil); got != agent {
		t.Fatalf("got %q want %q", got, agent)
	}
	if h.OSName() != "Windows" || h.GrokInstallHint() != `%USERPROFILE%\.grok\bin\agent-host.exe` {
		t.Fatalf("%s %s", h.OSName(), h.GrokInstallHint())
	}
}

func TestResolveUserGrokPathAcceptsWhatTheUserTyped(t *testing.T) {
	home := t.TempDir()
	h := unixHost(home)
	bin := installNamed(t, filepath.Join(home, ".grok", "bin"), "agent-host", 0o755)
	run := versionExec(map[string]string{bin: "grok 2.0.13"})
	ctx := context.Background()

	got, err := ResolveUserGrokPath(ctx, run, "~/.grok/bin/agent-host", h, nil)
	if err != nil || got != bin {
		t.Fatalf("tilde: %q %v", got, err)
	}
	got, err = ResolveUserGrokPath(ctx, run, `"`+bin+`"`, h, nil)
	if err != nil || got != bin {
		t.Fatalf("quotes: %q %v", got, err)
	}
	got, err = ResolveUserGrokPath(ctx, run, filepath.Dir(bin), h, nil)
	if err != nil || got != bin {
		t.Fatalf("folder: %q %v", got, err)
	}
	missing := filepath.Join(t.TempDir(), "no-such-agent")
	got, err = ResolveUserGrokPath(ctx, run, missing, h, nil)
	if err != nil || got != missing {
		t.Fatalf("missing file must still be accepted: %q %v", got, err)
	}
	if _, err := ResolveUserGrokPath(ctx, run, "agent", h, nil); err == nil {
		t.Fatal("a bare name is not a path")
	}
}

func TestResolveUserGrokPathSkipsAProgramThatIsNotGrok(t *testing.T) {
	home := t.TempDir()
	h := unixHost(home)
	dir := filepath.Join(home, "bin")
	bad := installNamed(t, dir, "agent", 0o755)
	good := installNamed(t, dir, "agent-host", 0o755)
	run := versionExec(map[string]string{bad: "2026.12.04-3564be9", good: "grok 2.0.13"})
	got, err := ResolveUserGrokPath(context.Background(), run, dir, h, nil)
	if err != nil || got != good {
		t.Fatalf("got %q %v", got, err)
	}
}
