// Package runner is the Runner side: the local Sweep lock, the Hub client and
// the Sweep itself (pre-flight and fetch in M1a). The Runner holds no database
// of its own (ADR 0001).
package runner

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
)

// ErrLocked means another `squad sweep` on this machine holds the lock.
type ErrLocked struct{ Holder string }

func (e *ErrLocked) Error() string {
	if e.Holder != "" {
		return "another Sweep is running on this machine (" + e.Holder + ")"
	}
	return "another Sweep is running on this machine"
}

// Lock is the local lock file. It is only a cheap pre-check so an overlapping
// `squad sweep` exits without a network call; the Hub's Sweep lease is the real
// lock (ADR 0001). The kernel drops the lock if the process dies, so a crash
// can never leave a stale lock behind.
type Lock struct{ f *os.File }

// AcquireLock takes the lock without waiting. The parent directory must be
// private.
func AcquireLock(path string, now time.Time) (*Lock, error) {
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("lock file %s is a symlink; refusing to use it", path)
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, secrets.FileMode)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		holder := readHolder(f)
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, &ErrLocked{Holder: holder}
		}
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	_ = f.Truncate(0)
	_, _ = f.WriteAt([]byte(fmt.Sprintf("pid %d since %s\n", os.Getpid(), now.UTC().Format(time.RFC3339))), 0)
	return &Lock{f: f}, nil
}

func readHolder(f *os.File) string {
	b := make([]byte, 128)
	n, _ := f.ReadAt(b, 0)
	return strings.TrimSpace(strconv.Quote(strings.TrimSpace(string(b[:n]))))
}

// Release drops the lock.
func (l *Lock) Release() {
	if l == nil || l.f == nil {
		return
	}
	_ = syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
	_ = l.f.Close()
	l.f = nil
}
