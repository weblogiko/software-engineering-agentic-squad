package runner

import (
	"encoding/json"
	"os"
	"path/filepath"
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

// WriteLastAttempt replaces the last-attempt file atomically.
func WriteLastAttempt(path string, a LastAttempt) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(a, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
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
