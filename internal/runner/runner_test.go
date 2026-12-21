package runner

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
)

func TestLockExcludesAndReleases(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sweep.lock")
	a, err := AcquireLock(p, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_, err = AcquireLock(p, time.Now())
	var locked *ErrLocked
	if !errors.As(err, &locked) || !strings.Contains(locked.Holder, "pid") {
		t.Fatalf("second acquire: %v", err)
	}
	a.Release()
	a.Release() // idempotent
	b, err := AcquireLock(p, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	b.Release()
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
}

func TestLockRefusesSymlink(t *testing.T) {
	d := t.TempDir()
	target := filepath.Join(d, "target")
	_ = os.WriteFile(target, nil, 0o600)
	link := filepath.Join(d, "lock")
	_ = os.Symlink(target, link)
	if _, err := AcquireLock(link, time.Now()); err == nil {
		t.Fatal("symlink lock file must be refused")
	}
}

func TestHubClientOnlyTalksToLoopback(t *testing.T) {
	for _, a := range []string{"192.168.1.5:8444", "example.com:8444", "0.0.0.0:8444"} {
		if _, err := NewHubClient(a, secrets.New("s"), nil); err == nil {
			t.Errorf("%s must be refused: the secret never leaves loopback", a)
		}
	}
}

func TestHubClientSendsBearerAndDecodesErrors(t *testing.T) {
	var auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		if r.URL.Path == "/sweeps" {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"error":"sweep-active","message":"another Sweep holds the lease"}`))
			return
		}
		w.WriteHeader(http.StatusFound)
		w.Header().Set("Location", "http://evil.example/")
	}))
	defer srv.Close()
	c, err := NewHubClient(strings.TrimPrefix(srv.URL, "http://"), secrets.New("topsecret"), nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.StartSweep(context.Background(), api.SweepManual)
	if !IsHubCode(err, "sweep-active") {
		t.Fatalf("%v", err)
	}
	if auth != "Bearer topsecret" {
		t.Fatalf("auth header %q", auth)
	}
	if strings.Contains(err.Error(), "topsecret") {
		t.Fatal("secret leaked into an error")
	}
	if err := c.Health(context.Background()); err == nil {
		t.Fatal("a redirect must be an error, not followed")
	}
}

func TestStartSweepRetriesAnEmptyBodyWhenTheHubRejectsJSON(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		bodies = append(bodies, string(b))
		if len(b) > 0 {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"bad-request","detail":"this call takes no body"}`))
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"sw_1","lease_expires_at":1,"config_version":1,"heartbeat_interval_seconds":45}`))
	}))
	defer srv.Close()
	c, err := NewHubClient(strings.TrimPrefix(srv.URL, "http://"), secrets.New("s"), nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := c.StartSweep(context.Background(), api.SweepManual)
	if err != nil || out.ID != "sw_1" {
		t.Fatalf("%+v %v", out, err)
	}
	if len(bodies) != 2 || bodies[0] == "" || bodies[1] != "" {
		t.Fatalf("bodies %q", bodies)
	}
}
