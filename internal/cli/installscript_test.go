package cli

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
)

func TestInstallScript(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("no caller")
	}
	root := filepath.Join(filepath.Dir(file), "..", "..")
	cmd := exec.Command("sh", "install_test.sh")
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("install_test.sh: %v\n%s", err, out)
	}
}
