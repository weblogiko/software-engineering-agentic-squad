package hub

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
)

const maxBody = 64 << 10

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, code, reason, detail string) {
	writeJSON(w, status, api.ErrorBody{Error: code, Reason: reason, Detail: detail})
}

// decode reads a strict JSON body (unknown fields are an error, so a Runner
// bug is caught instead of silently ignored).
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		writeErr(w, http.StatusBadRequest, api.ErrBadRequest, "", "invalid JSON body: "+err.Error())
		return false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, api.ErrBadRequest, "", "unexpected data after the JSON body")
		return false
	}
	return true
}

// decodeSweepStart accepts an absent body, {}, or a SweepStartRequest.
func decodeSweepStart(w http.ResponseWriter, r *http.Request, req *api.SweepStartRequest) bool {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		writeErr(w, http.StatusBadRequest, api.ErrBadRequest, "", "unreadable body")
		return false
	}
	if len(b) == 0 || string(b) == "{}" {
		return true
	}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(req); err != nil {
		writeErr(w, http.StatusBadRequest, api.ErrBadRequest, "", "invalid JSON body: "+err.Error())
		return false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		writeErr(w, http.StatusBadRequest, api.ErrBadRequest, "", "unexpected data after the JSON body")
		return false
	}
	return true
}

// emptyBody accepts an absent or empty body.
func emptyBody(w http.ResponseWriter, r *http.Request) bool {
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	if err != nil {
		writeErr(w, http.StatusBadRequest, api.ErrBadRequest, "", "unreadable body")
		return false
	}
	if len(b) != 0 && string(b) != "{}" {
		writeErr(w, http.StatusBadRequest, api.ErrBadRequest, "", "this call takes no body")
		return false
	}
	return true
}

// fail maps a Ledger error to a response.
func (s *Server) fail(w http.ResponseWriter, err error) {
	var ref *Refusal
	switch {
	case errors.As(err, &ref):
		writeErr(w, http.StatusConflict, api.ErrRefused, ref.Reason, ref.Detail)
	case errors.Is(err, ErrSweepActive):
		writeErr(w, http.StatusConflict, api.ErrSweepActive, "", "another Sweep holds the lease")
	case errors.Is(err, ErrPaused):
		writeErr(w, http.StatusConflict, api.ErrPaused, "", "the Hub is paused by an Operator")
	case errors.Is(err, ErrUnknownSweep), errors.Is(err, ErrUnknownRun):
		writeErr(w, http.StatusNotFound, api.ErrNotFound, "", err.Error())
	case errors.Is(err, ErrRunAbandoned):
		writeErr(w, http.StatusConflict, api.ErrRunAbandoned, "", err.Error())
	case errors.Is(err, ErrSweepNotRunning), errors.Is(err, ErrRunConflict), errors.Is(err, ErrRunNotRunning):
		writeErr(w, http.StatusConflict, api.ErrConflict, "", err.Error())
	default:
		s.Log.Error("runner api", "err", err)
		writeErr(w, http.StatusInternalServerError, api.ErrInternal, "", "internal error")
	}
}

func badRequest(w http.ResponseWriter, err error) {
	writeErr(w, http.StatusBadRequest, api.ErrBadRequest, "", err.Error())
}

// registerRunnerRoutes adds the Runner-facing calls of docs/hub-api.md. All
// of them sit behind the Hub-Runner secret.
func (s *Server) registerRunnerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /config", func(w http.ResponseWriter, _ *http.Request) {
		c, err := s.Store.ActiveConfig()
		if err != nil {
			s.fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, c)
	})

	mux.HandleFunc("POST /sweeps", func(w http.ResponseWriter, r *http.Request) {
		var req api.SweepStartRequest
		if !decodeSweepStart(w, r, &req) {
			return
		}
		if err := req.Validate(); err != nil {
			badRequest(w, err)
			return
		}
		resp, err := s.Store.StartSweep(req.StartedBy)
		if err != nil {
			s.fail(w, err)
			return
		}
		s.Log.Info("sweep started", "sweep", resp.ID)
		writeJSON(w, http.StatusCreated, resp)
	})

	mux.HandleFunc("POST /sweeps/{id}/preflight", func(w http.ResponseWriter, r *http.Request) {
		var req api.PreflightRequest
		if !decode(w, r, &req) {
			return
		}
		if err := req.Validate(); err != nil {
			badRequest(w, err)
			return
		}
		if err := s.Store.RecordPreflight(r.PathValue("id"), req.Checks); err != nil {
			s.fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]int{"recorded": len(req.Checks)})
	})

	mux.HandleFunc("POST /sweeps/{id}/heartbeat", func(w http.ResponseWriter, r *http.Request) {
		if !emptyBody(w, r) {
			return
		}
		lease, err := s.Store.SweepHeartbeat(r.PathValue("id"))
		if err != nil {
			s.fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, api.LeaseResponse{LeaseExpiresAt: lease})
	})

	mux.HandleFunc("POST /sweeps/{id}/finish", func(w http.ResponseWriter, r *http.Request) {
		var req api.SweepFinishRequest
		if !decode(w, r, &req) {
			return
		}
		if err := s.Store.FinishSweep(r.PathValue("id"), req.Status, req.Summary); err != nil {
			if errors.Is(err, ErrUnknownSweep) || errors.Is(err, ErrSweepNotRunning) {
				s.fail(w, err)
				return
			}
			badRequest(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	mux.HandleFunc("POST /runs", func(w http.ResponseWriter, r *http.Request) {
		var req api.RunStartRequest
		if !decode(w, r, &req) {
			return
		}
		if err := req.Validate(); err != nil {
			badRequest(w, err)
			return
		}
		resp, err := s.Store.StartRun(req)
		if err != nil {
			s.fail(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, resp)
	})

	mux.HandleFunc("POST /runs/{id}/heartbeat", func(w http.ResponseWriter, r *http.Request) {
		if !emptyBody(w, r) {
			return
		}
		lease, err := s.Store.RunHeartbeat(r.PathValue("id"))
		if err != nil {
			s.fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, api.LeaseResponse{LeaseExpiresAt: lease})
	})

	mux.HandleFunc("POST /runs/{id}/finish", func(w http.ResponseWriter, r *http.Request) {
		var req api.RunFinishRequest
		if !decode(w, r, &req) {
			return
		}
		if err := req.Validate(); err != nil {
			badRequest(w, err)
			return
		}
		if err := s.Store.FinishRun(r.PathValue("id"), req); err != nil {
			s.fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})

	mux.HandleFunc("POST /events", func(w http.ResponseWriter, r *http.Request) {
		var req api.EventRequest
		if !decode(w, r, &req) {
			return
		}
		if err := s.Store.AddEvent("runner", req); err != nil {
			badRequest(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, map[string]bool{"ok": true})
	})

	mux.HandleFunc("GET /runs", func(w http.ResponseWriter, r *http.Request) {
		t := r.URL.Query().Get("ticket")
		if t == "" || len(t) > api.MaxTicketLen {
			badRequest(w, errors.New("the ticket query parameter is required"))
			return
		}
		runs, err := s.Store.RunsForTicket(t, 50)
		if err != nil {
			s.fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, api.RunsResponse{Runs: runs})
	})
}

// leaseSweeper periodically marks Sweeps and Runs whose lease lapsed as
// abandoned, so a crashed Runner is noticed without waiting for the next call.
func (s *Server) leaseSweeper(stop <-chan struct{}) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			if sw, ru, err := s.Store.ExpireLeases(); err != nil {
				s.Log.Error("expire leases", "err", err)
			} else if sw+ru > 0 {
				s.Log.Warn("abandoned leases", "sweeps", sw, "runs", ru)
			}
		}
	}
}
