package hub

import (
	"encoding/json"
	"net/http"
)

type apiError struct {
	Error  string `json:"error"`
	Reason string `json:"reason,omitempty"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// registerRunnerRoutes adds the Runner-facing calls of docs/hub-api.md.
func (s *Server) registerRunnerRoutes(mux *http.ServeMux) {}
