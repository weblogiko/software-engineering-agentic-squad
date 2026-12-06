// Package api holds the wire types of the Hub's Runner-facing API
// (docs/hub-api.md). The Hub and the Runner both import it, so the two sides
// cannot drift apart.
package api

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Timing agreed between Hub and Runner. A Run lease covers three missed
// heartbeats.
const (
	HeartbeatInterval = 45 * time.Second
	RunLease          = 150 * time.Second
	SweepLease        = 300 * time.Second
)

// Reasons the Hub gives when it refuses to start a Run.
const (
	ReasonAgentDisabled   = "agent-disabled"
	ReasonRepoNotActive   = "repo-not-active"
	ReasonTicketBusy      = "ticket-busy"
	ReasonRetryCap        = "retry-cap"
	ReasonBudgetExhausted = "budget-exhausted"
	ReasonConcurrency     = "concurrency-limit"
	ReasonSweepNotActive  = "sweep-not-active"
)

// Error codes in an ErrorBody.
const (
	ErrSweepActive  = "sweep-active"
	ErrPaused       = "paused"
	ErrRefused      = "refused"
	ErrRunAbandoned = "run-abandoned"
	ErrConflict     = "conflict"
	ErrNotFound     = "not-found"
	ErrBadRequest   = "bad-request"
	ErrUnauthorized = "unauthorized"
	ErrInternal     = "internal"
)

// ErrorBody is every non-2xx response.
type ErrorBody struct {
	Error  string `json:"error"`
	Reason string `json:"reason,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// ConfigBody is the operator-editable configuration the Hub stores and the
// Runner fetches at the start of each Sweep (ADR 0003). It never holds
// secrets or anything the Runner executes on the host.
type ConfigBody struct {
	// Concurrency is the most Runs allowed at once.
	Concurrency int `json:"concurrency"`
	// RetryLimit is how many failed or abandoned Runs in a row a Ticket may
	// have before the Hub refuses another and a human must look.
	RetryLimit int `json:"retry_limit"`
	// BudgetDailyUSD stops new Runs once the estimated spend of the UTC day
	// reaches it. Zero means no limit.
	BudgetDailyUSD float64 `json:"budget_daily_usd"`
	// EnabledAgents lists the Agents allowed to run. Empty means none.
	EnabledAgents []string  `json:"enabled_agents"`
	Repos         []RepoRef `json:"repos"`
}

// RepoRef is a monitored repo as configured.
type RepoRef struct {
	FullName string `json:"full_name"`
	Stack    string `json:"stack"`
}

// DefaultConfig is the first configuration version: safe and inert. Nothing
// runs until an Agent is enabled.
func DefaultConfig() ConfigBody {
	return ConfigBody{Concurrency: 1, RetryLimit: 3, EnabledAgents: []string{}, Repos: []RepoRef{}}
}

var (
	repoNameRE  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}/[A-Za-z0-9._-]{1,100}$`)
	agentNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)
)

// Validate checks a configuration. The Runner calls this on what it fetched
// and keeps its previous config if it fails (docs/hub-api.md).
func (c ConfigBody) Validate() error {
	if c.Concurrency < 1 || c.Concurrency > 64 {
		return fmt.Errorf("concurrency %d out of range 1-64", c.Concurrency)
	}
	if c.RetryLimit < 1 || c.RetryLimit > 20 {
		return fmt.Errorf("retry_limit %d out of range 1-20", c.RetryLimit)
	}
	if c.BudgetDailyUSD < 0 {
		return errors.New("budget_daily_usd must not be negative")
	}
	seen := map[string]bool{}
	for _, a := range c.EnabledAgents {
		if !agentNameRE.MatchString(a) {
			return fmt.Errorf("enabled_agents: bad agent name %q", a)
		}
		seen[a] = true
	}
	repos := map[string]bool{}
	for _, r := range c.Repos {
		if !repoNameRE.MatchString(r.FullName) || strings.Contains(r.FullName, "..") {
			return fmt.Errorf("repos: bad repo name %q", r.FullName)
		}
		if repos[strings.ToLower(r.FullName)] {
			return fmt.Errorf("repos: %q listed twice", r.FullName)
		}
		repos[strings.ToLower(r.FullName)] = true
	}
	return nil
}

// AgentEnabled reports whether the named Agent may run.
func (c ConfigBody) AgentEnabled(name string) bool {
	for _, a := range c.EnabledAgents {
		if a == name {
			return true
		}
	}
	return false
}

// ConfigResponse is GET /config.
type ConfigResponse struct {
	Version   int        `json:"version"`
	Author    string     `json:"author"`
	CreatedAt int64      `json:"created_at"`
	Body      ConfigBody `json:"body"`
}

// SweepStartResponse is POST /sweeps.
type SweepStartResponse struct {
	ID                       string `json:"id"`
	LeaseExpiresAt           int64  `json:"lease_expires_at"`
	ConfigVersion            int    `json:"config_version"`
	HeartbeatIntervalSeconds int    `json:"heartbeat_interval_seconds"`
}

// LeaseResponse is returned by heartbeats.
type LeaseResponse struct {
	LeaseExpiresAt int64 `json:"lease_expires_at"`
}

// SweepFinishRequest is POST /sweeps/{id}/finish.
type SweepFinishRequest struct {
	Status  string         `json:"status"` // finished or failed
	Summary map[string]any `json:"summary,omitempty"`
}

// Check statuses.
const (
	CheckOK   = "ok"
	CheckWarn = "warn"
	CheckFail = "fail"
)

// Check is one pre-flight result.
type Check struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail,omitempty"`
	// Repo, when set, ties the check to a monitored repo: ok makes it
	// active, fail blocks it (ADR 0002).
	Repo string `json:"repo,omitempty"`
}

// PreflightRequest is POST /sweeps/{id}/preflight.
type PreflightRequest struct {
	Checks []Check `json:"checks"`
}

// RunStartRequest is POST /runs.
type RunStartRequest struct {
	SweepID  string `json:"sweep_id"`
	Ticket   string `json:"ticket"`
	Repo     string `json:"repo,omitempty"`
	Agent    string `json:"agent"`
	Platform string `json:"platform"`
	Model    string `json:"model,omitempty"`
}

// RunStartResponse is the granted lease.
type RunStartResponse struct {
	ID                       string `json:"id"`
	Attempt                  int    `json:"attempt"`
	LeaseExpiresAt           int64  `json:"lease_expires_at"`
	HeartbeatIntervalSeconds int    `json:"heartbeat_interval_seconds"`
}

// Run statuses.
const (
	RunRunning   = "running"
	RunSucceeded = "succeeded"
	RunFailed    = "failed"
	RunAbandoned = "abandoned"
	RunCancelled = "cancelled"
)

// RunFinishRequest is POST /runs/{id}/finish.
type RunFinishRequest struct {
	Status       string  `json:"status"` // succeeded, failed or cancelled
	ExitCode     *int    `json:"exit_code,omitempty"`
	TokensIn     int64   `json:"tokens_in"`
	TokensOut    int64   `json:"tokens_out"`
	TokensCached int64   `json:"tokens_cached"`
	USDEstimated float64 `json:"usd_estimated"`
	// Measured is false when the platform reported no usage (the
	// "unmeasured" bucket).
	Measured     bool   `json:"measured"`
	PriceVersion int    `json:"price_version,omitempty"`
	LogPath      string `json:"log_path,omitempty"`
	Error        string `json:"error,omitempty"`
}

// EventRequest is POST /events.
type EventRequest struct {
	Kind    string         `json:"kind"`
	SweepID string         `json:"sweep_id,omitempty"`
	RunID   string         `json:"run_id,omitempty"`
	Ticket  string         `json:"ticket,omitempty"`
	Message string         `json:"message,omitempty"`
	Data    map[string]any `json:"data,omitempty"`
}

// RunInfo is one entry of GET /runs?ticket=...
type RunInfo struct {
	ID         string `json:"id"`
	Ticket     string `json:"ticket"`
	Repo       string `json:"repo"`
	Agent      string `json:"agent"`
	Platform   string `json:"platform"`
	Model      string `json:"model"`
	Status     string `json:"status"`
	Attempt    int    `json:"attempt"`
	StartedAt  int64  `json:"started_at"`
	FinishedAt *int64 `json:"finished_at,omitempty"`
	ExitCode   *int   `json:"exit_code,omitempty"`
	Error      string `json:"error,omitempty"`
}

// RunsResponse is GET /runs.
type RunsResponse struct {
	Runs []RunInfo `json:"runs"`
}

var eventKindRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// Limits on free-form text sent to the Hub.
const (
	MaxMessageLen = 2000
	MaxTicketLen  = 200
)

// Validate checks an event request.
func (e EventRequest) Validate() error {
	if !eventKindRE.MatchString(e.Kind) {
		return fmt.Errorf("event kind %q must be lowercase letters, digits, '.', '_' or '-' (max 64)", e.Kind)
	}
	if len(e.Message) > MaxMessageLen {
		return fmt.Errorf("message longer than %d bytes", MaxMessageLen)
	}
	if len(e.Ticket) > MaxTicketLen {
		return fmt.Errorf("ticket longer than %d bytes", MaxTicketLen)
	}
	return nil
}

// Validate checks a run start request.
func (r RunStartRequest) Validate() error {
	switch {
	case r.SweepID == "":
		return errors.New("sweep_id is required")
	case r.Ticket == "" || len(r.Ticket) > MaxTicketLen:
		return errors.New("ticket is required (max 200 bytes)")
	case !agentNameRE.MatchString(r.Agent):
		return fmt.Errorf("bad agent name %q", r.Agent)
	case r.Platform == "" || len(r.Platform) > 32:
		return errors.New("platform is required")
	case r.Repo != "" && !repoNameRE.MatchString(r.Repo):
		return fmt.Errorf("bad repo name %q", r.Repo)
	}
	return nil
}

// Validate checks a finish request.
func (r RunFinishRequest) Validate() error {
	switch r.Status {
	case RunSucceeded, RunFailed, RunCancelled:
	default:
		return fmt.Errorf("status must be %s, %s or %s", RunSucceeded, RunFailed, RunCancelled)
	}
	if r.TokensIn < 0 || r.TokensOut < 0 || r.TokensCached < 0 || r.USDEstimated < 0 {
		return errors.New("usage figures must not be negative")
	}
	if len(r.Error) > MaxMessageLen || len(r.LogPath) > 500 {
		return errors.New("error or log_path too long")
	}
	return nil
}

// Validate checks a check list.
func (p PreflightRequest) Validate() error {
	if len(p.Checks) == 0 || len(p.Checks) > 200 {
		return errors.New("checks must hold 1 to 200 entries")
	}
	for _, c := range p.Checks {
		if c.Name == "" || len(c.Name) > 100 || len(c.Detail) > MaxMessageLen {
			return fmt.Errorf("bad check %q", c.Name)
		}
		switch c.Status {
		case CheckOK, CheckWarn, CheckFail:
		default:
			return fmt.Errorf("check %q: status must be ok, warn or fail", c.Name)
		}
		if c.Repo != "" && !repoNameRE.MatchString(c.Repo) {
			return fmt.Errorf("check %q: bad repo name", c.Name)
		}
	}
	return nil
}
