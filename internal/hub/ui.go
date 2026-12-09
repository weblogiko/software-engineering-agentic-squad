package hub

import (
	"html/template"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const sessionCookie = "__Host-squad_session"

var pageTmpl = template.Must(template.New("page").Funcs(pageFuncs).Parse(`{{define "head"}}<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}} · Agentic Squad</title>
<style>
body{font:16px/1.5 system-ui,sans-serif;margin:0;color:#1b1f23;background:#f6f8fa}
main{max-width:64rem;margin:2rem auto;padding:0 1rem}
.card{overflow-x:auto;background:#fff;border:1px solid #d0d7de;border-radius:8px;padding:1.5rem}
label{display:block;margin:.8rem 0 .2rem;font-weight:600}
input{width:100%;box-sizing:border-box;padding:.5rem;border:1px solid #8c959f;border-radius:6px;font:inherit}
button{margin-top:1rem;padding:.5rem 1rem;border:0;border-radius:6px;background:#1f6feb;color:#fff;font:inherit;cursor:pointer}
.err{color:#b42318;margin:.5rem 0 0}.muted{color:#57606a}
nav{display:flex;justify-content:space-between;align-items:center;margin-bottom:1rem}
nav a{margin-left:1rem}nav a[aria-current]{font-weight:700}nav form{margin:0}
table{border-collapse:collapse;width:100%}th,td{text-align:left;padding:.3rem .5rem;border-bottom:1px solid #d0d7de;vertical-align:top;overflow-wrap:anywhere}
pre{background:#f6f8fa;padding:.75rem;border-radius:6px;overflow-x:auto}.banner{background:#fff8c5;border:1px solid #d4a72c;border-radius:6px;padding:.5rem 1rem}
nav button{margin:0;background:#57606a}
</style></head><body><main>{{end}}
{{define "foot"}}</main></body></html>{{end}}
{{define "login"}}{{template "head" .}}<div class="card" style="max-width:30rem;margin:2rem auto"><h1>Sign in</h1>
<form method="post" action="/login" autocomplete="off">
<label for="u">Username</label><input id="u" name="username" required maxlength="64" autofocus autocapitalize="none">
<label for="p">Password</label><input id="p" name="password" type="password" required maxlength="256">
{{if .Error}}<p class="err" role="alert">{{.Error}}</p>{{end}}
<button type="submit">Sign in</button></form></div>{{template "foot" .}}{{end}}
{{define "nav"}}<nav><span><strong>Agentic Squad</strong>
<a href="/"{{if eq .Active "home"}} aria-current="page"{{end}}>Needs Human</a>
<a href="/activity"{{if eq .Active "activity"}} aria-current="page"{{end}}>Activity</a>
<a href="/costs"{{if eq .Active "costs"}} aria-current="page"{{end}}>Costs</a>
<a href="/status"{{if eq .Active "health"}} aria-current="page"{{end}}>Health</a>
<a href="/config"{{if eq .Active "config"}} aria-current="page"{{end}}>Config</a></span>
<form method="post" action="/logout"><span class="muted">{{.User}} ({{.Role}})</span> <button type="submit">Sign out</button></form></nav>
{{if .Paused}}<p class="banner" role="status">The Hub is paused: no new Sweep or Run will start. Runs already started continue.</p>{{end}}{{end}}
{{define "home"}}{{template "head" .}}{{template "nav" .}}
<div class="card"><h1>Needs Human</h1>
{{if .NeedsHuman}}<table><tr><th>Ticket or PR</th><th>Why</th><th>Reason</th><th>First seen</th><th>Last seen</th><th>Seen</th></tr>
{{range .NeedsHuman}}<tr><td>{{.Ticket}}</td><td>{{.Source}}</td><td>{{.Reason}}</td><td>{{fmtTime .FirstSeen}}</td><td>{{fmtTime .LastSeen}}</td><td>{{.Count}}</td></tr>{{end}}</table>
{{else}}<p class="muted">Nothing needs a human right now.</p>{{end}}</div>
{{template "foot" .}}{{end}}
{{define "activity"}}{{template "head" .}}{{template "nav" .}}
<div class="card"><h1>Activity</h1><h2>Recent Sweeps</h2>
{{if .Sweeps}}<table><tr><th>Started</th><th>Status</th><th>Duration</th><th>Config</th></tr>
{{range .Sweeps}}<tr><td>{{fmtTime .Started}}</td><td>{{.Status}}</td><td>{{dur .Started .Finished}}</td><td>{{if .ConfigVersion}}v{{.ConfigVersion}}{{else}}-{{end}}</td></tr>{{end}}</table>
{{else}}<p class="muted">No Sweeps yet.</p>{{end}}
<h2>Runs</h2>
{{if .Runs}}<table><tr><th>Started</th><th>Agent</th><th>Ticket</th><th>Status</th><th>Attempt</th><th>Duration</th><th>Error</th></tr>
{{range .Runs}}<tr><td>{{fmtTime .Started}}</td><td>{{.Agent}}</td><td>{{.Ticket}}</td><td>{{.Status}}</td><td>{{.Attempt}}</td><td>{{dur .Started .Finished}}</td><td>{{.Error}}</td></tr>{{end}}</table>
{{else}}<p class="muted">No Runs on this page.</p>{{end}}
<p>{{if gt .Page 1}}<a href="/activity?page={{.PrevPage}}">Newer</a>{{end}} {{if .More}}<a href="/activity?page={{.NextPage}}">Older</a>{{end}} <span class="muted">Page {{.Page}}</span></p></div>
{{template "foot" .}}{{end}}
{{define "costsrows"}}{{range .}}<tr><td>{{.Label}}</td><td>{{.Runs}}</td><td>{{.TokensIn}}</td><td>{{.TokensOut}}</td><td>{{.TokensCached}}</td><td>{{.Unmeasured}}</td><td>{{usd .USD}}</td></tr>{{end}}{{end}}
{{define "costs"}}{{template "head" .}}{{template "nav" .}}
<div class="card"><h1>Costs</h1>
<p>Today (UTC): <strong>{{usd .Costs.SpentTodayUSD}}</strong> estimated of
{{if gt .Costs.BudgetUSD 0.0}}a daily budget of <strong>{{usd .Costs.BudgetUSD}}</strong>.{{else}}no daily budget (budget_daily_usd is 0).{{end}}</p>
<p class="muted">Last 14 days. Token columns add every finished Run that reported counts. Unmeasured counts finished Runs whose platform reported no cost. That cost is unknown, not zero, and it is left out of the USD columns. USD figures are the Runner's estimates.</p>
<h2>Per Agent</h2>
{{if .Costs.ByAgent}}<table><tr><th>Agent</th><th>Runs</th><th>Tokens in</th><th>Tokens out</th><th>Tokens cached</th><th>Unmeasured</th><th>Est. USD</th></tr>{{template "costsrows" .Costs.ByAgent}}</table>{{else}}<p class="muted">No Runs in this period.</p>{{end}}
<h2>Per day</h2>
{{if .Costs.ByDay}}<table><tr><th>Day (UTC)</th><th>Runs</th><th>Tokens in</th><th>Tokens out</th><th>Tokens cached</th><th>Unmeasured</th><th>Est. USD</th></tr>{{template "costsrows" .Costs.ByDay}}</table>{{else}}<p class="muted">No Runs in this period.</p>{{end}}</div>
{{template "foot" .}}{{end}}
{{define "health"}}{{template "head" .}}{{template "nav" .}}
<div class="card"><h1>Health</h1>
<table><tr><th>Hub</th><td>up (database schema version {{.Health.SchemaVersion}})</td></tr>
<tr><th>Runner API</th><td>{{if .Health.LastRunnerSeen}}last contact {{age .Health.Now .Health.LastRunnerSeen}} ago ({{fmtTime .Health.LastRunnerSeen}}){{else}}no Runner has connected yet{{end}}</td></tr>
<tr><th>Latest Sweep</th><td>{{with .Health.Sweep}}{{.Status}}, started {{age $.Health.Now .Started}} ago{{else}}none yet{{end}}</td></tr>
<tr><th>Sweep lease</th><td>{{with .Health.Sweep}}{{if eq .Status "running"}}{{if lt $.Health.LeaseExpiresAt $.Health.Now}}EXPIRED at {{fmtTime $.Health.LeaseExpiresAt}} (the Sweep is silent){{else}}alive, expires {{fmtTime $.Health.LeaseExpiresAt}}{{end}}{{else}}no Sweep running{{end}}{{else}}-{{end}}</td></tr>
<tr><th>Last finished Sweep</th><td>{{if .Health.LastFinished}}{{age .Health.Now .Health.LastFinished}} ago ({{fmtTime .Health.LastFinished}}){{else}}none yet{{end}}</td></tr>
<tr><th>Runs in flight</th><td>{{.Health.RunningRuns}}</td></tr>
<tr><th>Pause</th><td>{{if .Health.Paused}}PAUSED by {{.Health.PausedBy}} at {{fmtTime .Health.PausedAt}}{{else}}not paused{{end}}</td></tr></table>
{{if eq .Role "operator"}}<form method="post" action="/pause"><input type="hidden" name="action" value="{{if .Health.Paused}}resume{{else}}pause{{end}}">
<button type="submit">{{if .Health.Paused}}Resume{{else}}Pause{{end}}</button>
<span class="muted">Pause stops new Sweeps and new Runs from starting. Runs in flight are not stopped.</span></form>{{else}}<p class="muted">Only an Operator can pause or resume.</p>{{end}}
<h2>Latest pre-flight checks</h2>
{{if .Health.Checks}}<p class="muted">Recorded {{fmtTime .Health.ChecksAt}}.</p><table><tr><th>Check</th><th>Status</th><th>Repo</th><th>Detail</th></tr>
{{range .Health.Checks}}<tr><td>{{.Name}}</td><td>{{.Status}}</td><td>{{.Repo}}</td><td>{{.Detail}}</td></tr>{{end}}</table>
{{else}}<p class="muted">No pre-flight checks recorded yet.</p>{{end}}
<h2>Monitored repos</h2>
{{if .Health.Repos}}<table><tr><th>Repo</th><th>Status</th><th>Detail</th></tr>
{{range .Health.Repos}}<tr><td>{{.Name}}</td><td>{{.Status}}</td><td>{{.Detail}}</td></tr>{{end}}</table>
{{else}}<p class="muted">No repos recorded yet.</p>{{end}}</div>
{{template "foot" .}}{{end}}
{{define "config"}}{{template "head" .}}{{template "nav" .}}
<div class="card"><h1>Config</h1>
<p class="muted">Read-only. Editing arrives in a later milestone. History is append-only.</p>
{{if .ConfigBody}}<h2>Version {{.ConfigShown}}{{if .ConfigActive}} (active){{end}}</h2><pre>{{.ConfigBody}}</pre>
{{else}}<p class="muted">No configuration exists yet; the first Sweep seeds the inert default.</p>{{end}}
<h2>History</h2>
{{if .ConfigHistory}}<table><tr><th>Version</th><th>Created</th><th>Author</th><th>Note</th><th></th></tr>
{{range .ConfigHistory}}<tr><td><a href="/config?version={{.Version}}">v{{.Version}}</a></td><td>{{fmtTime .CreatedAt}}</td><td>{{.Author}}</td><td>{{.Note}}</td><td>{{if .Active}}active{{end}}</td></tr>{{end}}</table>
{{else}}<p class="muted">No versions yet.</p>{{end}}</div>
{{template "foot" .}}{{end}}`))

type pageData struct {
	Title  string
	Error  string
	User   string
	Role   string
	Active string // nav entry to mark current
	Paused bool

	NeedsHuman []NeedsHumanItem
	Sweeps     []SweepRow
	Runs       []RunRow
	Page       int
	More       bool
	Costs      Costs
	Health     Health

	ConfigBody    string
	ConfigShown   int
	ConfigActive  bool
	ConfigHistory []ConfigVersionRow
}

func (d pageData) PrevPage() int { return d.Page - 1 }
func (d pageData) NextPage() int { return d.Page + 1 }

var pageFuncs = template.FuncMap{
	"fmtTime": fmtTime,
	"usd":     func(v float64) string { return strconv.FormatFloat(v, 'f', 4, 64) + " USD" },
	"age":     func(now, then int64) string { return fmtDur(time.Duration(now-then) * time.Second) },
	"dur": func(start, end int64) string {
		if end <= 0 {
			return "-"
		}
		return fmtDur(time.Duration(end-start) * time.Second)
	},
}

func (s *Server) render(w http.ResponseWriter, status int, name string, d pageData) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	if err := pageTmpl.ExecuteTemplate(w, name, d); err != nil {
		s.Log.Error("render", "page", name, "err", err)
	}
}

// UIHandler serves the browser UI. It has no route to the Runner API.
func (s *Server) UIHandler() http.Handler {
	mux := http.NewServeMux()
	s.registerPages(mux)
	mux.HandleFunc("GET /login", s.handleLoginForm)
	mux.HandleFunc("POST /login", s.sameOrigin(s.handleLogin))
	mux.HandleFunc("POST /logout", s.sameOrigin(s.handleLogout))
	return securityHeaders(mux)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; base-uri 'none'; frame-ancestors 'none'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-store")
		next.ServeHTTP(w, r)
	})
}

// sameOrigin rejects cross-site state-changing requests (CSRF). The session
// cookie is also SameSite=Strict.
//
// Referrer-Policy: no-referrer makes current browsers send the Origin token
// "null" on a same-origin form POST. That token means an opaque origin, and
// it has no host, so it must not be parsed and compared with r.Host. The
// browser's Sec-Fetch-Site still has to say the request is same-origin or
// user-initiated; a cross-site POST is refused either way.
func (s *Server) sameOrigin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		sfs := r.Header.Get("Sec-Fetch-Site")
		if sfs != "" && sfs != "same-origin" && sfs != "none" {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return
		}
		if o := r.Header.Get("Origin"); o == "null" {
			if sfs != "same-origin" && sfs != "none" {
				http.Error(w, "cross-site request refused", http.StatusForbidden)
				return
			}
		} else if o != "" {
			u, err := url.Parse(o)
			if err != nil || u.Host != r.Host {
				http.Error(w, "cross-site request refused", http.StatusForbidden)
				return
			}
		}
		r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
		next(w, r)
	}
}

func (s *Server) currentUser(r *http.Request) (User, bool) {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return User{}, false
	}
	u, err := s.Store.SessionUser(c.Value)
	return u, err == nil
}

func (s *Server) requireUser(next func(http.ResponseWriter, *http.Request, User)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, ok := s.currentUser(r)
		if !ok {
			http.Redirect(w, r, "/login", http.StatusSeeOther)
			return
		}
		next(w, r, u)
	}
}

func (s *Server) handleLoginForm(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.currentUser(r); ok {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	s.render(w, http.StatusOK, "login", pageData{Title: "Sign in"})
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

const genericLoginError = "Invalid username or password."

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.render(w, http.StatusBadRequest, "login", pageData{Title: "Sign in", Error: "Bad request."})
		return
	}
	name := strings.ToLower(strings.TrimSpace(r.PostFormValue("username")))
	if len(name) > 64 {
		name = name[:64]
	}
	password := r.PostFormValue("password")
	ip := clientIP(r)

	if ok, wait := s.Limiter.Allow(ip, name); !ok {
		secs := int(wait.Round(time.Second) / time.Second)
		if secs < 1 {
			secs = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		s.Log.Warn("login rate limited", "ip", ip)
		s.render(w, http.StatusTooManyRequests, "login", pageData{Title: "Sign in", Error: "Too many failed attempts. Try again later."})
		return
	}
	u, err := s.Store.Authenticate(name, password)
	if err != nil {
		s.Limiter.Fail(ip, name)
		if err != ErrInvalidCredentials {
			s.Log.Error("login", "err", err)
		}
		s.Log.Info("login failed", "ip", ip) // never the username or password
		s.render(w, http.StatusUnauthorized, "login", pageData{Title: "Sign in", Error: genericLoginError})
		return
	}
	s.Limiter.Success(name)
	token, expires, err := s.Store.CreateSession(u.ID)
	if err != nil {
		s.Log.Error("create session", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/", Expires: expires,
		HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode,
	})
	s.Log.Info("login ok", "user", u.Username, "ip", ip)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		_ = s.Store.DeleteSession(c.Value)
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}
