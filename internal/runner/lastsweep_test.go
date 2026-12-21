package runner

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWriteLastAttemptKeepsTheNewerRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "last-sweep.json")
	if err := WriteLastAttempt(path, LastAttempt{StartedAt: 20, Trigger: "scheduled", Outcome: AttemptSkipped, Detail: "lock"}); err != nil {
		t.Fatal(err)
	}
	if err := WriteLastAttempt(path, LastAttempt{StartedAt: 10, FinishedAt: 30, Trigger: "manual", Outcome: AttemptFinished}); err != nil {
		t.Fatal(err)
	}
	got, err := ReadLastAttempt(path)
	if err != nil || got == nil || got.StartedAt != 20 || got.Outcome != AttemptSkipped {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestWriteLastAttemptUpdatesTheSameStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "last-sweep.json")
	if err := WriteLastAttempt(path, LastAttempt{StartedAt: 10, Trigger: "manual", Outcome: AttemptStarted}); err != nil {
		t.Fatal(err)
	}
	if err := WriteLastAttempt(path, LastAttempt{StartedAt: 10, FinishedAt: 12, Trigger: "manual", Outcome: AttemptFinished}); err != nil {
		t.Fatal(err)
	}
	got, err := ReadLastAttempt(path)
	if err != nil || got == nil || got.Outcome != AttemptFinished {
		t.Fatalf("%+v %v", got, err)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("shared temporary file must not be left behind")
	}
}
