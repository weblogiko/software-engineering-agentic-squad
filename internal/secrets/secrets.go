// Package secrets handles files that hold credentials: creating them with
// 0600 permissions, refusing to read them if they are too open, and keeping
// secret values from leaking into logs and error messages.
package secrets

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const (
	// FileMode is the only permission a secret file may have.
	FileMode os.FileMode = 0o600
	// DirMode is the only permission a secret directory may have.
	DirMode os.FileMode = 0o700
)

// Secret is a credential value. Printing it, formatting it or marshalling it
// yields "[REDACTED]"; the value is only available through Reveal.
type Secret struct{ v string }

// New wraps a value.
func New(v string) Secret { return Secret{v: v} }

// Reveal returns the raw value. Call it only where the value is used.
func (s Secret) Reveal() string { return s.v }

// Empty reports whether the secret has no value.
func (s Secret) Empty() bool { return s.v == "" }

func (s Secret) String() string               { return "[REDACTED]" }
func (s Secret) GoString() string             { return "secrets.Secret{[REDACTED]}" }
func (s Secret) MarshalText() ([]byte, error) { return []byte("[REDACTED]"), nil }
func (s Secret) MarshalJSON() ([]byte, error) { return []byte(`"[REDACTED]"`), nil }
func (s Secret) Format(f fmt.State, _ rune)   { _, _ = f.Write([]byte("[REDACTED]")) }
func (s Secret) LogValue() slog.Value         { return slog.StringValue("[REDACTED]") }

// Generate returns a new random secret with n bytes of entropy, URL-safe encoded.
func Generate(n int) (Secret, error) {
	if n < 16 {
		return Secret{}, errors.New("secrets: refusing to generate fewer than 16 bytes")
	}
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return Secret{}, fmt.Errorf("secrets: random source: %w", err)
	}
	return Secret{v: base64.RawURLEncoding.EncodeToString(b)}, nil
}

// EnsureDir creates dir (and parents) with mode 0700 if missing. If it exists
// it must be a real directory owned by the current user with no group or
// other access; otherwise an error is returned and nothing is changed.
func EnsureDir(dir string) error {
	if err := os.MkdirAll(dir, DirMode); err != nil {
		return fmt.Errorf("secrets: create %s: %w", dir, err)
	}
	return CheckDir(dir)
}

// CheckDir verifies dir is a private directory.
func CheckDir(dir string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("secrets: %w", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("secrets: %s is a symlink; refusing to use it", dir)
	}
	if !fi.IsDir() {
		return fmt.Errorf("secrets: %s is not a directory", dir)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("secrets: directory %s has mode %04o; it must be %04o (run: chmod 700 %s)", dir, perm, DirMode, dir)
	}
	return checkOwner(dir, fi)
}

// Write stores value in path atomically with mode 0600. The parent directory
// must already be private (see EnsureDir). An existing file is replaced.
func Write(path string, value Secret) error {
	if value.Empty() {
		return errors.New("secrets: refusing to write an empty secret")
	}
	if err := CheckDir(filepath.Dir(path)); err != nil {
		return err
	}
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("secrets: %s is a symlink; refusing to replace it", path)
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".secret-*")
	if err != nil {
		return fmt.Errorf("secrets: create temp file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if err := tmp.Chmod(FileMode); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("secrets: chmod: %w", err)
	}
	if _, err := tmp.WriteString(value.Reveal() + "\n"); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("secrets: write: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		cleanup()
		return fmt.Errorf("secrets: sync: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return fmt.Errorf("secrets: close: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		cleanup()
		return fmt.Errorf("secrets: replace %s: %w", path, err)
	}
	return nil
}

// ErrNotFound is returned by Read when the file does not exist.
var ErrNotFound = errors.New("secrets: file not found")

// Read loads a secret. It refuses symlinks, files not owned by the current
// user, and files readable by group or others. The error never contains the value.
func Read(path string) (Secret, error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return Secret{}, fmt.Errorf("%w: %s", ErrNotFound, path)
	}
	if err != nil {
		return Secret{}, fmt.Errorf("secrets: %w", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return Secret{}, fmt.Errorf("secrets: %s is a symlink; refusing to read it", path)
	}
	if !fi.Mode().IsRegular() {
		return Secret{}, fmt.Errorf("secrets: %s is not a regular file", path)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return Secret{}, fmt.Errorf("secrets: file %s has mode %04o; it must be %04o (run: chmod 600 %s)", path, perm, FileMode, path)
	}
	if err := checkOwner(path, fi); err != nil {
		return Secret{}, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return Secret{}, fmt.Errorf("secrets: %w", err)
	}
	v := strings.TrimSpace(string(b))
	if v == "" {
		return Secret{}, fmt.Errorf("secrets: %s is empty", path)
	}
	return Secret{v: v}, nil
}

func checkOwner(path string, fi os.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	if int(st.Uid) != os.Geteuid() {
		return fmt.Errorf("secrets: %s is owned by uid %d, not the current user", path, st.Uid)
	}
	return nil
}

// Redact replaces every occurrence of each non-empty secret in text.
func Redact(text string, secs ...Secret) string {
	for _, s := range secs {
		if !s.Empty() {
			text = strings.ReplaceAll(text, s.Reveal(), "[REDACTED]")
		}
	}
	return text
}
