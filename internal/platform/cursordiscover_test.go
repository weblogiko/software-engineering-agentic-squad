package platform

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func installFake(t *testing.T, home, version string) string {
	t.Helper()
	dir := filepath.Join(home, ".local", "share", "cursor-agent", "versions", version)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "cursor-agent")
	if err := os.WriteFile(p, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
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
	if got := DiscoverCursor(context.Background(), run, home, nil); got != newest {
		t.Fatalf("got %q want %q (month 12 must beat month 9)", got, newest)
	}
}

func TestDiscoverCursorSkipsABinaryThatIsNotCursor(t *testing.T) {
	home := t.TempDir()
	good := installFake(t, home, "2026.12.02-5c6ebdc")
	bad := installFake(t, home, "2026.12.04-3564be9")
	run := versionExec(map[string]string{bad: "grok 2.0.13 (c886b8920efa)", good: "2026.12.02-5c6ebdc"})
	if got := DiscoverCursor(context.Background(), run, home, nil); got != good {
		t.Fatalf("got %q want %q", got, good)
	}
}

func TestDiscoverCursorFindsNothing(t *testing.T) {
	if got := DiscoverCursor(context.Background(), versionExec(nil), t.TempDir(), nil); got != "" {
		t.Fatalf("got %q", got)
	}
	home := t.TempDir()
	p := installFake(t, home, "2026.12.04-3564be9")
	if got := DiscoverCursor(context.Background(), versionExec(map[string]string{p: strings.Repeat("x", 3)}), home, nil); got != "" {
		t.Fatalf("a non-Cursor version must not qualify: %q", got)
	}
}
