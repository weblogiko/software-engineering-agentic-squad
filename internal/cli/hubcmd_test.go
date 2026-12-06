package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

type lockedBuf struct {
	mu sync.Mutex
	sb strings.Builder
}

func (b *lockedBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sb.Write(p)
}
func (b *lockedBuf) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.sb.String() }

func TestHubServeStartsBothListenersAndKeepsSecretsPrivate(t *testing.T) {
	home := homeDir(t)
	ui, runner := freePort(t), freePort(t)
	cfg := map[string]any{"hub": map[string]any{
		"ui_listen": fmt.Sprintf("127.0.0.1:%d", ui), "runner_listen": fmt.Sprintf("127.0.0.1:%d", runner)}}
	b, _ := json.Marshal(cfg)
	if err := os.WriteFile(filepath.Join(home, "config.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}

	e, _, _ := testEnv(home)
	out, errOut := &lockedBuf{}, &lockedBuf{}
	e.Stdout, e.Stderr = out, errOut
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan int, 1)
	go func() { done <- Run(ctx, []string{"hub", "serve"}, e) }()

	secretPath := filepath.Join(home, "secrets", "hub-runner-secret")
	var secret string
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(secretPath); err == nil && strings.Contains(out.String(), "Runner API") {
			secret = strings.TrimSpace(string(raw))
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if secret == "" {
		t.Fatalf("hub did not start; stdout %q stderr %q", out.String(), errOut.String())
	}

	req, _ := http.NewRequest("GET", fmt.Sprintf("http://127.0.0.1:%d/health", runner), nil)
	req.Header.Set("Authorization", "Bearer "+secret)
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("health: %v %v", resp, err)
	}
	resp.Body.Close()

	for path, want := range map[string]os.FileMode{
		secretPath:                                    0o600,
		filepath.Join(home, "data", "hub.db"):         0o600,
		filepath.Join(home, "data", "tls", "hub.key"): 0o600,
		filepath.Join(home, "secrets"):                0o700,
		filepath.Join(home, "data", "tls"):            0o700,
	} {
		if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: %v %v (want %v)", path, fi, err, want)
		}
	}
	if !strings.Contains(out.String(), "loopback only") || !strings.Contains(out.String(), "SHA-256") {
		t.Errorf("startup note missing: %q", out.String())
	}
	if strings.Contains(out.String()+errOut.String(), secret) {
		t.Fatal("the Hub-Runner secret was printed")
	}

	cancel()
	select {
	case code := <-done:
		if code != 0 {
			t.Fatalf("exit %d: %s", code, errOut.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("hub did not stop")
	}
}

func TestHubServeRefusesPublicBindings(t *testing.T) {
	home := homeDir(t)
	for name, body := range map[string]string{
		"public UI":      `{"hub":{"ui_listen":"0.0.0.0:8443"}}`,
		"LAN Runner API": `{"hub":{"runner_listen":"192.168.1.5:8444"}}`,
	} {
		_ = os.WriteFile(filepath.Join(home, "config.json"), []byte(body), 0o600)
		e, _, errb := testEnv(home)
		if code := Run(context.Background(), []string{"hub", "serve"}, e); code != 1 || errb.Len() == 0 {
			t.Errorf("%s: code %d stderr %q", name, code, errb.String())
		}
	}
}

func TestHubUsage(t *testing.T) {
	e, _, _ := testEnv(homeDir(t))
	if code := Run(context.Background(), []string{"hub"}, e); code != 2 {
		t.Fatalf("code %d", code)
	}
	if code := Run(context.Background(), []string{"hub", "start"}, e); code != 2 {
		t.Fatalf("code %d", code)
	}
}
