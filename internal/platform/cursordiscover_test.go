package platform

import (
	"context"
	"os"
	"path/filepath"
	"strings"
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

func installFake(t *testing.T, home, version string) string {
	t.Helper()
	dir := filepath.Join(home, ".local", "share", "cursor-agent", "versions", version)
	return installNamed(t, dir, "cursor-agent", 0o755)
}

func unixHost(home string) Host {
	return Host{GOOS: "darwin", GOARCH: "arm64", Home: home}
}

func versionExec(reads map[string]string) Exec {
	return func(_ context.Context, path string, _ []string, _ []string) ([]byte, int, error) {
		if v, ok := reads[path]; ok {
			return []byte(v + "\n"), 0, nil
		}
		return nil, 127, os.ErrNotExist
	}
}

func TestDiscoverCursorPicksTheNewestRealVersion(t *testing.T) {
	home := t.TempDir()
	old := installFake(t, home, "2026.9.30-aaaaaaa")
	newest := installFake(t, home, "2026.12.04-3564be9")
	mid := installFake(t, home, "2026.12.02-5c6ebdc")
	run := versionExec(map[string]string{old: "2026.9.30-aaaaaaa", newest: "2026.12.04-3564be9", mid: "2026.12.02-5c6ebdc"})
	if got := DiscoverCursor(context.Background(), run, unixHost(home), nil); got != newest {
		t.Fatalf("got %q want %q (month 12 must beat month 9)", got, newest)
	}
}

func TestDiscoverCursorSkipsABinaryThatIsNotCursor(t *testing.T) {
	home := t.TempDir()
	good := installFake(t, home, "2026.12.02-5c6ebdc")
	bad := installFake(t, home, "2026.12.04-3564be9")
	run := versionExec(map[string]string{bad: "grok 2.0.13 (c886b8920efa)", good: "2026.12.02-5c6ebdc"})
	if got := DiscoverCursor(context.Background(), run, unixHost(home), nil); got != good {
		t.Fatalf("got %q want %q", got, good)
	}
}

func TestDiscoverCursorFindsNothing(t *testing.T) {
	if got := DiscoverCursor(context.Background(), versionExec(nil), unixHost(t.TempDir()), nil); got != "" {
		t.Fatalf("got %q", got)
	}
	home := t.TempDir()
	p := installFake(t, home, "2026.12.04-3564be9")
	if got := DiscoverCursor(context.Background(), versionExec(map[string]string{p: strings.Repeat("x", 3)}), unixHost(home), nil); got != "" {
		t.Fatalf("a non-Cursor version must not qualify: %q", got)
	}
}

func TestDiscoverCursorPrefersTheAgentCommand(t *testing.T) {
	home := t.TempDir()
	versioned := installFake(t, home, "2026.12.04-3564be9")
	agent := installNamed(t, filepath.Join(home, ".local", "bin"), "agent", 0o755)
	grok := "grok 2.0.13 (c886b8920efa, public 1.0.104) [unified]"
	run := versionExec(map[string]string{versioned: "2026.12.04-3564be9", agent: grok})
	if got := DiscoverCursor(context.Background(), run, unixHost(home), nil); got != agent {
		t.Fatalf("got %q want the agent command %q", got, agent)
	}

	// A broken agent launcher falls back to the versioned cursor-agent.
	run = versionExec(map[string]string{versioned: "2026.12.04-3564be9", agent: "not-a-cli"})
	if got := DiscoverCursor(context.Background(), run, unixHost(home), nil); got != versioned {
		t.Fatalf("fallback got %q want %q", got, versioned)
	}
}

func TestDiscoverCursorWindowsPrefersAgentCmd(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, "AppData", "Local", "cursor-agent")
	versioned := installNamed(t, filepath.Join(root, "versions", "2026.12.04-3564be9"), "cursor-agent.exe", 0o644)
	agent := installNamed(t, root, "agent.cmd", 0o644)
	run := versionExec(map[string]string{versioned: "2026.12.04-3564be9", agent: "grok 2.0.13"})
	h := Host{GOOS: "windows", GOARCH: "amd64", Home: home}
	if got := DiscoverCursor(context.Background(), run, h, nil); got != agent {
		t.Fatalf("got %q want %q", got, agent)
	}
}

func TestDiscoverCursorSameFolderOnMacLinuxAndPi(t *testing.T) {
	home := t.TempDir()
	want := installFake(t, home, "2026.12.04-3564be9")
	// A Windows-style tree must not win on these systems.
	decoy := installNamed(t, filepath.Join(home, "AppData", "Local", "cursor-agent", "versions", "2026.12.05-bbbbbbb"), "cursor-agent.exe", 0o755)
	run := versionExec(map[string]string{want: "2026.12.04-3564be9", decoy: "2026.12.05-bbbbbbb"})
	for _, h := range []Host{
		{GOOS: "darwin", GOARCH: "arm64", Home: home},
		{GOOS: "linux", GOARCH: "amd64", Home: home},
		{GOOS: "linux", GOARCH: "arm64", Home: home, Raspberry: true},
	} {
		if got := DiscoverCursor(context.Background(), run, h, nil); got != want {
			t.Fatalf("%s: got %q want %q", h.OSName(), got, want)
		}
	}
}

func TestDiscoverCursorSkipsAUnixLauncherThatIsNotExecutable(t *testing.T) {
	home := t.TempDir()
	dir := filepath.Join(home, ".local", "share", "cursor-agent", "versions", "2026.12.04-3564be9")
	p := installNamed(t, dir, "cursor-agent", 0o644)
	run := versionExec(map[string]string{p: "2026.12.04-3564be9"})
	if got := DiscoverCursor(context.Background(), run, unixHost(home), nil); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestDiscoverCursorWindowsUsesLocalAppDataAndLauncherNames(t *testing.T) {
	home := t.TempDir()
	base := filepath.Join(home, "AppData", "Local", "cursor-agent", "versions")
	// Older build: only a .cmd, and Windows does not mark it executable.
	old := installNamed(t, filepath.Join(base, "2026.10.22-27dcf5f"), "cursor-agent.cmd", 0o644)
	// Newer build ships an .exe. A .cmd beside it must not be chosen.
	newest := installNamed(t, filepath.Join(base, "2026.12.04-3564be9"), "cursor-agent.exe", 0o644)
	installNamed(t, filepath.Join(base, "2026.12.04-3564be9"), "cursor-agent.cmd", 0o644)
	// The Unix install path is a different product here and must be ignored.
	decoy := installFake(t, home, "2026.12.05-bbbbbbb")
	run := versionExec(map[string]string{
		old: "2026.10.22-27dcf5f", newest: "2026.12.04-3564be9", decoy: "2026.12.05-bbbbbbb",
	})
	h := Host{GOOS: "windows", GOARCH: "amd64", Home: home}
	if got := DiscoverCursor(context.Background(), run, h, nil); got != newest {
		t.Fatalf("got %q want %q", got, newest)
	}

	custom := filepath.Join(home, "custom")
	moved := installNamed(t, filepath.Join(custom, "cursor-agent", "versions", "2026.11.22-e9042b2"), "cursor-agent.cmd", 0o644)
	run = versionExec(map[string]string{moved: "2026.11.22-e9042b2", newest: "2026.12.04-3564be9"})
	h.LocalAppData = custom
	if got := DiscoverCursor(context.Background(), run, h, nil); got != moved {
		t.Fatalf("LOCALAPPDATA: got %q want %q", got, moved)
	}
}

func TestDiscoverCursorWindowsFallsBackToTheInstallRootShim(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, "AppData", "Local", "cursor-agent")
	// An older package: the version folder has node.exe, not a launcher.
	installNamed(t, filepath.Join(root, "versions", "2026.10.22-27dcf5f"), "node.exe", 0o644)
	shim := installNamed(t, root, "cursor-agent.cmd", 0o644)
	run := versionExec(map[string]string{shim: "2026.10.22-27dcf5f"})
	h := Host{GOOS: "windows", GOARCH: "amd64", Home: home}
	if got := DiscoverCursor(context.Background(), run, h, nil); got != shim {
		t.Fatalf("got %q want %q", got, shim)
	}
	run = versionExec(map[string]string{shim: "grok 2.0.13"})
	if got := DiscoverCursor(context.Background(), run, h, nil); got != "" {
		t.Fatalf("a shim that is not Cursor must not qualify: %q", got)
	}
}

func TestResolveUserCursorPathAcceptsWhatTheUserTyped(t *testing.T) {
	home := t.TempDir()
	h := unixHost(home)
	version := "2026.12.04-3564be9"
	dir := filepath.Join(home, ".local", "share", "cursor-agent", "versions", version)
	bin := installNamed(t, dir, "cursor-agent", 0o755)
	olderDir := filepath.Join(home, ".local", "share", "cursor-agent", "versions", "2026.9.30-aaaaaaa")
	older := installNamed(t, olderDir, "cursor-agent", 0o755)
	run := versionExec(map[string]string{bin: version, older: "2026.9.30-aaaaaaa"})
	ctx := context.Background()

	got, err := ResolveUserCursorPath(ctx, run, "~/.local/share/cursor-agent/versions/"+version+"/cursor-agent", h, nil)
	if err != nil || got != bin {
		t.Fatalf("tilde: %q %v", got, err)
	}
	got, err = ResolveUserCursorPath(ctx, run, `"`+bin+`"`, h, nil)
	if err != nil || got != bin {
		t.Fatalf("quotes: %q %v", got, err)
	}
	got, err = ResolveUserCursorPath(ctx, run, dir, h, nil)
	if err != nil || got != bin {
		t.Fatalf("version folder: %q %v", got, err)
	}
	got, err = ResolveUserCursorPath(ctx, run, filepath.Dir(dir), h, nil)
	if err != nil || got != bin {
		t.Fatalf("versions folder: %q %v", got, err)
	}
	missing := filepath.Join(t.TempDir(), "no-such-cursor-agent")
	got, err = ResolveUserCursorPath(ctx, run, missing, h, nil)
	if err != nil || got != missing {
		t.Fatalf("missing file must still be accepted: %q %v", got, err)
	}
	if _, err := ResolveUserCursorPath(ctx, run, "cursor-agent", h, nil); err == nil {
		t.Fatal("a bare name is not a path")
	}
}

func TestResolveUserCursorPathSkipsAVersionThatIsNotCursor(t *testing.T) {
	home := t.TempDir()
	h := unixHost(home)
	good := installFake(t, home, "2026.12.02-5c6ebdc")
	bad := installFake(t, home, "2026.12.04-3564be9")
	run := versionExec(map[string]string{bad: "grok 2.0.13", good: "2026.12.02-5c6ebdc"})
	root := filepath.Join(home, ".local", "share", "cursor-agent", "versions")
	got, err := ResolveUserCursorPath(context.Background(), run, root, h, nil)
	if err != nil || got != good {
		t.Fatalf("got %q %v", got, err)
	}
}

func TestDetectHost(t *testing.T) {
	none := func(string) ([]byte, error) { return nil, os.ErrNotExist }
	mac := DetectHost("darwin", "arm64", "/Users/a", "", func(string) ([]byte, error) {
		t.Fatal("macOS must not be probed for a Raspberry Pi")
		return nil, os.ErrNotExist
	})
	if mac.Raspberry || mac.OSName() != "macOS" {
		t.Fatalf("%+v", mac)
	}
	lin := DetectHost("linux", "amd64", "/home/a", "", none)
	if lin.Raspberry || lin.OSName() != "Linux" {
		t.Fatalf("%+v", lin)
	}
	win := DetectHost("windows", "amd64", `C:\Users\a`, `D:\AppData\Local`, nil)
	if win.Raspberry || win.OSName() != "Windows" || win.LocalAppData != `D:\AppData\Local` {
		t.Fatalf("%+v", win)
	}

	pi := func(marker string) Host {
		return DetectHost("linux", "arm64", "/home/pi", "", func(name string) ([]byte, error) {
			if name == marker {
				switch marker {
				case "/proc/device-tree/model":
					return []byte("Raspberry Pi 5 Model B Rev 1.0\x00"), nil
				case "/proc/cpuinfo":
					return []byte("Hardware\t: BCM2711\n"), nil
				default:
					return []byte("ID=raspbian\n"), nil
				}
			}
			return nil, os.ErrNotExist
		})
	}
	for _, marker := range []string{"/proc/device-tree/model", "/proc/cpuinfo", "/etc/os-release"} {
		h := pi(marker)
		if !h.Raspberry || h.OSName() != "Linux (Raspberry Pi)" {
			t.Fatalf("%s: %+v", marker, h)
		}
	}
	ubuntu := DetectHost("linux", "arm64", "/home/a", "", func(name string) ([]byte, error) {
		if name == "/etc/os-release" {
			return []byte("ID=ubuntu\n"), nil
		}
		return nil, os.ErrNotExist
	})
	if ubuntu.Raspberry {
		t.Fatal("ubuntu arm64 is not a Raspberry Pi")
	}
}
