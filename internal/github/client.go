// Package github is the Runner's GitHub client: token scopes, Projects v2
// (the Board), repository access and branch protection. Only the Runner holds
// the token (ADR 0002, decision 39); nothing here ever prints it.
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
)

// DefaultBase is the public GitHub API.
const DefaultBase = "https://api.github.com"

// Errors callers can test for.
var (
	ErrNotFound          = errors.New("github: not found")
	ErrUnauthorized      = errors.New("github: the token was rejected (expired, revoked or wrong)")
	ErrInsufficientScope = errors.New("github: the token lacks a required scope")
)

// APIError is any other unexpected response. Its message never contains the
// token.
type APIError struct {
	Status  int
	Message string
}

func (e *APIError) Error() string { return fmt.Sprintf("github: HTTP %d: %s", e.Status, e.Message) }

// Client talks to GitHub with one token.
type Client struct {
	base  string
	token secrets.Secret
	hc    *http.Client
}

// New returns a client. base may be empty for the public API; hc may be nil.
func New(token secrets.Secret, base string, hc *http.Client) *Client {
	if base == "" {
		base = DefaultBase
	}
	if hc == nil {
		hc = &http.Client{Timeout: 30 * time.Second}
	}
	// Never follow a redirect: it could carry the Authorization header to
	// another host.
	cp := *hc
	cp.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{base: strings.TrimRight(base, "/"), token: token, hc: &cp}
}

func (c *Client) do(ctx context.Context, method, path string, body any) (*http.Response, []byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return nil, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token.Reveal())
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	req.Header.Set("User-Agent", "squad-runner")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, nil, c.scrub(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, nil, c.scrub(err)
	}
	return resp, raw, nil
}

// scrub removes the token from an error, defensively.
func (c *Client) scrub(err error) error {
	return errors.New(secrets.Redact(err.Error(), c.token))
}

func (c *Client) apiError(resp *http.Response, raw []byte) error {
	var m struct {
		Message string `json:"message"`
	}
	_ = json.Unmarshal(raw, &m)
	msg := m.Message
	if msg == "" {
		msg = http.StatusText(resp.StatusCode)
	}
	if len(msg) > 300 {
		msg = msg[:300]
	}
	switch resp.StatusCode {
	case http.StatusUnauthorized:
		return ErrUnauthorized
	case http.StatusNotFound:
		return fmt.Errorf("%w: %s", ErrNotFound, secrets.Redact(msg, c.token))
	}
	return &APIError{Status: resp.StatusCode, Message: secrets.Redact(msg, c.token)}
}

// Viewer is the authenticated user and the token's scopes.
type Viewer struct {
	Login string
	// Scopes are the OAuth scopes of a classic token. A fine-grained token
	// reports none, so HasScopeHeader is false.
	Scopes         []string
	HasScopeHeader bool
}

// HasScope reports whether the token has the scope.
func (v Viewer) HasScope(s string) bool {
	for _, x := range v.Scopes {
		if x == s {
			return true
		}
	}
	return false
}

// Viewer calls GET /user.
func (c *Client) Viewer(ctx context.Context) (Viewer, error) {
	resp, raw, err := c.do(ctx, "GET", "/user", nil)
	if err != nil {
		return Viewer{}, err
	}
	if resp.StatusCode != http.StatusOK {
		return Viewer{}, c.apiError(resp, raw)
	}
	var u struct {
		Login string `json:"login"`
	}
	if err := json.Unmarshal(raw, &u); err != nil {
		return Viewer{}, fmt.Errorf("github: bad /user response: %w", err)
	}
	v := Viewer{Login: u.Login}
	if h, ok := resp.Header["X-Oauth-Scopes"]; ok {
		v.HasScopeHeader = true
		for _, part := range strings.Split(strings.Join(h, ","), ",") {
			if s := strings.TrimSpace(part); s != "" {
				v.Scopes = append(v.Scopes, s)
			}
		}
	}
	return v, nil
}

// graphql runs a query and decodes data into out.
func (c *Client) graphql(ctx context.Context, query string, vars map[string]any, out any) error {
	resp, raw, err := c.do(ctx, "POST", "/graphql", map[string]any{"query": query, "variables": vars})
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return c.apiError(resp, raw)
	}
	var env struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("github: bad GraphQL response: %w", err)
	}
	if len(env.Errors) > 0 {
		for _, e := range env.Errors {
			switch e.Type {
			case "INSUFFICIENT_SCOPES":
				return fmt.Errorf("%w: %s", ErrInsufficientScope, secrets.Redact(trim(e.Message, 200), c.token))
			case "NOT_FOUND":
				return fmt.Errorf("%w: %s", ErrNotFound, secrets.Redact(trim(e.Message, 200), c.token))
			}
		}
		return &APIError{Status: 200, Message: secrets.Redact(trim(env.Errors[0].Message, 300), c.token)}
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(env.Data, out)
}

func trim(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
