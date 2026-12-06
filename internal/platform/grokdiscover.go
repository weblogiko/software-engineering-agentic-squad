package platform

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Host is the machine whose Grok launcher we search. The installer publishes
// `agent` and repoints it on update:
//
//   - macOS and Linux: ~/.local/bin/agent, which links to ~/.grok/bin/agent-host
//   - Windows: %USERPROFILE%\.grok\bin\agent-host.exe
type Host struct {
	GOOS string // darwin, linux, windows
	Home string
}

// OSName is the name shown to the person running setup.
func (h Host) OSName() string {
	switch h.GOOS {
	case "darwin":
		return "macOS"
	case "windows":
		return "Windows"
	case "linux":
		return "Linux"
	case "":
		return "this machine"
	default:
		return h.GOOS
	}
}

// GrokInstallHint is the path of the launcher to tell the user about.
func (h Host) GrokInstallHint() string {
	if h.GOOS == "windows" {
		return `%USERPROFILE%\.grok\bin\agent-host.exe`
	}
	return "~/.local/bin/agent"
}

// DiscoverGrok returns the Grok launcher. It prefers ~/.local/bin/agent when
// that command prints a Grok version, then ~/.grok/bin/agent-host. A program
// that prints something else (for example a date version) is skipped. It
// returns "" when nothing qualifies.
func DiscoverGrok(ctx context.Context, run Exec, host Host, env []string) string {
	for _, p := range grokCandidates(host) {
		if !isLauncherFile(p, host.GOOS) {
			continue
		}
		if v, ok := commandVersion(ctx, run, p, env); ok && isGrokVersion(v) {
			return p
		}
	}
	return ""
}

// ResolveUserGrokPath turns what the user typed into a single program path.
// A home-relative path (~ or ~/...) is expanded. A folder is searched for the
// launcher. An absolute path of a program that is not there yet is returned
// unchanged, so the caller can try to run it and report why it failed.
func ResolveUserGrokPath(ctx context.Context, run Exec, raw string, host Host, env []string) (string, error) {
	p := cleanUserPath(raw, host.Home)
	if p == "" || !filepath.IsAbs(p) {
		return "", fmt.Errorf("that isn't a full path; give %s", host.pathShape())
	}
	st, err := os.Stat(p)
	if err != nil {
		if os.IsNotExist(err) {
			return p, nil
		}
		return "", err
	}
	if !st.IsDir() {
		return p, nil
	}
	for _, name := range grokLauncherNames(host.GOOS) {
		cand := filepath.Join(p, name)
		if !isLauncherFile(cand, host.GOOS) {
			continue
		}
		if v, ok := commandVersion(ctx, run, cand, env); ok && isGrokVersion(v) {
			return cand, nil
		}
	}
	return "", fmt.Errorf("%s is a folder, and there is no Grok launcher in it (the agent command prints a version such as grok 2.0.13)", p)
}

func (h Host) pathShape() string {
	if h.GOOS == "windows" {
		return `a full path starting with a drive letter, such as C:\Users\you\.grok\bin\agent-host.exe`
	}
	return "a full path starting with / or ~"
}

func grokCandidates(h Host) []string {
	if h.Home == "" {
		return nil
	}
	if h.GOOS == "windows" {
		bin := filepath.Join(h.Home, ".grok", "bin")
		local := filepath.Join(h.Home, ".local", "bin")
		return []string{
			filepath.Join(local, "agent.exe"),
			filepath.Join(local, "agent.cmd"),
			filepath.Join(bin, "agent-host.exe"),
			filepath.Join(bin, "agent.exe"),
		}
	}
	return []string{
		filepath.Join(h.Home, ".local", "bin", "agent"),
		filepath.Join(h.Home, ".grok", "bin", "agent-host"),
		filepath.Join(h.Home, ".grok", "bin", "agent"),
	}
}

func grokLauncherNames(goos string) []string {
	if goos == "windows" {
		return []string{"agent-host.exe", "agent.exe", "agent-host.cmd", "agent.cmd"}
	}
	return []string{"agent", "agent-host"}
}

func isLauncherFile(path, goos string) bool {
	st, err := os.Stat(path)
	if err != nil || st.IsDir() {
		return false
	}
	if goos != "windows" && st.Mode()&0o111 == 0 {
		return false
	}
	return true
}

func commandVersion(ctx context.Context, run Exec, path string, env []string) (string, bool) {
	if run == nil || path == "" {
		return "", false
	}
	out, code, err := run(ctx, path, []string{"--version"}, env)
	if err != nil || code != 0 {
		return "", false
	}
	return cliVersionLine(out), true
}

func cleanUserPath(raw, home string) string {
	s := strings.TrimSpace(raw)
	if len(s) >= 2 {
		q := s[0]
		if (q == '"' || q == '\'') && s[len(s)-1] == q {
			s = strings.TrimSpace(s[1 : len(s)-1])
		}
	}
	switch {
	case home != "" && s == "~":
		s = home
	case home != "" && (strings.HasPrefix(s, "~/") || strings.HasPrefix(s, `~\`)):
		s = filepath.Join(home, s[2:])
	}
	if s == "" {
		return ""
	}
	return filepath.Clean(s)
}
