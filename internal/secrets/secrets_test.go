package secrets

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func privateDir(t *testing.T) string {
	t.Helper()
	d := filepath.Join(t.TempDir(), "secrets")
	if err := EnsureDir(d); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestWriteReadRoundTripAndMode(t *testing.T) {
	d := privateDir(t)
	p := filepath.Join(d, "tok")
	if err := Write(p, New("fake-value-1")); err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(p)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %v, want 0600", fi.Mode().Perm())
	}
	got, err := Read(p)
	if err != nil || got.Reveal() != "fake-value-1" {
		t.Fatalf("Read = %v, %v", got, err)
	}
}

func TestWriteReplacesAtomicallyAndLeavesNoTempFiles(t *testing.T) {
	d := privateDir(t)
	p := filepath.Join(d, "tok")
	for _, v := range []string{"one", "two"} {
		if err := Write(p, New(v)); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := Read(p)
	if got.Reveal() != "two" {
		t.Fatalf("got %q", got.Reveal())
	}
	entries, _ := os.ReadDir(d)
	if len(entries) != 1 {
		t.Fatalf("expected only the secret file, got %v", entries)
	}
}

func TestReadRefusesOpenPermissions(t *testing.T) {
	d := privateDir(t)
	p := filepath.Join(d, "tok")
	_ = Write(p, New("v"))
	for _, mode := range []os.FileMode{0o644, 0o640, 0o604, 0o660} {
		_ = os.Chmod(p, mode)
		if _, err := Read(p); err == nil || !strings.Contains(err.Error(), "chmod 600") {
			t.Fatalf("mode %v: want refusal with fix hint, got %v", mode, err)
		}
	}
	_ = os.Chmod(p, 0o400)
	if _, err := Read(p); err != nil {
		t.Fatalf("0400 should be accepted: %v", err)
	}
}

func TestReadRefusesSymlink(t *testing.T) {
	d := privateDir(t)
	target := filepath.Join(d, "target")
	_ = Write(target, New("v"))
	link := filepath.Join(d, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(link); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("want symlink refusal, got %v", err)
	}
	if err := Write(link, New("x")); err == nil {
		t.Fatal("Write must not replace a symlink")
	}
}

func TestReadMissingAndEmpty(t *testing.T) {
	d := privateDir(t)
	if _, err := Read(filepath.Join(d, "nope")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
	p := filepath.Join(d, "empty")
	_ = os.WriteFile(p, []byte("  \n"), 0o600)
	if _, err := Read(p); err == nil {
		t.Fatal("empty secret must be an error")
	}
	if err := Write(filepath.Join(d, "x"), New("")); err == nil {
		t.Fatal("writing an empty secret must be an error")
	}
}

func TestDirMustBePrivate(t *testing.T) {
	d := filepath.Join(t.TempDir(), "open")
	_ = os.Mkdir(d, 0o755)
	if err := CheckDir(d); err == nil || !strings.Contains(err.Error(), "chmod 700") {
		t.Fatalf("want refusal, got %v", err)
	}
	if err := Write(filepath.Join(d, "tok"), New("v")); err == nil {
		t.Fatal("must not write into a non-private directory")
	}
	if err := EnsureDir(d); err == nil {
		t.Fatal("EnsureDir must not silently accept an open directory")
	}
}

func TestSecretNeverPrintsItsValue(t *testing.T) {
	const raw = "canary-value-xyz"
	s := New(raw)
	var logbuf strings.Builder
	l := slog.New(slog.NewTextHandler(&logbuf, nil))
	l.Info("x", "token", s)
	j, _ := json.Marshal(map[string]any{"t": s})
	outs := []string{
		s.String(), fmt.Sprint(s), fmt.Sprintf("%v %+v %#v %s %q", s, s, s, s, s),
		string(j), logbuf.String(), fmt.Sprint(struct{ T Secret }{s}),
	}
	for _, o := range outs {
		if strings.Contains(o, raw) {
			t.Fatalf("leaked in %q", o)
		}
	}
	if s.Reveal() != raw {
		t.Fatal("Reveal broken")
	}
}

func TestGenerate(t *testing.T) {
	a, _ := Generate(32)
	b, _ := Generate(32)
	if a.Reveal() == b.Reveal() || len(a.Reveal()) < 40 {
		t.Fatalf("weak or repeated secrets")
	}
	if _, err := Generate(8); err == nil {
		t.Fatal("must refuse short secrets")
	}
}

func TestRedact(t *testing.T) {
	got := Redact("auth: tok123 and again tok123", New("tok123"), New(""))
	if strings.Contains(got, "tok123") {
		t.Fatal(got)
	}
}
