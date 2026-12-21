package hub

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
)

// Read-only queries behind the UI pages (ROADMAP decision 36). Everything
// that comes back from Tickets, PRs, logs, events or errors is untrusted:
// these functions only bound it (clip). Escaping is the templates' job.

const (
	maxFieldRunes   = 300 // one reason, error or detail
	maxTicketRunes  = 120
	activityPage    = 25
	maxActivityPage = 1000
	recentSweeps    = 15
	costDays        = 14
	needsHumanLimit = 100
	configHistory   = 50
	needsHumanGrace = 7 * 24 * time.Hour // window when no Sweep has finished yet
	// needsHumanKeep is how long a needs-human event is kept, and how far back
	// a Ticket that hit the retry cap stays listed. The Runner repeats the
	// events every Sweep, so without it the events table grows with uptime and
	// a Ticket a person finished by hand would stay on the page for good.
	needsHumanKeep = 14 * 24 * time.Hour
)

// clip makes untrusted text one bounded line: whitespace collapsed, control
// characters dropped, cut at max runes.
func clip(s string, max int) string {
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\n' && r != '\t' && r != '\r' || r == 0x7f {
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	return string([]rune(s)[:max]) + "…"
}

func fmtTime(unix int64) string {
	if unix <= 0 {
		return "-"
	}
	return time.Unix(unix, 0).UTC().Format("2006-01-02 15:04:05") + " UTC"
}

func fmtDur(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	return d.Truncate(time.Second).String()
}

// ---- Needs Human ---------------------------------------------------------

// NeedsHumanItem is one Ticket or PR waiting for a person.
type NeedsHumanItem struct {
	Source    string // "PR flagged by the Runner", "Ticket in Needs Human" or "Retry cap reached"
	Ticket    string
	Reason    string
	FirstSeen int64
	LastSeen  int64
	Count     int
}

// NeedsHuman lists what currently needs a person. pr.needs-human and
// ticket.needs-human events (the latter for Tickets in the Needs Human column)
// are repeated by the Runner on every Sweep, so they are folded to one row per
// Ticket with first-seen, last-seen and a count. A flag is current while it
// was seen since the latest finished Sweep started (or within 7 days if none
// has finished); "first seen" is therefore bounded by that window. Tickets
// whose consecutive failed or abandoned Runs reached the retry cap, with no
// Run in flight, are listed too, for needsHumanKeep after their last failure:
// one a person then finished by hand ages out instead of staying for good.
// A streak a Sweep closed by seeing the card in Needs Human is not listed.
func (s *Store) NeedsHuman() ([]NeedsHumanItem, error) {
	now := s.now().Unix()
	cutoff := now - int64(needsHumanGrace/time.Second)
	var last sql.NullInt64
	if err := s.db.QueryRow(`SELECT max(started_at) FROM sweeps WHERE status = 'finished'`).Scan(&last); err != nil {
		return nil, err
	}
	if last.Valid {
		cutoff = last.Int64
	}
	rows, err := s.db.Query(`SELECT e.ticket, min(e.at), max(e.at), count(*),
			(SELECT message FROM events x WHERE x.kind IN ('pr.needs-human', 'ticket.needs-human') AND x.ticket = e.ticket ORDER BY x.id DESC LIMIT 1),
			(SELECT kind FROM events x WHERE x.kind IN ('pr.needs-human', 'ticket.needs-human') AND x.ticket = e.ticket ORDER BY x.id DESC LIMIT 1)
		FROM events e WHERE e.kind IN ('pr.needs-human', 'ticket.needs-human') AND e.ticket IS NOT NULL AND e.at >= ?
		GROUP BY e.ticket ORDER BY max(e.at) DESC, e.ticket LIMIT ?`, cutoff, needsHumanLimit)
	if err != nil {
		return nil, err
	}
	var out []NeedsHumanItem
	for rows.Next() {
		var it NeedsHumanItem
		var reason, kind sql.NullString
		if err := rows.Scan(&it.Ticket, &it.FirstSeen, &it.LastSeen, &it.Count, &reason, &kind); err != nil {
			_ = rows.Close()
			return nil, err
		}
		it.Source = "PR flagged by the Runner"
		if kind.String == "ticket.needs-human" {
			it.Source = "Ticket in Needs Human"
		}
		it.Ticket, it.Reason = clip(it.Ticket, maxTicketRunes), clip(reason.String, maxFieldRunes)
		out = append(out, it)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	limit := 1
	if cfg, err := queryActiveConfig(s.db); err == nil && cfg.Body.RetryLimit > 1 {
		limit = cfg.Body.RetryLimit
	} else if err != nil && !errors.Is(err, errNotFound) {
		return nil, err
	}
	if !s.hasTable("retry_clears") {
		return out, nil
	}
	rows, err = s.db.Query(`SELECT min(r.ticket), count(*), min(r.started_at), max(r.started_at),
			(SELECT x.error FROM runs x WHERE lower(x.ticket) = lower(r.ticket) AND x.status IN ('failed', 'abandoned') ORDER BY x.rowid DESC LIMIT 1)
		FROM runs r
		WHERE r.status IN ('failed', 'abandoned')
		  AND r.agent != 'pm'
		  AND r.rowid > COALESCE((SELECT max(s.rowid) FROM runs s WHERE lower(s.ticket) = lower(r.ticket) AND s.status = 'succeeded'), 0)
		  AND r.rowid > COALESCE((SELECT max(c.after_rowid) FROM retry_clears c WHERE lower(c.ticket) = lower(r.ticket)), 0)
		  AND NOT EXISTS (SELECT 1 FROM runs b WHERE lower(b.ticket) = lower(r.ticket) AND b.status = 'running')
		GROUP BY lower(r.ticket) HAVING count(*) >= ? AND max(r.started_at) >= ? ORDER BY max(r.started_at) DESC, min(r.ticket) LIMIT ?`,
		limit, now-int64(needsHumanKeep/time.Second), needsHumanLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var it NeedsHumanItem
		var errText sql.NullString
		if err := rows.Scan(&it.Ticket, &it.Count, &it.FirstSeen, &it.LastSeen, &errText); err != nil {
			return nil, err
		}
		it.Source = "Retry cap reached"
		it.Ticket = clip(it.Ticket, maxTicketRunes)
		it.Reason = clip(errText.String, maxFieldRunes)
		if it.Reason == "" {
			it.Reason = "(no error recorded)"
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// ---- Activity ------------------------------------------------------------

// SweepRow is one Sweep in the Activity and Health pages.
type SweepRow struct {
	ID, Status     string
	Started        int64
	Finished       int64
	ConfigVersion  int
	StartedBy      string // manual, scheduled or unknown; empty on a schema older than 3
	LeaseExpiresAt int64
}

// LatestSweep returns the newest Sweep of any status, or nil if none exist.
func (s *Store) LatestSweep() (*SweepRow, error) {
	var r SweepRow
	var err error
	if s.hasStartedBy() {
		err = s.db.QueryRow(`SELECT id, status, started_at, COALESCE(finished_at, 0), COALESCE(config_version, 0), started_by, lease_expires_at
			FROM sweeps ORDER BY started_at DESC, rowid DESC LIMIT 1`).Scan(&r.ID, &r.Status, &r.Started, &r.Finished, &r.ConfigVersion, &r.StartedBy, &r.LeaseExpiresAt)
	} else {
		err = s.db.QueryRow(`SELECT id, status, started_at, COALESCE(finished_at, 0), COALESCE(config_version, 0), lease_expires_at
			FROM sweeps ORDER BY started_at DESC, rowid DESC LIMIT 1`).Scan(&r.ID, &r.Status, &r.Started, &r.Finished, &r.ConfigVersion, &r.LeaseExpiresAt)
		r.StartedBy = "unknown"
	}
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if r.StartedBy == "" {
		r.StartedBy = "unknown"
	}
	return &r, nil
}

func (s *Store) hasTable(name string) bool {
	var n int
	err := s.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name).Scan(&n)
	return err == nil && n > 0
}

func (s *Store) hasStartedBy() bool {
	rows, err := s.db.Query(`PRAGMA table_info(sweeps)`)
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notnull, pk int
		var name, ctype string
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			return false
		}
		if name == "started_by" {
			return true
		}
	}
	return false
}

// RunRow is one Run in the Activity page.
type RunRow struct {
	ID, Ticket, Agent, Status, Error string
	Attempt                          int
	Started, Finished                int64
}

// RecentSweeps returns the newest Sweeps, bounded.
func (s *Store) RecentSweeps() ([]SweepRow, error) {
	rows, err := s.db.Query(`SELECT id, status, started_at, COALESCE(finished_at, 0), COALESCE(config_version, 0)
		FROM sweeps ORDER BY started_at DESC, rowid DESC LIMIT ?`, recentSweeps)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SweepRow
	for rows.Next() {
		var r SweepRow
		if err := rows.Scan(&r.ID, &r.Status, &r.Started, &r.Finished, &r.ConfigVersion); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// RecentRuns returns one page of Runs, newest first, and whether another
// page follows. The page number is clamped to 1..maxActivityPage.
func (s *Store) RecentRuns(page int) ([]RunRow, bool, error) {
	page = max(1, min(page, maxActivityPage))
	rows, err := s.db.Query(`SELECT id, ticket, agent, status, attempt, started_at, COALESCE(finished_at, 0), error
		FROM runs ORDER BY started_at DESC, rowid DESC LIMIT ? OFFSET ?`, activityPage+1, (page-1)*activityPage)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var out []RunRow
	for rows.Next() {
		var r RunRow
		if err := rows.Scan(&r.ID, &r.Ticket, &r.Agent, &r.Status, &r.Attempt, &r.Started, &r.Finished, &r.Error); err != nil {
			return nil, false, err
		}
		r.Ticket, r.Agent, r.Error = clip(r.Ticket, maxTicketRunes), clip(r.Agent, 64), clip(r.Error, maxFieldRunes)
		out = append(out, r)
	}
	more := len(out) > activityPage
	if more {
		out = out[:activityPage]
	}
	return out, more, rows.Err()
}

// ---- Costs ---------------------------------------------------------------

// CostRow aggregates usage for one Agent or one UTC day.
type CostRow struct {
	Label                             string
	Runs, Unmeasured                  int
	TokensIn, TokensOut, TokensCached int64
	USD                               float64
}

// Costs is the Costs page.
type Costs struct {
	ByAgent, ByDay []CostRow
	BudgetUSD      float64
	SpentTodayUSD  float64
}

func (s *Store) costRows(label, order string, since int64) ([]CostRow, error) {
	q := `SELECT ` + label + ` AS k, count(*),
	COALESCE(sum(CASE WHEN r.status != 'running' AND COALESCE(u.measured, 0) = 0 THEN 1 ELSE 0 END), 0),
	COALESCE(sum(u.tokens_in), 0),
	COALESCE(sum(u.tokens_out), 0),
	COALESCE(sum(u.tokens_cached), 0),
	COALESCE(sum(u.usd_estimated), 0)
	FROM runs r LEFT JOIN run_usage u ON u.run_id = r.id WHERE r.started_at >= ? GROUP BY k ORDER BY ` + order + ` LIMIT 100`
	rows, err := s.db.Query(q, since)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CostRow
	for rows.Next() {
		var c CostRow
		if err := rows.Scan(&c.Label, &c.Runs, &c.Unmeasured, &c.TokensIn, &c.TokensOut, &c.TokensCached, &c.USD); err != nil {
			return nil, err
		}
		c.Label = clip(c.Label, 64)
		out = append(out, c)
	}
	return out, rows.Err()
}

// Costs reports usage per Agent and per UTC day over the last 14 days. Token
// columns add every finished Run that reported counts. Unmeasured counts
// finished Runs whose platform reported no cost. That cost is unknown, so it
// is left out of the USD columns rather than shown as zero.
func (s *Store) Costs() (Costs, error) {
	now := s.now().Unix()
	dayStart := now - now%86400
	since := dayStart - int64(costDays-1)*86400
	var c Costs
	var err error
	if c.ByAgent, err = s.costRows("r.agent", "k", since); err != nil {
		return c, err
	}
	if c.ByDay, err = s.costRows("date(r.started_at, 'unixepoch')", "k DESC", since); err != nil {
		return c, err
	}
	if err := s.db.QueryRow(`SELECT COALESCE(SUM(u.usd_estimated), 0) FROM run_usage u JOIN runs r ON r.id = u.run_id WHERE r.started_at >= ?`, dayStart).Scan(&c.SpentTodayUSD); err != nil {
		return c, err
	}
	if cfg, err := queryActiveConfig(s.db); err == nil {
		c.BudgetUSD = cfg.Body.BudgetDailyUSD
	} else if !errors.Is(err, errNotFound) {
		return c, err
	}
	return c, nil
}

// ---- Health --------------------------------------------------------------

// CheckRow is one pre-flight check result.
type CheckRow struct{ Name, Status, Repo, Detail string }

// RepoRow is one monitored repo.
type RepoRow struct{ Name, Status, Detail string }

// Health is the Health page.
type Health struct {
	Paused         bool
	PausedBy       string
	PausedAt       int64
	Sweep          *SweepRow // latest Sweep of any status
	LeaseExpiresAt int64
	LastFinished   int64 // started_at of the latest finished Sweep
	RunningRuns    int
	LastRunnerSeen int64
	Checks         []CheckRow
	ChecksSweep    string
	ChecksAt       int64
	Repos          []RepoRow
	SchemaVersion  int
	Now            int64
}

// Health gathers the state the Health page shows.
func (s *Store) Health() (Health, error) {
	h := Health{Now: s.now().Unix()}
	var err error
	if h.SchemaVersion, err = s.SchemaVersion(); err != nil {
		return h, err
	}
	var v string
	err = s.db.QueryRow(`SELECT value, updated_at, updated_by FROM settings WHERE key = 'paused'`).Scan(&v, &h.PausedAt, &h.PausedBy)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return h, err
	}
	h.Paused = v == "1"
	h.PausedBy = clip(h.PausedBy, 64)

	var sw SweepRow
	err = s.db.QueryRow(`SELECT id, status, started_at, COALESCE(finished_at, 0), COALESCE(config_version, 0), lease_expires_at
		FROM sweeps ORDER BY started_at DESC, rowid DESC LIMIT 1`).Scan(&sw.ID, &sw.Status, &sw.Started, &sw.Finished, &sw.ConfigVersion, &h.LeaseExpiresAt)
	if err == nil {
		h.Sweep = &sw
	} else if !errors.Is(err, sql.ErrNoRows) {
		return h, err
	}
	var lf sql.NullInt64
	if err := s.db.QueryRow(`SELECT max(started_at) FROM sweeps WHERE status = 'finished'`).Scan(&lf); err != nil {
		return h, err
	}
	h.LastFinished = lf.Int64
	if err := s.db.QueryRow(`SELECT count(*) FROM runs WHERE status = 'running'`).Scan(&h.RunningRuns); err != nil {
		return h, err
	}
	var seen sql.NullInt64
	if err := s.db.QueryRow(`SELECT max(m) FROM (SELECT max(at) AS m FROM events WHERE actor = 'runner'
		UNION ALL SELECT max(started_at) FROM sweeps UNION ALL SELECT max(heartbeat_at) FROM runs)`).Scan(&seen); err != nil {
		return h, err
	}
	h.LastRunnerSeen = seen.Int64

	// The latest Sweep that recorded pre-flight checks.
	var cs sql.NullString
	if err := s.db.QueryRow(`SELECT sweep_id FROM events WHERE kind = 'preflight' AND sweep_id IS NOT NULL ORDER BY id DESC LIMIT 1`).Scan(&cs); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return h, err
	}
	if cs.Valid {
		h.ChecksSweep = cs.String
		rows, err := s.db.Query(`SELECT at, message, data FROM events WHERE kind = 'preflight' AND sweep_id = ? ORDER BY id LIMIT 200`, cs.String)
		if err != nil {
			return h, err
		}
		for rows.Next() {
			var at int64
			var msg, data string
			if err := rows.Scan(&at, &msg, &data); err != nil {
				_ = rows.Close()
				return h, err
			}
			var d struct{ Name, Status, Repo string }
			_ = json.Unmarshal([]byte(data), &d)
			h.ChecksAt = at
			st := d.Status
			if st != api.CheckOK && st != api.CheckWarn && st != api.CheckFail {
				st = "unknown"
			}
			h.Checks = append(h.Checks, CheckRow{clip(d.Name, 120), st, clip(d.Repo, maxTicketRunes), clip(msg, maxFieldRunes)})
		}
		// Close before the next query: the pool has a single connection.
		if err := rows.Close(); err != nil {
			return h, err
		}
		if err := rows.Err(); err != nil {
			return h, err
		}
	}
	rr, err := s.db.Query(`SELECT full_name, status, detail FROM repos ORDER BY full_name LIMIT 100`)
	if err != nil {
		return h, err
	}
	defer rr.Close()
	for rr.Next() {
		var r RepoRow
		if err := rr.Scan(&r.Name, &r.Status, &r.Detail); err != nil {
			return h, err
		}
		r.Name, r.Detail = clip(r.Name, maxTicketRunes), clip(r.Detail, maxFieldRunes)
		h.Repos = append(h.Repos, r)
	}
	return h, rr.Err()
}

// ---- Config --------------------------------------------------------------

// ConfigVersionRow is one entry of the configuration history.
type ConfigVersionRow struct {
	Version   int
	Author    string
	Note      string
	CreatedAt int64
	Active    bool
}

// ConfigHistory lists the newest versions first.
func (s *Store) ConfigHistory() ([]ConfigVersionRow, error) {
	rows, err := s.db.Query(`SELECT version, author, note, created_at, active FROM config_versions ORDER BY version DESC LIMIT ?`, configHistory)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ConfigVersionRow
	for rows.Next() {
		var c ConfigVersionRow
		if err := rows.Scan(&c.Version, &c.Author, &c.Note, &c.CreatedAt, &c.Active); err != nil {
			return nil, err
		}
		c.Author, c.Note = clip(c.Author, 64), clip(c.Note, maxFieldRunes)
		out = append(out, c)
	}
	return out, rows.Err()
}

// ConfigBodyOf returns one stored version, pretty-printed. It never seeds.
func (s *Store) ConfigBodyOf(version int) (string, error) {
	var body string
	err := s.db.QueryRow(`SELECT body FROM config_versions WHERE version = ?`, version).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errNotFound
	}
	if err != nil {
		return "", err
	}
	var v any
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		return "", err
	}
	pretty, err := json.MarshalIndent(v, "", "  ")
	return string(pretty), err
}
