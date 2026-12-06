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

var pageTmpl = template.Must(template.New("page").Parse(`{{define "head"}}<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}} · Agentic Squad</title>
<style>
body{font:16px/1.5 system-ui,sans-serif;margin:0;color:#1b1f23;background:#f6f8fa}
main{max-width:34rem;margin:4rem auto;padding:0 1rem}
.card{background:#fff;border:1px solid #d0d7de;border-radius:8px;padding:1.5rem}
label{display:block;margin:.8rem 0 .2rem;font-weight:600}
input{width:100%;box-sizing:border-box;padding:.5rem;border:1px solid #8c959f;border-radius:6px;font:inherit}
button{margin-top:1rem;padding:.5rem 1rem;border:0;border-radius:6px;background:#1f6feb;color:#fff;font:inherit;cursor:pointer}
.err{color:#b42318;margin:.5rem 0 0}.muted{color:#57606a}
nav{display:flex;justify-content:space-between;align-items:center;margin-bottom:1rem}
nav form{margin:0}nav button{margin:0;background:#57606a}
</style></head><body><main>{{end}}
{{define "foot"}}</main></body></html>{{end}}
{{define "login"}}{{template "head" .}}<div class="card"><h1>Sign in</h1>
<form method="post" action="/login" autocomplete="off">
<label for="u">Username</label><input id="u" name="username" required maxlength="64" autofocus autocapitalize="none">
<label for="p">Password</label><input id="p" name="password" type="password" required maxlength="256">
{{if .Error}}<p class="err" role="alert">{{.Error}}</p>{{end}}
<button type="submit">Sign in</button></form></div>{{template "foot" .}}{{end}}
{{define "home"}}{{template "head" .}}<nav><strong>Agentic Squad</strong>
<form method="post" action="/logout"><span class="muted">{{.User}} ({{.Role}})</span> <button type="submit">Sign out</button></form></nav>
<div class="card"><h1>Needs Human</h1>
<p class="muted">Nothing to show yet. The Hub is running and you are signed in; Tickets will appear here once Sweeps record them.</p></div>
{{template "foot" .}}{{end}}`))

type pageData struct {
	Title string
	Error string
	User  string
	Role  string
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
	mux.HandleFunc("GET /{$}", s.requireUser(s.handleHome))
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
func (s *Server) sameOrigin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if sfs := r.Header.Get("Sec-Fetch-Site"); sfs != "" && sfs != "same-origin" && sfs != "none" {
			http.Error(w, "cross-site request refused", http.StatusForbidden)
			return
		}
		if o := r.Header.Get("Origin"); o != "" {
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

func (s *Server) handleHome(w http.ResponseWriter, _ *http.Request, u User) {
	s.render(w, http.StatusOK, "home", pageData{Title: "Needs Human", User: u.Username, Role: string(u.Role)})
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
