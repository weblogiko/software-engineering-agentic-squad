package hub

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
)

// Errors of the Ledger. The Runner API maps each to a status and code.
var (
	ErrSweepActive     = errors.New("a Sweep is already running")
	ErrPaused          = errors.New("the Hub is paused")
	ErrUnknownSweep    = errors.New("unknown Sweep")
	ErrSweepNotRunning = errors.New("the Sweep is not running")
	ErrUnknownRun      = errors.New("unknown Run")
	ErrRunAbandoned    = errors.New("the Run lease expired and the Run was marked abandoned")
	ErrRunConflict     = errors.New("the Run already finished with a different status")
	ErrRunNotRunning   = errors.New("the Run is not running")
	// ErrConfigChanged means the active config is no longer the version the
	// caller read. squad init writes nothing and the operator runs it again,
	// so two updates that read the same body cannot erase each other's Board.
	ErrConfigChanged = errors.New("the config changed")
)

// Refusal is returned by StartRun when the Hub decides a Run may not start.
type Refusal struct {
	Reason string
	Detail string
}

func (r *Refusal) Error() string { return "run refused: " + r.Reason + ": " + r.Detail }

func newID(prefix string) string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		panic(err) // the OS random source failing is not recoverable
	}
	return prefix + "_" + hex.EncodeToString(b)
}

// ---- configuration -------------------------------------------------------

// AddConfigVersion appends a configuration version and makes it the active
// one. History is never edited, so it is the audit log (ADR 0003).
func (s *Store) AddConfigVersion(body api.ConfigBody, author, note string) (int, error) {
	if err := body.Validate(); err != nil {
		return 0, err
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return 0, err
	}
	var version int
	err = s.inTx(func(tx *sql.Tx) error {
		if err := tx.QueryRow(`SELECT COALESCE(max(version), 0) + 1 FROM config_versions`).Scan(&version); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE config_versions SET active = 0 WHERE active = 1`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO config_versions(version, body, author, note, created_at, active) VALUES (?, ?, ?, ?, ?, 1)`,
			version, string(raw), author, note, s.now().Unix())
		return err
	})
	return version, err
}

// AddConfigVersionFrom appends a version only when readVersion is still the
// active one. Otherwise it writes nothing and returns ErrConfigChanged.
func (s *Store) AddConfigVersionFrom(body api.ConfigBody, author, note string, readVersion int) (int, error) {
	if err := body.Validate(); err != nil {
		return 0, err
	}
	raw, err := json.Marshal(body)
	if err != nil {
		return 0, err
	}
	var version int
	err = s.inTx(func(tx *sql.Tx) error {
		var active int
		switch err := tx.QueryRow(`SELECT version FROM config_versions WHERE active = 1`).Scan(&active); {
		case errors.Is(err, sql.ErrNoRows):
			return ErrConfigChanged
		case err != nil:
			return err
		case active != readVersion:
			return ErrConfigChanged
		}
		if err := tx.QueryRow(`SELECT COALESCE(max(version), 0) + 1 FROM config_versions`).Scan(&version); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE config_versions SET active = 0 WHERE active = 1`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO config_versions(version, body, author, note, created_at, active) VALUES (?, ?, ?, ?, ?, 1)`,
			version, string(raw), author, note, s.now().Unix())
		return err
	})
	return version, err
}

// ActiveConfig returns the active configuration, seeding the inert default

// as version 1 if the Hub has none yet.
func (s *Store) ActiveConfig() (api.ConfigResponse, error) {
	cfg, err := s.queryActiveConfig()
	if errors.Is(err, errNotFound) {
		if _, err := s.AddConfigVersion(api.DefaultConfig(), "host", "initial default"); err != nil {
			return api.ConfigResponse{}, err
		}
		return s.queryActiveConfig()
	}
	return cfg, err
}

func (s *Store) queryActiveConfig() (api.ConfigResponse, error) {
	return queryActiveConfig(s.db)
}

type queryer interface {
	QueryRow(query string, args ...any) *sql.Row
}

func queryActiveConfig(q queryer) (api.ConfigResponse, error) {
	var c api.ConfigResponse
	var body string
	err := q.QueryRow(`SELECT version, body, author, created_at FROM config_versions WHERE active = 1`).
		Scan(&c.Version, &body, &c.Author, &c.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return c, errNotFound
	}
	if err != nil {
		return c, err
	}
	if err := json.Unmarshal([]byte(body), &c.Body); err != nil {
		return c, fmt.Errorf("stored config version %d is unreadable: %w", c.Version, err)
	}
	return c, nil
}

// Paused reports the Pause flag (decision 36).
func (s *Store) Paused() (bool, error) { return paused(s.db) }

func paused(q queryer) (bool, error) {
	var v string
	err := q.QueryRow(`SELECT value FROM settings WHERE key = 'paused'`).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return v == "1", err
}

// SetPaused sets the Pause flag and records who did it.
func (s *Store) SetPaused(on bool, by string) error {
	v := "0"
	if on {
		v = "1"
	}
	return s.inTx(func(tx *sql.Tx) error {
		now := s.now().Unix()
		if _, err := tx.Exec(`INSERT INTO settings(key, value, updated_at, updated_by) VALUES ('paused', ?, ?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at, updated_by = excluded.updated_by`, v, now, by); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO events(at, kind, actor, message) VALUES (?, 'pause.changed', ?, ?)`, now, by, "paused="+v)
		return err
	})
}

// ---- leases --------------------------------------------------------------

// expireLeases marks Sweeps and Runs whose lease lapsed as abandoned. It is
// called inside every deciding transaction, and by a periodic timer.
func (s *Store) expireLeases(tx *sql.Tx, now int64) (sweeps, runs int, err error) {
	rows, err := tx.Query(`SELECT id, ticket FROM runs WHERE status = 'running' AND lease_expires_at < ?`, now)
	if err != nil {
		return 0, 0, err
	}
	type lapsed struct{ id, ticket string }
	var lapse []lapsed
	for rows.Next() {
		var l lapsed
		if err := rows.Scan(&l.id, &l.ticket); err != nil {
			rows.Close()
			return 0, 0, err
		}
		lapse = append(lapse, l)
	}
	rows.Close()
	for _, l := range lapse {
		if _, err := tx.Exec(`UPDATE runs SET status = 'abandoned', finished_at = ?, error = 'lease expired: no heartbeat' WHERE id = ?`, now, l.id); err != nil {
			return 0, 0, err
		}
		if _, err := tx.Exec(`INSERT INTO events(at, kind, actor, run_id, ticket, message) VALUES (?, 'run.abandoned', 'hub', ?, ?, 'no heartbeat before the lease expired')`,
			now, l.id, l.ticket); err != nil {
			return 0, 0, err
		}
	}
	res, err := tx.Exec(`UPDATE sweeps SET status = 'abandoned', finished_at = ? WHERE status = 'running' AND lease_expires_at < ?`, now, now)
	if err != nil {
		return 0, 0, err
	}
	n, _ := res.RowsAffected()
	return int(n), len(lapse), nil
}

// ExpireLeases is the periodic sweep for abandoned Sweeps and Runs.
func (s *Store) ExpireLeases() (sweeps, runs int, err error) {
	err = s.inTx(func(tx *sql.Tx) error {
		sweeps, runs, err = s.expireLeases(tx, s.now().Unix())
		return err
	})
	return
}

// ---- sweeps --------------------------------------------------------------

// StartSweep grants the Sweep lease, or returns ErrSweepActive or ErrPaused.
// startedBy is manual, scheduled or unknown; empty means unknown.
func (s *Store) StartSweep(startedBy string) (api.SweepStartResponse, error) {
	if startedBy == "" {
		startedBy = api.SweepUnknown
	}
	if err := (api.SweepStartRequest{StartedBy: startedBy}).Validate(); err != nil {
		return api.SweepStartResponse{}, err
	}
	var out api.SweepStartResponse
	err := s.inTx(func(tx *sql.Tx) error {
		now := s.now().Unix()
		if _, _, err := s.expireLeases(tx, now); err != nil {
			return err
		}
		if p, err := paused(tx); err != nil {
			return err
		} else if p {
			return ErrPaused
		}
		var running int
		if err := tx.QueryRow(`SELECT count(*) FROM sweeps WHERE status = 'running'`).Scan(&running); err != nil {
			return err
		}
		if running > 0 {
			return ErrSweepActive
		}
		cfg, err := queryActiveConfig(tx)
		if errors.Is(err, errNotFound) {
			// First ever Sweep: seed the inert default inside this transaction.
			raw, _ := json.Marshal(api.DefaultConfig())
			if _, err := tx.Exec(`INSERT INTO config_versions(version, body, author, note, created_at, active) VALUES (1, ?, 'host', 'initial default', ?, 1)`, string(raw), now); err != nil {
				return err
			}
			cfg, err = queryActiveConfig(tx)
		}
		if err != nil {
			return err
		}
		out = api.SweepStartResponse{
			ID: newID("sw"), LeaseExpiresAt: now + int64(api.SweepLease/time.Second),
			ConfigVersion: cfg.Version, HeartbeatIntervalSeconds: int(api.HeartbeatInterval / time.Second),
		}
		if _, err := tx.Exec(`INSERT INTO sweeps(id, started_at, status, lease_expires_at, config_version, started_by) VALUES (?, ?, 'running', ?, ?, ?)`,
			out.ID, now, out.LeaseExpiresAt, cfg.Version, startedBy); err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO events(at, kind, actor, sweep_id, message) VALUES (?, 'sweep.started', 'hub', ?, '')`, now, out.ID)
		return err
	})
	return out, err
}

func sweepState(tx *sql.Tx, id string) (status string, lease int64, err error) {
	err = tx.QueryRow(`SELECT status, lease_expires_at FROM sweeps WHERE id = ?`, id).Scan(&status, &lease)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, ErrUnknownSweep
	}
	return
}

// SweepHeartbeat renews a running Sweep's lease.
func (s *Store) SweepHeartbeat(id string) (int64, error) {
	var lease int64
	err := s.inTx(func(tx *sql.Tx) error {
		now := s.now().Unix()
		if _, _, err := s.expireLeases(tx, now); err != nil {
			return err
		}
		status, _, err := sweepState(tx, id)
		if err != nil {
			return err
		}
		if status != "running" {
			return ErrSweepNotRunning
		}
		lease = now + int64(api.SweepLease/time.Second)
		_, err = tx.Exec(`UPDATE sweeps SET lease_expires_at = ? WHERE id = ?`, lease, id)
		return err
	})
	return lease, err
}

// FinishSweep releases the Sweep lease.
func (s *Store) FinishSweep(id, status string, summary map[string]any) error {
	if status != "finished" && status != "failed" {
		return fmt.Errorf("sweep status must be finished or failed")
	}
	raw, err := json.Marshal(summary)
	if err != nil || summary == nil {
		raw = []byte("{}")
	}
	if len(raw) > 16<<10 {
		return fmt.Errorf("summary too large")
	}
	return s.inTx(func(tx *sql.Tx) error {
		now := s.now().Unix()
		cur, _, err := sweepState(tx, id)
		if err != nil {
			return err
		}
		if cur == status {
			return nil // idempotent
		}
		if cur != "running" {
			return ErrSweepNotRunning
		}
		if _, err := tx.Exec(`UPDATE sweeps SET status = ?, finished_at = ?, summary = ? WHERE id = ?`, status, now, string(raw), id); err != nil {
			return err
		}
		_, err = tx.Exec(`INSERT INTO events(at, kind, actor, sweep_id, message) VALUES (?, 'sweep.'||?, 'hub', ?, '')`, now, status, id)
		return err
	})
}

// RecordPreflight stores pre-flight results as events (for the Health and
// Config pages) and updates the status of any repo they concern.
func (s *Store) RecordPreflight(sweepID string, checks []api.Check) error {
	return s.inTx(func(tx *sql.Tx) error {
		now := s.now().Unix()
		status, _, err := sweepState(tx, sweepID)
		if err != nil {
			return err
		}
		if status != "running" {
			return ErrSweepNotRunning
		}
		for _, c := range checks {
			data, _ := json.Marshal(map[string]any{"name": c.Name, "status": c.Status, "repo": c.Repo})
			if _, err := tx.Exec(`INSERT INTO events(at, kind, actor, sweep_id, message, data) VALUES (?, 'preflight', 'runner', ?, ?, ?)`,
				now, sweepID, c.Detail, string(data)); err != nil {
				return err
			}
			if c.Repo == "" {
				continue
			}
			repoStatus := map[string]string{api.CheckOK: "active", api.CheckFail: "blocked", api.CheckWarn: "pending"}[c.Status]
			if _, err := tx.Exec(`INSERT INTO repos(full_name, status, detail, updated_at) VALUES (?, ?, ?, ?)
				ON CONFLICT(full_name) DO UPDATE SET status = excluded.status, detail = excluded.detail, updated_at = excluded.updated_at`,
				strings.ToLower(c.Repo), repoStatus, c.Detail, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// ---- runs ----------------------------------------------------------------

// StartRun is the one place that decides whether a Run may start. It runs in
// a single transaction, so the budget guard, retry cap, concurrency limit and
// one-Run-per-Ticket rule cannot be raced or bypassed (docs/hub-api.md).
func (s *Store) StartRun(req api.RunStartRequest) (api.RunStartResponse, error) {
	var out api.RunStartResponse
	err := s.inTx(func(tx *sql.Tx) error {
		now := s.now().Unix()
		if _, _, err := s.expireLeases(tx, now); err != nil {
			return err
		}
		status, _, err := sweepState(tx, req.SweepID)
		if err != nil {
			return err
		}
		if status != "running" {
			return &Refusal{api.ReasonSweepNotActive, "the Sweep is " + status}
		}
		// Pause is checked when a Sweep starts, but a Sweep can run for a long
		// time: an Operator who pauses meanwhile expects no further Run to
		// start. Runs already started are not touched.
		if p, err := paused(tx); err != nil {
			return err
		} else if p {
			return &Refusal{api.ReasonPaused, "the Hub is paused by an Operator"}
		}
		cfg, err := queryActiveConfig(tx)
		if err != nil {
			return err
		}
		if !cfg.Body.AgentEnabled(req.Agent) {
			return &Refusal{api.ReasonAgentDisabled, fmt.Sprintf("agent %q is not enabled", req.Agent)}
		}
		if req.Repo != "" {
			var rs string
			err := tx.QueryRow(`SELECT status FROM repos WHERE full_name = ?`, strings.ToLower(req.Repo)).Scan(&rs)
			if errors.Is(err, sql.ErrNoRows) {
				rs = "unknown"
			} else if err != nil {
				return err
			}
			if rs != "active" {
				return &Refusal{api.ReasonRepoNotActive, fmt.Sprintf("repo %s is %s", req.Repo, rs)}
			}
		}
		var busy int
		if err := tx.QueryRow(`SELECT count(*) FROM runs WHERE lower(ticket) = lower(?) AND status = 'running'`, req.Ticket).Scan(&busy); err != nil {
			return err
		}
		if busy > 0 {
			return &Refusal{api.ReasonTicketBusy, "another Run holds this Ticket"}
		}
		// Failures since the last success, and since the last Run row a Sweep
		// closed by seeing this Ticket in Needs Human. The boundary is a rowid,
		// so a Run that starts in the same second still counts. The Sweep is
		// what reports the column (AddEvent). The Hub does not read the Board,
		// so a move no Sweep saw leaves the streak as it was.
		// lower() so a report or a Run stored under a different spelling of the
		// repo name still belongs to this Ticket. SQLite's = is case-sensitive.
		var failures int
		if err := tx.QueryRow(`SELECT count(*) FROM runs WHERE lower(ticket) = lower(?) AND status IN ('failed', 'abandoned')
			AND rowid > COALESCE((SELECT max(rowid) FROM runs WHERE lower(ticket) = lower(?) AND status = 'succeeded'), 0)
			AND rowid > COALESCE((SELECT max(after_rowid) FROM retry_clears WHERE lower(ticket) = lower(?)), 0)`,
			req.Ticket, req.Ticket, req.Ticket).Scan(&failures); err != nil {
			return err
		}
		// The PM reads every To Do card. A failed Card Run is handed to a human
		// on the Board (the card moves to Needs Human and the Ticket is
		// commented), so earlier failures must not stop the next read.
		// "pm" is dispatch.AgentPM. Other agents keep the cap.
		if req.Agent != "pm" && failures >= cfg.Body.RetryLimit {
			return &Refusal{api.ReasonRetryCap, fmt.Sprintf("%d failed attempts in a row; a human must look at this Ticket", failures)}
		}
		if cfg.Body.BudgetDailyUSD > 0 {
			dayStart := now - now%86400
			var spent float64
			var unpriced int
			if err := tx.QueryRow(`SELECT COALESCE(SUM(u.usd_estimated), 0),
				COALESCE(SUM(CASE WHEN COALESCE(u.measured, 0) = 0 AND (COALESCE(u.tokens_in, 0) + COALESCE(u.tokens_out, 0) + COALESCE(u.tokens_cached, 0)) > 0 THEN 1 ELSE 0 END), 0)
				FROM run_usage u JOIN runs r ON r.id = u.run_id WHERE r.started_at >= ?`, dayStart).Scan(&spent, &unpriced); err != nil {
				return err
			}
			if unpriced > 0 {
				return &Refusal{api.ReasonBudgetExhausted, fmt.Sprintf("a Run today reported tokens but no cost, so the daily budget of %.2f USD cannot be checked", cfg.Body.BudgetDailyUSD)}
			}
			if spent >= cfg.Body.BudgetDailyUSD {
				return &Refusal{api.ReasonBudgetExhausted, fmt.Sprintf("estimated spend today %.2f USD reached the budget of %.2f", spent, cfg.Body.BudgetDailyUSD)}
			}
		}
		var running int
		if err := tx.QueryRow(`SELECT count(*) FROM runs WHERE status = 'running'`).Scan(&running); err != nil {
			return err
		}
		if running >= cfg.Body.Concurrency {
			return &Refusal{api.ReasonConcurrency, fmt.Sprintf("%d Runs already running (limit %d)", running, cfg.Body.Concurrency)}
		}

		out = api.RunStartResponse{
			ID: newID("run"), Attempt: failures + 1,
			LeaseExpiresAt:           now + int64(api.RunLease/time.Second),
			HeartbeatIntervalSeconds: int(api.HeartbeatInterval / time.Second),
		}
		if _, err := tx.Exec(`INSERT INTO runs(id, sweep_id, ticket, repo, agent, platform, model, status, attempt, started_at, heartbeat_at, lease_expires_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, 'running', ?, ?, ?, ?)`,
			out.ID, req.SweepID, req.Ticket, req.Repo, req.Agent, req.Platform, req.Model, out.Attempt, now, now, out.LeaseExpiresAt); err != nil {
			if isUnique(err) { // lost a race the checks above could not see
				return &Refusal{api.ReasonTicketBusy, "another Run holds this Ticket"}
			}
			return err
		}
		_, err = tx.Exec(`INSERT INTO events(at, kind, actor, sweep_id, run_id, ticket, message) VALUES (?, 'run.started', 'hub', ?, ?, ?, ?)`,
			now, req.SweepID, out.ID, req.Ticket, req.Agent+" on "+req.Platform)
		return err
	})
	return out, err
}

// RunHeartbeat renews a Run's lease, and its Sweep's lease with it.
func (s *Store) RunHeartbeat(id string) (int64, error) {
	var lease int64
	err := s.inTx(func(tx *sql.Tx) error {
		now := s.now().Unix()
		if _, _, err := s.expireLeases(tx, now); err != nil {
			return err
		}
		var status, sweep string
		err := tx.QueryRow(`SELECT status, COALESCE(sweep_id, '') FROM runs WHERE id = ?`, id).Scan(&status, &sweep)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUnknownRun
		}
		if err != nil {
			return err
		}
		if status == "abandoned" {
			return ErrRunAbandoned
		}
		if status != "running" {
			return fmt.Errorf("%w (it is %s)", ErrRunNotRunning, status)
		}
		lease = now + int64(api.RunLease/time.Second)
		if _, err := tx.Exec(`UPDATE runs SET heartbeat_at = ?, lease_expires_at = ? WHERE id = ?`, now, lease, id); err != nil {
			return err
		}
		if sweep != "" {
			_, err = tx.Exec(`UPDATE sweeps SET lease_expires_at = ? WHERE id = ? AND status = 'running'`, now+int64(api.SweepLease/time.Second), sweep)
		}
		return err
	})
	return lease, err
}

// FinishRun stores a Run's outcome and usage. Finishing twice with the same
// status is accepted (a retried request). A Run already marked abandoned keeps
// that status, but its usage is still recorded because the money was spent.
func (s *Store) FinishRun(id string, req api.RunFinishRequest) error {
	if err := req.Validate(); err != nil {
		return err
	}
	return s.inTx(func(tx *sql.Tx) error {
		now := s.now().Unix()
		var status, ticket string
		err := tx.QueryRow(`SELECT status, ticket FROM runs WHERE id = ?`, id).Scan(&status, &ticket)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrUnknownRun
		}
		if err != nil {
			return err
		}
		if status == req.Status {
			return nil
		}
		abandoned := status == "abandoned"
		if status != "running" && !abandoned {
			return ErrRunConflict
		}
		if !abandoned {
			if _, err := tx.Exec(`UPDATE runs SET status = ?, finished_at = ?, exit_code = ?, log_path = ?, error = ? WHERE id = ?`,
				req.Status, now, req.ExitCode, req.LogPath, req.Error, id); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO run_usage(run_id, tokens_in, tokens_out, tokens_cached, usd_estimated, measured, price_version)
			VALUES (?, ?, ?, ?, ?, ?, NULLIF(?, 0))
			ON CONFLICT(run_id) DO UPDATE SET tokens_in = excluded.tokens_in, tokens_out = excluded.tokens_out,
			tokens_cached = excluded.tokens_cached, usd_estimated = excluded.usd_estimated, measured = excluded.measured, price_version = excluded.price_version`,
			id, req.TokensIn, req.TokensOut, req.TokensCached, req.USDEstimated, boolInt(req.Measured), req.PriceVersion); err != nil {
			return err
		}
		if abandoned {
			return ErrRunAbandoned
		}
		_, err = tx.Exec(`INSERT INTO events(at, kind, actor, run_id, ticket, message) VALUES (?, 'run.'||?, 'hub', ?, ?, ?)`,
			now, req.Status, id, ticket, req.Error)
		return err
	})
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// RunsForTicket returns the active and past Runs of a Ticket, newest first.
func (s *Store) RunsForTicket(ticket string, limit int) ([]api.RunInfo, error) {
	if limit < 1 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.Query(`SELECT id, ticket, repo, agent, platform, model, status, attempt, started_at, finished_at, exit_code, error
		FROM runs WHERE lower(ticket) = lower(?) ORDER BY rowid DESC LIMIT ?`, ticket, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []api.RunInfo{}
	for rows.Next() {
		var r api.RunInfo
		var fin, exit sql.NullInt64
		if err := rows.Scan(&r.ID, &r.Ticket, &r.Repo, &r.Agent, &r.Platform, &r.Model, &r.Status, &r.Attempt, &r.StartedAt, &fin, &exit, &r.Error); err != nil {
			return nil, err
		}
		if fin.Valid {
			v := fin.Int64
			r.FinishedAt = &v
		}
		if exit.Valid {
			v := int(exit.Int64)
			r.ExitCode = &v
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// AddEvent records free-form activity from the Runner.
func (s *Store) AddEvent(actor string, e api.EventRequest) error {
	if err := e.Validate(); err != nil {
		return err
	}
	data := []byte("{}")
	if e.Data != nil {
		var err error
		if data, err = json.Marshal(e.Data); err != nil {
			return err
		}
		if len(data) > 8<<10 {
			return errors.New("event data larger than 8 KiB")
		}
	}
	now := s.now().Unix()
	// The event and its retry clear commit together. A crash between the two
	// used to leave the announcement stored and the streak open; the next
	// Sweep would then have nothing new to report if the card had already left
	// Needs Human.
	return s.inTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO events(at, kind, actor, sweep_id, run_id, ticket, message, data) VALUES (?, ?, ?, NULLIF(?, ''), NULLIF(?, ''), NULLIF(?, ''), ?, ?)`,
			now, e.Kind, actor, e.SweepID, e.RunID, e.Ticket, e.Message, string(data)); err != nil {
			return err
		}
		if e.Kind == "ticket.needs-human" && e.Ticket != "" {
			// A Sweep saw this Ticket's card in Needs Human. That closes
			// every failure already stored for the Ticket. A Run that is
			// still going is left out of the mark: when it later fails,
			// that failure counts, because its rowid is higher. The
			// conflict clause keeps the further mark.
			var boundary int64
			if err := tx.QueryRow(`SELECT COALESCE(max(rowid), 0) FROM runs WHERE lower(ticket) = lower(?) AND status != 'running'`, e.Ticket).Scan(&boundary); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO retry_clears(ticket, cleared_at, after_rowid) VALUES (?, ?, ?)
				ON CONFLICT(ticket) DO UPDATE SET
					cleared_at = excluded.cleared_at,
					after_rowid = excluded.after_rowid
				WHERE excluded.after_rowid >= retry_clears.after_rowid`, e.Ticket, now, boundary); err != nil {
				return err
			}
		}
		if e.Kind == "pr.needs-human" || e.Kind == "ticket.needs-human" {
			// The Runner repeats these on every Sweep for as long as a Ticket or PR
			// waits for a person, so they would grow without bound. The Needs Human
			// page only reads those newer than needsHumanKeep, so older ones go.
			// retry_clears is the durable mark: pruning the event must not reopen
			// the streak.
			if _, err := tx.Exec(`DELETE FROM events WHERE kind IN ('pr.needs-human', 'ticket.needs-human') AND at < ?`, now-int64(needsHumanKeep/time.Second)); err != nil {
				return err
			}
		}
		return nil
	})
}
