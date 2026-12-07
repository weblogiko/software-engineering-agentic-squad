package hub

import (
	"errors"
	"net/http"
	"strconv"
)

// registerPages adds the signed-in pages (ROADMAP decision 36). All are
// read-only except Pause, which is Operator-only.
func (s *Server) registerPages(mux *http.ServeMux) {
	mux.HandleFunc("GET /{$}", s.requireUser(s.handleNeedsHuman))
	mux.HandleFunc("GET /activity", s.requireUser(s.handleActivity))
	mux.HandleFunc("GET /costs", s.requireUser(s.handleCosts))
	mux.HandleFunc("GET /status", s.requireUser(s.handleHealth))
	mux.HandleFunc("GET /config", s.requireUser(s.handleConfig))
	mux.HandleFunc("POST /pause", s.sameOrigin(s.requireUser(s.handlePause)))
}

// base fills what every signed-in page shares.
func (s *Server) base(u User, title, active string) (pageData, error) {
	p, err := s.Store.Paused()
	return pageData{Title: title, Active: active, User: u.Username, Role: string(u.Role), Paused: p}, err
}

func (s *Server) page(w http.ResponseWriter, u User, title, active, tmpl string, fill func(*pageData) error) {
	d, err := s.base(u, title, active)
	if err == nil && fill != nil {
		err = fill(&d)
	}
	if err != nil {
		s.Log.Error("page", "page", tmpl, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.render(w, http.StatusOK, tmpl, d)
}

func (s *Server) handleNeedsHuman(w http.ResponseWriter, _ *http.Request, u User) {
	s.page(w, u, "Needs Human", "home", "home", func(d *pageData) (err error) {
		d.NeedsHuman, err = s.Store.NeedsHuman()
		return
	})
}

func (s *Server) handleActivity(w http.ResponseWriter, r *http.Request, u User) {
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil || page < 1 {
		page = 1
	}
	page = min(page, maxActivityPage)
	s.page(w, u, "Activity", "activity", "activity", func(d *pageData) (err error) {
		d.Page = page
		if d.Sweeps, err = s.Store.RecentSweeps(); err != nil {
			return err
		}
		d.Runs, d.More, err = s.Store.RecentRuns(page)
		return
	})
}

func (s *Server) handleCosts(w http.ResponseWriter, _ *http.Request, u User) {
	s.page(w, u, "Costs", "costs", "costs", func(d *pageData) (err error) {
		d.Costs, err = s.Store.Costs()
		return
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request, u User) {
	s.page(w, u, "Health", "health", "health", func(d *pageData) (err error) {
		d.Health, err = s.Store.Health()
		return
	})
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request, u User) {
	s.page(w, u, "Config", "config", "config", func(d *pageData) error {
		hist, err := s.Store.ConfigHistory()
		if err != nil {
			return err
		}
		d.ConfigHistory = hist
		if len(hist) == 0 {
			return nil
		}
		shown := 0
		for _, h := range hist {
			if h.Active {
				shown = h.Version
			}
		}
		if v, err := strconv.Atoi(r.URL.Query().Get("version")); err == nil {
			for _, h := range hist { // only versions listed in the history
				if h.Version == v {
					shown = v
				}
			}
		}
		if shown == 0 {
			shown = hist[0].Version
		}
		body, err := s.Store.ConfigBodyOf(shown)
		if err != nil && !errors.Is(err, errNotFound) {
			return err
		}
		d.ConfigBody, d.ConfigShown = body, shown
		for _, h := range hist {
			if h.Version == shown {
				d.ConfigActive = h.Active
			}
		}
		return nil
	})
}

// handlePause is Operator-only. The Store records who changed the flag, and
// when, as a pause.changed event (the audit trail).
func (s *Server) handlePause(w http.ResponseWriter, r *http.Request, u User) {
	if u.Role != RoleOperator {
		s.Log.Warn("pause refused: not an Operator", "user", u.Username)
		http.Error(w, "only an Operator can pause or resume", http.StatusForbidden)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	var on bool
	switch r.PostFormValue("action") {
	case "pause":
		on = true
	case "resume":
	default:
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if err := s.Store.SetPaused(on, u.Username); err != nil {
		s.Log.Error("set paused", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.Log.Info("pause changed", "user", u.Username, "paused", on)
	http.Redirect(w, r, "/status", http.StatusSeeOther)
}
