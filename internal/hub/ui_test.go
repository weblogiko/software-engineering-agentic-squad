package hub

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
)

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func newServer(t *testing.T) (*Server, *Store) {
	t.Helper()
	s := newStore(t)
	if _, err := s.AddUser("alice", RoleOperator, goodPW); err != nil {
		t.Fatal(err)
	}
	return NewServer(s, quietLog(), secrets.New("runner-secret-for-tests")), s
}

func post(h http.Handler, path string, form url.Values, hdr map[string]string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", path, strings.NewReader(form.Encode()))
	req.Host = "hub.test"
	req.RemoteAddr = "192.168.1.9:5555"
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func get(h http.Handler, path string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", path, nil)
	req.RemoteAddr = "192.168.1.9:5555"
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func login(t *testing.T, h http.Handler, user, pw string) *httptest.ResponseRecorder {
	return post(h, "/login", url.Values{"username": {user}, "password": {pw}}, nil)
}

func sessionCookieOf(rec *httptest.ResponseRecorder) *http.Cookie {
	for _, c := range rec.Result().Cookies() {
		if c.Name == sessionCookie {
			return c
		}
	}
	return nil
}

func TestHomeRequiresLogin(t *testing.T) {
	srv, _ := newServer(t)
	h := srv.UIHandler()
	rec := get(h, "/")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/login" {
		t.Fatalf("anonymous home: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	if strings.Contains(rec.Body.String(), "Needs Human") {
		t.Fatal("anonymous request saw the page")
	}
	if rec := get(h, "/", &http.Cookie{Name: sessionCookie, Value: "forged"}); rec.Code != http.StatusSeeOther {
		t.Fatalf("forged cookie: %d", rec.Code)
	}
}

func TestLoginSuccessSetsHardenedCookieAndShowsHome(t *testing.T) {
	srv, _ := newServer(t)
	h := srv.UIHandler()
	rec := login(t, h, "Alice", goodPW)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" {
		t.Fatalf("login: %d %q", rec.Code, rec.Header().Get("Location"))
	}
	c := sessionCookieOf(rec)
	if c == nil {
		t.Fatal("no session cookie")
	}
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.Path != "/" || c.Domain != "" {
		t.Fatalf("cookie not hardened: %+v", c)
	}
	home := get(h, "/", c)
	if home.Code != http.StatusOK || !strings.Contains(home.Body.String(), "Needs Human") || !strings.Contains(home.Body.String(), "alice") {
		t.Fatalf("home: %d %s", home.Code, home.Body.String())
	}
	// Logged-in users skip the login form.
	if rec := get(h, "/login", c); rec.Code != http.StatusSeeOther {
		t.Fatalf("login page when signed in: %d", rec.Code)
	}
}

func TestLoginFailureIsGenericAndSetsNoCookie(t *testing.T) {
	srv, _ := newServer(t)
	h := srv.UIHandler()
	a := login(t, h, "alice", "wrong password!!")
	b := login(t, h, "nobody", goodPW)
	for _, rec := range []*httptest.ResponseRecorder{a, b} {
		if rec.Code != http.StatusUnauthorized || sessionCookieOf(rec) != nil {
			t.Fatalf("want 401 and no cookie, got %d", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), genericLoginError) {
			t.Fatal("missing generic error")
		}
	}
	// Known and unknown users must be indistinguishable in the response.
	if strings.ReplaceAll(a.Body.String(), "alice", "") != strings.ReplaceAll(b.Body.String(), "nobody", "") {
		t.Fatal("responses differ between a known and an unknown user")
	}
}

func TestLoginIsRateLimited(t *testing.T) {
	srv, _ := newServer(t)
	h := srv.UIHandler()
	for i := 0; i < 5; i++ {
		if rec := login(t, h, "alice", "wrong password!!"); rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: %d", i, rec.Code)
		}
	}
	rec := login(t, h, "alice", goodPW) // even the right password is refused while locked
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" || sessionCookieOf(rec) != nil {
		t.Fatalf("want 429 with Retry-After, got %d %q", rec.Code, rec.Header().Get("Retry-After"))
	}
}

func TestCrossSitePostsAreRefused(t *testing.T) {
	srv, _ := newServer(t)
	h := srv.UIHandler()
	form := url.Values{"username": {"alice"}, "password": {goodPW}}
	for name, hdr := range map[string]map[string]string{
		"cross-site fetch metadata": {"Sec-Fetch-Site": "cross-site"},
		"same-site fetch metadata":  {"Sec-Fetch-Site": "same-site"},
		"foreign origin":            {"Origin": "https://evil.example"},
		"opaque origin, no site":    {"Origin": "null"},
		"opaque origin, cross-site": {"Origin": "null", "Sec-Fetch-Site": "cross-site"},
	} {
		if rec := post(h, "/login", form, hdr); rec.Code != http.StatusForbidden || sessionCookieOf(rec) != nil {
			t.Errorf("%s: got %d", name, rec.Code)
		}
	}
	for name, hdr := range map[string]map[string]string{
		"same-origin":                   {"Origin": "https://hub.test", "Sec-Fetch-Site": "same-origin"},
		"opaque origin, same-origin":    {"Origin": "null", "Sec-Fetch-Site": "same-origin"},
		"opaque origin, user-initiated": {"Origin": "null", "Sec-Fetch-Site": "none"},
	} {
		rec := post(h, "/login", form, hdr)
		c := sessionCookieOf(rec)
		if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/" || c == nil {
			t.Errorf("%s: got %d location %q cookie %v body %s", name, rec.Code, rec.Header().Get("Location"), c != nil, rec.Body.String())
			continue
		}
		home := get(h, "/", c)
		if home.Code != http.StatusOK || !strings.Contains(home.Body.String(), "Needs Human") || !strings.Contains(home.Body.String(), "alice") {
			t.Errorf("%s: session cookie did not open the home page: %d %s", name, home.Code, home.Body.String())
		}
	}
	if rec := post(h, "/logout", nil, map[string]string{"Origin": "https://evil.example"}); rec.Code != http.StatusForbidden {
		t.Errorf("cross-site logout: %d", rec.Code)
	}
}

func TestLogoutEndsTheSession(t *testing.T) {
	srv, _ := newServer(t)
	h := srv.UIHandler()
	c := sessionCookieOf(login(t, h, "alice", goodPW))
	rec := post(h, "/logout", nil, nil, c)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("logout: %d", rec.Code)
	}
	if rec := get(h, "/", c); rec.Code != http.StatusSeeOther {
		t.Fatal("old cookie still works after logout")
	}
}

func TestSecurityHeadersOnEveryResponse(t *testing.T) {
	srv, _ := newServer(t)
	h := srv.UIHandler()
	for _, rec := range []*httptest.ResponseRecorder{get(h, "/login"), get(h, "/"), get(h, "/nope")} {
		hd := rec.Header()
		if !strings.Contains(hd.Get("Content-Security-Policy"), "default-src 'none'") ||
			hd.Get("X-Content-Type-Options") != "nosniff" || hd.Get("X-Frame-Options") != "DENY" ||
			hd.Get("Cache-Control") != "no-store" || hd.Get("Referrer-Policy") != "no-referrer" {
			t.Fatalf("missing headers: %v", hd)
		}
	}
}

func TestUntrustedTextIsEscaped(t *testing.T) {
	// Decision 36: Ticket, PR and log text is always escaped plain text. The
	// login page echoes nothing from the request, and a stored username is
	// escaped in the page chrome.
	srv, s := newServer(t)
	h := srv.UIHandler()
	rec := login(t, h, `<script>alert(1)</script>`, "whatever password")
	if strings.Contains(rec.Body.String(), "<script>alert") {
		t.Fatal("request text reflected unescaped")
	}
	u, _ := s.ListUsers()
	if len(u) == 0 {
		t.Fatal("setup")
	}
	var b strings.Builder
	if err := pageTmpl.ExecuteTemplate(&b, "home", pageData{Title: "t", User: `<img src=x onerror=alert(1)>`, Role: `"><b>`}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(b.String(), "<img src=x") || strings.Contains(b.String(), `"><b>`) {
		t.Fatalf("template does not escape: %s", b.String())
	}
}

func TestRunnerAPIRequiresBearerSecret(t *testing.T) {
	srv, _ := newServer(t)
	h := srv.RunnerHandler()
	do := func(auth string) int {
		req := httptest.NewRequest("GET", "/health", nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	if c := do(""); c != 401 {
		t.Errorf("no auth: %d", c)
	}
	for _, bad := range []string{"Bearer wrong", "Bearer ", "Basic cnVubmVyLXNlY3JldC1mb3ItdGVzdHM=", "runner-secret-for-tests"} {
		if c := do(bad); c != 401 {
			t.Errorf("%q: %d", bad, c)
		}
	}
	if c := do("Bearer runner-secret-for-tests"); c != 200 {
		t.Errorf("good secret: %d", c)
	}
	// An empty configured secret must never authenticate anything.
	empty := NewServer(srv.Store, quietLog(), secrets.Secret{})
	req := httptest.NewRequest("GET", "/health", nil)
	req.Header.Set("Authorization", "Bearer ")
	rec := httptest.NewRecorder()
	empty.RunnerHandler().ServeHTTP(rec, req)
	if rec.Code != 401 {
		t.Errorf("empty secret accepted: %d", rec.Code)
	}
}

func TestListenersAreSeparateSurfaces(t *testing.T) {
	srv, _ := newServer(t)
	ui, runner := srv.UIHandler(), srv.RunnerHandler()
	if rec := get(ui, "/health"); rec.Code != 404 {
		t.Errorf("UI listener must not serve the Runner API: %d", rec.Code)
	}
	req := httptest.NewRequest("GET", "/login", nil)
	req.Header.Set("Authorization", "Bearer runner-secret-for-tests")
	rec := httptest.NewRecorder()
	runner.ServeHTTP(rec, req)
	if rec.Code != 404 {
		t.Errorf("Runner listener must not serve the UI: %d", rec.Code)
	}
}

// TestEndToEndTwoListeners starts both real listeners (UI over TLS) and
// checks login through an HTTPS client that trusts only the generated cert.
func TestEndToEndTwoListeners(t *testing.T) {
	srv, _ := newServer(t)
	certPath, keyPath := certPaths(t)
	if _, _, err := EnsureSelfSignedCert(certPath, keyPath, net.ParseIP("127.0.0.1"), "", time.Now()); err != nil {
		t.Fatal(err)
	}
	tlsCfg, err := LoadServerTLS(certPath, keyPath)
	if err != nil {
		t.Fatal(err)
	}
	uiLn, _ := net.Listen("tcp", "127.0.0.1:0")
	runnerLn, _ := net.Listen("tcp", "127.0.0.1:0")
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx, uiLn, tlsCfg, runnerLn) }()

	pem, _ := os.ReadFile(certPath)
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(pem)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{
		Jar:           jar,
		Timeout:       10 * time.Second,
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	base := "https://" + uiLn.Addr().String()

	resp, err := client.PostForm(base+"/login", url.Values{"username": {"alice"}, "password": {goodPW}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("login over TLS: %d", resp.StatusCode)
	}
	resp, err = client.Get(base + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !strings.Contains(string(body), "Needs Human") {
		t.Fatalf("home: %d", resp.StatusCode)
	}
	// The UI listener is TLS only: plain HTTP must not work.
	if r, err := (&http.Client{Timeout: 3 * time.Second}).Get("http://" + uiLn.Addr().String() + "/"); err == nil && r.StatusCode < 400 {
		t.Fatal("plain HTTP answered on the UI listener")
	}
	// The Runner API listener answers with the secret, on loopback.
	req, _ := http.NewRequest("GET", "http://"+runnerLn.Addr().String()+"/health", nil)
	req.Header.Set("Authorization", "Bearer runner-secret-for-tests")
	r, err := http.DefaultClient.Do(req)
	if err != nil || r.StatusCode != 200 {
		t.Fatalf("runner health: %v %v", r, err)
	}
	r.Body.Close()
	if !net.ParseIP(strings.Split(runnerLn.Addr().String(), ":")[0]).IsLoopback() {
		t.Fatal("runner listener not on loopback")
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve returned %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("Serve did not stop")
	}
}

func TestEnsureRunnerSecretCreatesOnceAndKeepsIt(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "secrets")
	if err := secrets.EnsureDir(dir); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "hub-runner-secret")
	a, err := EnsureRunnerSecret(p)
	if err != nil || a.Empty() {
		t.Fatal(err)
	}
	b, _ := EnsureRunnerSecret(p)
	if a.Reveal() != b.Reveal() {
		t.Fatal("secret must be stable across calls")
	}
	fi, _ := os.Stat(p)
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode().Perm())
	}
}
