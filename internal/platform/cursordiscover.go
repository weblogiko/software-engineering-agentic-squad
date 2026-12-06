package platform

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

var cursorDirRE = regexp.MustCompile(`^(\d{4})\.(\d{1,2})\.(\d{1,2})-[0-9a-f]{5,}$`)

// Host is the machine whose Cursor agent CLI we search. The command is
// `agent`. The installer publishes a stable launcher and repoints it on
// update:
//
//   - macOS, Linux and Raspberry Pi OS: ~/.local/bin/agent
//   - Windows: %LOCALAPPDATA%\cursor-agent\agent.cmd (or agent.exe)
//
// Each build is also unpacked under a version folder. That copy is only a
// fallback: it stays on the build it was when setup ran. Raspberry Pi uses
// the Linux layout. The installer picks the arm package, but the path of
// `agent` does not change.
type Host struct {
	GOOS         string // darwin, linux, windows
	GOARCH       string
	Raspberry    bool
	Home         string
	LocalAppData string // Windows only; empty means <Home>/AppData/Local
}

// DetectHost describes the running machine. read loads Raspberry Pi markers
// (/proc/device-tree/model, /proc/cpuinfo, /etc/os-release); nil means
// os.ReadFile. Those files are read only when goos is linux.
func DetectHost(goos, goarch, home, localAppData string, read func(string) ([]byte, error)) Host {
	if read == nil {
		read = os.ReadFile
	}
	h := Host{GOOS: goos, GOARCH: goarch, Home: home, LocalAppData: localAppData}
	if goos == "linux" {
		h.Raspberry = raspberryPi(read)
	}
	return h
}

// OSName is the name shown to the person running setup.
func (h Host) OSName() string {
	switch {
	case h.GOOS == "darwin":
		return "macOS"
	case h.GOOS == "windows":
		return "Windows"
	case h.GOOS == "linux" && h.Raspberry:
		return "Linux (Raspberry Pi)"
	case h.GOOS == "linux":
		return "Linux"
	case h.GOOS == "":
		return "this machine"
	default:
		return h.GOOS
	}
}

// CursorInstallHint is the path of the agent command to tell the user about.
// The installer keeps this name current when it updates; the copy inside a
// version folder is one build and goes stale.
func (h Host) CursorInstallHint() string {
	switch {
	case h.GOOS == "windows":
		return `%LOCALAPPDATA%\cursor-agent\agent.cmd`
	case h.Raspberry:
		return "~/.local/bin/agent (Raspberry Pi uses the Linux install)"
	default:
		return "~/.local/bin/agent"
	}
}

func raspberryPi(read func(string) ([]byte, error)) bool {
	if b, err := read("/proc/device-tree/model"); err == nil && strings.Contains(strings.ToLower(string(b)), "raspberry pi") {
		return true
	}
	if b, err := read("/proc/cpuinfo"); err == nil && cpuinfoPi(string(b)) {
		return true
	}
	if b, err := read("/etc/os-release"); err == nil && osReleasePi(string(b)) {
		return true
	}
	return false
}

func cpuinfoPi(s string) bool {
	s = strings.ToLower(s)
	if strings.Contains(s, "raspberry pi") {
		return true
	}
	// Pi kernels report one of these in the Hardware line.
	for _, id := range []string{"bcm2708", "bcm2709", "bcm2711", "bcm2835", "bcm2836", "bcm2837"} {
		if strings.Contains(s, id) {
			return true
		}
	}
	return false
}

func osReleasePi(s string) bool {
	s = strings.ToLower(s)
	return strings.Contains(s, "raspbian") || strings.Contains(s, "raspberry pi os")
}

// DiscoverCursor returns the agent command used to talk to Cursor. It prefers
// the stable launcher the installer publishes (`agent` on macOS and Linux,
// `agent.cmd` on Windows), which is repointed when the CLI updates. If that
// launcher is missing, it falls back to the newest version folder whose
// cursor-agent --version is a Cursor date version. It returns "" when nothing
// qualifies.
func DiscoverCursor(ctx context.Context, run Exec, host Host, env []string) string {
	if p := agentCommand(host); p != "" {
		if v, ok := commandVersion(ctx, run, p, env); ok && isAgentCLIVersion(v) {
			return p
		}
	}
	var paths []string
	for _, root := range cursorVersionRoots(host) {
		paths = append(paths, withWindowsShim(versionLaunchers(root, host.GOOS), filepath.Dir(root), host.GOOS)...)
	}
	return firstRealCursor(ctx, run, paths, env)
}

// ResolveUserCursorPath turns what the user typed into a single program path.
// A home-relative path (~ or ~/...) is expanded. A version folder, the
// versions folder, or the install folder is searched the same way as
// DiscoverCursor. An absolute path of a program that is not there yet is
// returned unchanged, so the caller can try to run it and report why it failed.
func ResolveUserCursorPath(ctx context.Context, run Exec, raw string, host Host, env []string) (string, error) {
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
	paths := candidatesIn(p, host.GOOS)
	if len(paths) == 0 {
		return "", fmt.Errorf("%s is a folder, and there is no Cursor CLI in it", p)
	}
	if found := firstRealCursor(ctx, run, paths, env); found != "" {
		return found, nil
	}
	return "", fmt.Errorf("%s is a folder, but none of the programs in it is the Cursor CLI (a real one prints a date version such as 2026.12.04-abc1234)", p)
}

func (h Host) pathShape() string {
	if h.GOOS == "windows" {
		return `a full path starting with a drive letter, such as C:\Users\you\AppData\Local\cursor-agent\versions\<version>\cursor-agent.cmd`
	}
	return "a full path starting with / or ~"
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

func cursorVersionRoots(h Host) []string {
	switch h.GOOS {
	case "windows":
		base := h.LocalAppData
		if base == "" {
			if h.Home == "" {
				return nil
			}
			base = filepath.Join(h.Home, "AppData", "Local")
		}
		return []string{filepath.Join(base, "cursor-agent", "versions")}
	default:
		// macOS, Linux, Raspberry Pi, and anything else Unix-like.
		if h.Home == "" {
			return nil
		}
		return []string{filepath.Join(h.Home, ".local", "share", "cursor-agent", "versions")}
	}
}

// cursorLauncherNames are the programs the installer puts in a version folder,
// newest packages first. cursor-agent-sea is a helper blob, not the CLI.
func cursorLauncherNames(goos string) []string {
	if goos == "windows" {
		return []string{"cursor-agent.exe", "cursor-agent.cmd", "cursor-agent.ps1"}
	}
	return []string{"cursor-agent"}
}

func agentCommandNames(goos string) []string {
	if goos == "windows" {
		return []string{"agent.exe", "agent.cmd", "agent.ps1"}
	}
	return []string{"agent"}
}

// agentCommand is the stable launcher, not a file inside one version folder.
func agentCommand(h Host) string {
	switch h.GOOS {
	case "windows":
		base := h.LocalAppData
		if base == "" {
			if h.Home == "" {
				return ""
			}
			base = filepath.Join(h.Home, "AppData", "Local")
		}
		return firstLauncher(filepath.Join(base, "cursor-agent"), h.GOOS, agentCommandNames(h.GOOS))
	default:
		if h.Home == "" {
			return ""
		}
		return firstLauncher(filepath.Join(h.Home, ".local", "bin"), h.GOOS, agentCommandNames(h.GOOS))
	}
}

func launcherFile(dir, goos string) string {
	return firstLauncher(dir, goos, cursorLauncherNames(goos))
}

func firstLauncher(dir, goos string, names []string) string {
	for _, name := range names {
		p := filepath.Join(dir, name)
		st, err := os.Stat(p)
		if err != nil || st.IsDir() {
			continue
		}
		// Windows launchers are .exe/.cmd and need no Unix execute bit.
		// .ps1 is accepted only because some older installers ship it; the
		// .exe and .cmd names are preferred when both exist.
		if goos != "windows" && st.Mode()&0o111 == 0 {
			continue
		}
		return p
	}
	return ""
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

func isAgentCommandPath(path string) bool {
	switch strings.ToLower(filepath.Base(path)) {
	case "agent", "agent.exe", "agent.cmd", "agent.ps1":
		return true
	}
	return false
}

type cursorCand struct {
	key  [3]int
	path string
}

func versionLaunchers(versionsRoot, goos string) []string {
	entries, err := os.ReadDir(versionsRoot)
	if err != nil {
		return nil
	}
	var cands []cursorCand
	for _, e := range entries {
		m := cursorDirRE.FindStringSubmatch(e.Name())
		if m == nil {
			continue
		}
		dir := filepath.Join(versionsRoot, e.Name())
		st, err := os.Stat(dir)
		if err != nil || !st.IsDir() {
			continue
		}
		p := launcherFile(dir, goos)
		if p == "" {
			continue
		}
		var k [3]int
		for i := range k {
			k[i], _ = strconv.Atoi(m[i+1])
		}
		cands = append(cands, cursorCand{k, p})
	}
	sort.Slice(cands, func(i, j int) bool {
		a, b := cands[i].key, cands[j].key
		for n := range a {
			if a[n] != b[n] {
				return a[n] > b[n]
			}
		}
		return cands[i].path > cands[j].path
	})
	out := make([]string, len(cands))
	for i, c := range cands {
		out[i] = c.path
	}
	return out
}

// withWindowsShim appends the launcher the Windows installer copies next to
// the versions folder. Older builds have no cursor-agent.exe inside the
// version folder; that copied launcher is what actually starts them.
func withWindowsShim(versioned []string, installRoot, goos string) []string {
	if goos != "windows" {
		return versioned
	}
	if p := launcherFile(installRoot, goos); p != "" {
		return append(append([]string{}, versioned...), p)
	}
	return versioned
}

// candidatesIn searches a folder the user pointed at: one version folder, the
// versions folder, or the install folder that contains versions.
func candidatesIn(dir, goos string) []string {
	var paths []string
	if p := firstLauncher(dir, goos, agentCommandNames(goos)); p != "" && !cursorDirRE.MatchString(filepath.Base(dir)) {
		paths = append(paths, p)
	}
	if p := launcherFile(dir, goos); p != "" && cursorDirRE.MatchString(filepath.Base(dir)) {
		return append(paths, p)
	}
	if vs := versionLaunchers(dir, goos); len(vs) > 0 {
		return append(paths, withWindowsShim(vs, filepath.Dir(dir), goos)...)
	}
	vers := filepath.Join(dir, "versions")
	if vs := versionLaunchers(vers, goos); len(vs) > 0 {
		return append(paths, withWindowsShim(vs, dir, goos)...)
	}
	if p := launcherFile(dir, goos); p != "" {
		paths = append(paths, p)
	}
	return paths
}

func firstRealCursor(ctx context.Context, run Exec, paths []string, env []string) string {
	if run == nil {
		return ""
	}
	seen := map[string]bool{}
	for _, p := range paths {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out, code, err := run(ctx, p, []string{"--version"}, env)
		if err != nil || code != 0 {
			continue
		}
		v := strings.TrimSpace(string(out))
		if i := strings.IndexByte(v, '\n'); i >= 0 {
			v = v[:i]
		}
		if cursorVersionRE.MatchString(v) || (isAgentCommandPath(p) && isAgentCLIVersion(v)) {
			return p
		}
	}
	return ""
}
