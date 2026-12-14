package hub

import (
	"errors"
	"testing"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
)

func TestAddConfigVersionFromWritesOnlyTheVersionItRead(t *testing.T) {
	s := newStore(t)
	if _, err := s.AddConfigVersionFrom(api.DefaultConfig(), "host", "squad init", 1); !errors.Is(err, ErrConfigChanged) {
		t.Fatalf("no active config: %v", err)
	}
	var n int
	if err := s.db.QueryRow(`SELECT count(*) FROM config_versions`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a refused publish must not insert a row: %d %v", n, err)
	}

	seeded, err := s.ActiveConfig()
	if err != nil || seeded.Version != 1 {
		t.Fatalf("seed: %+v %v", seeded, err)
	}
	next := seeded.Body
	next.Concurrency = 2
	v, err := s.AddConfigVersionFrom(next, "host", "squad init", seeded.Version)
	if err != nil || v != 2 {
		t.Fatalf("publish: version %d err %v", v, err)
	}

	other := next
	other.Concurrency = 3
	if _, err := s.AddConfigVersion(other, "operator", ""); err != nil {
		t.Fatal(err)
	}
	stale := next
	stale.Concurrency = 4
	if _, err := s.AddConfigVersionFrom(stale, "host", "squad init", v); !errors.Is(err, ErrConfigChanged) {
		t.Fatalf("stale publish: %v", err)
	}
	got, err := s.ActiveConfig()
	if err != nil || got.Version != 3 || got.Body.Concurrency != 3 || got.Author != "operator" {
		t.Fatalf("active config %+v %v", got, err)
	}
	var active int
	if err := s.db.QueryRow(`SELECT count(*), sum(active) FROM config_versions`).Scan(&n, &active); err != nil || n != 3 || active != 1 {
		t.Fatalf("rows %d active %d: %v", n, active, err)
	}
}
