package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
)

// LastAttempt is the last `squad sweep` try on this machine. It is written
// even when the Hub never recorded a Sweep, so status can still say what
// happened.
type LastAttempt struct {
	StartedAt  int64  `json:"started_at"`
	FinishedAt int64  `json:"finished_at,omitempty"`
	Trigger    string `json:"trigger"`
	Outcome    string `json:"outcome"` // started, finished, failed, skipped
	Detail     string `json:"detail,omitempty"`
}

const (
	AttemptStarted  = "started"
	AttemptFinished = "finished"
	AttemptFailed   = "failed"
	AttemptSkipped  = "skipped"
)

// WriteLastAttempt replaces the last-attempt file atomically. A write whose
// StartedAt is older than the record already stored is dropped, so a Sweep
// that finishes late cannot hide a later attempt. Concurrent writers take a
// lock and use distinct temporary files.
func WriteLastAttempt(path string, a LastAttempt) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	lock, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)

	prev, err := ReadLastAttempt(path)
	if err != nil {
		return err
	}
	if prev != nil && prev.StartedAt > a.StartedAt {
		return nil
	}

	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "last-sweep-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	ok = true
	return nil
}

// ReadLastAttempt loads the last-attempt file. A missing file is (nil, nil).
func ReadLastAttempt(path string) (*LastAttempt, error) {
	b, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var a LastAttempt
	if err := json.Unmarshal(b, &a); err != nil {
		return nil, err
	}
	return &a, nil
}
