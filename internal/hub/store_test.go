package hub

import (
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "hub.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// fakeClock is a settable clock.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }
func newClock() *fakeClock                   { return &fakeClock{t: time.Unix(1_800_000_000, 0)} }

func TestSchemaHasTheTablesOfHubAPIDoc(t *testing.T) {
	s := newStore(t)
	got, err := s.Tables()
	if err != nil {
		t.Fatal(err)
	}
	// The tables of docs/hub-api.md plus sessions, settings, the retry-clear
	// mark and the migration bookkeeping.
	want := []string{"config_versions", "events", "price_table", "repos", "retry_clears", "run_usage", "runs",
		"schema_migrations", "sessions", "settings", "sweeps", "users"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tables = %v\nwant     %v", got, want)
	}
}

func TestOpenCreatesPrivateFileAndMigratesIdempotently(t *testing.T) {
	p := filepath.Join(t.TempDir(), "hub.db")
	s, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	if v, _ := s.SchemaVersion(); v != 3 {
		t.Fatalf("schema version = %d", v)
	}
	s.Close()
	fi, _ := os.Stat(p)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("db mode = %v, want 0600", fi.Mode().Perm())
	}
	s2, err := Open(p) // second open must not re-apply or fail
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if v, _ := s2.SchemaVersion(); v != 3 {
		t.Fatalf("schema version after reopen = %d", v)
	}
}

func TestOpenReadOnlyDoesNotCreateOrMigrate(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "nope.db")
	if _, err := OpenReadOnly(missing); err == nil {
		t.Fatal("missing database must fail")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatal("OpenReadOnly must not create the file")
	}
	p := filepath.Join(dir, "hub.db")
	s, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	ro, err := OpenReadOnly(p)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	if _, err := ro.LatestSweep(); err != nil {
		t.Fatal(err)
	}
	if _, err := ro.db.Exec(`INSERT INTO settings(key,value,updated_at,updated_by) VALUES ('x','1',1,'t')`); err == nil {
		t.Fatal("read-only open must refuse writes")
	}
}

func TestNeedsHumanAndLatestSweepWorkOnASchemaVersion1Database(t *testing.T) {
	body, err := schemaFS.ReadFile("schema/001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "hub.db")
	db, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(body)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO sweeps(id, started_at, status, lease_expires_at) VALUES ('sw_1', 100, 'running', 150)`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	ro, err := OpenReadOnly(p)
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	items, err := ro.NeedsHuman()
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Fatalf("items %v", items)
	}
	latest, err := ro.LatestSweep()
	if err != nil || latest == nil || latest.StartedBy != "unknown" || latest.LeaseExpiresAt != 150 {
		t.Fatalf("%+v %v", latest, err)
	}
}

func TestForeignKeysAndJSONChecksAreEnforced(t *testing.T) {
	s := newStore(t)
	if _, err := s.db.Exec(`INSERT INTO sessions(token_hash,user_id,created_at,expires_at) VALUES ('x',999,1,2)`); err == nil {
		t.Fatal("foreign keys must be on")
	}
	if _, err := s.db.Exec(`INSERT INTO config_versions(version,body,author,created_at) VALUES (1,'not json','a',1)`); err == nil {
		t.Fatal("config body must be valid JSON")
	}
}

func TestSchemaEnforcesLeaseRules(t *testing.T) {
	s := newStore(t)
	ins := func(q string, a ...any) error { _, err := s.db.Exec(q, a...); return err }

	// Only one running Sweep (the Sweep lease is a lock).
	q := `INSERT INTO sweeps(id,started_at,status,lease_expires_at) VALUES (?,?,?,?)`
	if err := ins(q, "s1", 1, "running", 100); err != nil {
		t.Fatal(err)
	}
	if err := ins(q, "s2", 2, "running", 100); err == nil {
		t.Fatal("two running sweeps must be impossible")
	}
	if err := ins(q, "s3", 3, "finished", 100); err != nil {
		t.Fatalf("finished sweeps are unlimited: %v", err)
	}

	// Only one running Run per Ticket.
	rq := `INSERT INTO runs(id,sweep_id,ticket,agent,platform,status,started_at,heartbeat_at,lease_expires_at) VALUES (?,?,?,?,?,?,?,?,?)`
	if err := ins(rq, "r1", "s1", "o/r#1", "impl-go", "claude", "running", 1, 1, 100); err != nil {
		t.Fatal(err)
	}
	if err := ins(rq, "r2", "s1", "o/r#1", "reviewer-go", "claude", "running", 1, 1, 100); err == nil {
		t.Fatal("two running Runs on one Ticket must be impossible")
	}
	if err := ins(rq, "r3", "s1", "o/r#2", "impl-go", "claude", "running", 1, 1, 100); err != nil {
		t.Fatalf("a different Ticket is fine: %v", err)
	}
	if err := ins(rq, "r4", "s1", "o/r#1", "impl-go", "claude", "failed", 1, 1, 100); err != nil {
		t.Fatalf("history rows are fine: %v", err)
	}
}

func TestConfigVersionsHaveOneActive(t *testing.T) {
	s := newStore(t)
	q := `INSERT INTO config_versions(version,body,author,created_at,active) VALUES (?,?,?,?,?)`
	if _, err := s.db.Exec(q, 1, `{}`, "host", 1, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(q, 2, `{}`, "host", 2, 1); err == nil {
		t.Fatal("two active config versions must be impossible")
	}
	if _, err := s.db.Exec(q, 2, `{}`, "host", 2, 0); err != nil {
		t.Fatal(err)
	}
}

func TestUsernameRoleAndSessionChecks(t *testing.T) {
	s := newStore(t)
	if _, err := s.db.Exec(`INSERT INTO users(username,password_hash,role,created_at,updated_at) VALUES ('Alice','h','viewer',1,1)`); err == nil {
		t.Fatal("uppercase usernames must be rejected by the schema")
	}
	if _, err := s.db.Exec(`INSERT INTO users(username,password_hash,role,created_at,updated_at) VALUES ('alice','h','admin',1,1)`); err == nil || !strings.Contains(err.Error(), "CHECK") {
		t.Fatalf("unknown role must be rejected, got %v", err)
	}
}
