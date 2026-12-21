package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/config"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
)

// HubError is a non-2xx answer from the Hub.
type HubError struct {
	Status int
	Body   api.ErrorBody
}

func (e *HubError) Error() string {
	s := fmt.Sprintf("hub answered HTTP %d: %s", e.Status, e.Body.Error)
	if e.Body.Reason != "" {
		s += " (" + e.Body.Reason + ")"
	}
	if e.Body.Detail != "" {
		s += ": " + e.Body.Detail
	}
	return s
}

// Is reports whether err is a HubError with the given error code.
func IsHubCode(err error, code string) bool {
	var he *HubError
	return errors.As(err, &he) && he.Body.Error == code
}

// HubClient calls the Runner API. The Runner is always the caller (docs/hub-api.md).
type HubClient struct {
	base   string
	secret secrets.Secret
	hc     *http.Client
}

// NewHubClient connects to the Runner API listener at addr (host:port). The
// address must be loopback: the secret is only ever sent over 127.0.0.1.
func NewHubClient(addr string, secret secrets.Secret, hc *http.Client) (*HubClient, error) {
	if err := config.ValidateRunnerListen(addr); err != nil {
		return nil, err
	}
	if hc == nil {
		hc = &http.Client{Timeout: 20 * time.Second}
	}
	cp := *hc
	cp.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	u := url.URL{Scheme: "http", Host: addr}
	return &HubClient{base: u.String(), secret: secret, hc: &cp}, nil
}

func (c *HubClient) call(ctx context.Context, method, path string, in, out any) error {
	var rd io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.secret.Reveal())
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return errors.New(secrets.Redact(err.Error(), c.secret))
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		he := &HubError{Status: resp.StatusCode}
		_ = json.Unmarshal(raw, &he.Body)
		if he.Body.Error == "" {
			he.Body.Error = strings.TrimSpace(http.StatusText(resp.StatusCode))
		}
		return he
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(raw, out)
}

// Health checks that the Hub is up and the secret is accepted.
func (c *HubClient) Health(ctx context.Context) error {
	return c.call(ctx, "GET", "/health", nil, nil)
}

// Config fetches the active configuration.
func (c *HubClient) Config(ctx context.Context) (api.ConfigResponse, error) {
	var out api.ConfigResponse
	err := c.call(ctx, "GET", "/config", nil, &out)
	return out, err
}

// StartSweep asks for the Sweep lease. startedBy is manual or scheduled.
// A Hub that still requires an empty body answers 400; retry without the
// body so a Sweep can start before that Hub process is restarted.
func (c *HubClient) StartSweep(ctx context.Context, startedBy string) (api.SweepStartResponse, error) {
	var out api.SweepStartResponse
	err := c.call(ctx, "POST", "/sweeps", api.SweepStartRequest{StartedBy: startedBy}, &out)
	if err != nil && oldHubRejectsSweepBody(err) {
		err = c.call(ctx, "POST", "/sweeps", nil, &out)
	}
	return out, err
}

func oldHubRejectsSweepBody(err error) bool {
	var he *HubError
	return errors.As(err, &he) && he.Status == http.StatusBadRequest && strings.Contains(he.Body.Detail, "this call takes no body")
}

// Preflight records check results.
func (c *HubClient) Preflight(ctx context.Context, sweepID string, checks []api.Check) error {
	return c.call(ctx, "POST", "/sweeps/"+sweepID+"/preflight", api.PreflightRequest{Checks: checks}, nil)
}

// SweepHeartbeat renews the Sweep lease.
func (c *HubClient) SweepHeartbeat(ctx context.Context, sweepID string) error {
	return c.call(ctx, "POST", "/sweeps/"+sweepID+"/heartbeat", nil, nil)
}

// FinishSweep releases the lease.
func (c *HubClient) FinishSweep(ctx context.Context, sweepID, status string, summary map[string]any) error {
	return c.call(ctx, "POST", "/sweeps/"+sweepID+"/finish", api.SweepFinishRequest{Status: status, Summary: summary}, nil)
}

// Event records activity.
func (c *HubClient) Event(ctx context.Context, e api.EventRequest) error {
	return c.call(ctx, "POST", "/events", e, nil)
}

// StartRun asks the Hub for a Run lease. The Hub refuses (a coded error) when
// the Agent is disabled, the Ticket is busy, the retry cap or daily budget is
// reached, or the Run limit is hit.
func (c *HubClient) StartRun(ctx context.Context, req api.RunStartRequest) (api.RunStartResponse, error) {
	var out api.RunStartResponse
	err := c.call(ctx, "POST", "/runs", req, &out)
	return out, err
}

// RunHeartbeat renews a Run's lease.
func (c *HubClient) RunHeartbeat(ctx context.Context, runID string) error {
	return c.call(ctx, "POST", "/runs/"+runID+"/heartbeat", nil, nil)
}

// FinishRun records how a Run ended.
func (c *HubClient) FinishRun(ctx context.Context, runID string, req api.RunFinishRequest) error {
	return c.call(ctx, "POST", "/runs/"+runID+"/finish", req, nil)
}
