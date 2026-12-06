package hub

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/api"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
)

// Server holds the Hub's state and serves its two listeners (decision 32):
// the UI on the LAN (TLS, login) and the Runner API on 127.0.0.1 only.
type Server struct {
	Store        *Store
	Log          *slog.Logger
	Limiter      *LoginLimiter
	RunnerSecret secrets.Secret
}

// NewServer builds a Server.
func NewServer(store *Store, log *slog.Logger, runnerSecret secrets.Secret) *Server {
	if log == nil {
		log = slog.Default()
	}
	return &Server{Store: store, Log: log, Limiter: NewLoginLimiter(nil), RunnerSecret: runnerSecret}
}

// RunnerHandler serves the Runner API. Every route requires the
// Hub-Runner secret as a bearer token.
func (s *Server) RunnerHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
	s.registerRunnerRoutes(mux)
	return s.runnerAuth(mux)
}

func (s *Server) runnerAuth(next http.Handler) http.Handler {
	want := sha256.Sum256([]byte(s.RunnerSecret.Reveal()))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := r.Header.Get("Authorization")
		tok, ok := strings.CutPrefix(h, "Bearer ")
		got := sha256.Sum256([]byte(tok))
		if !ok || s.RunnerSecret.Empty() || subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
			w.Header().Set("WWW-Authenticate", `Bearer realm="squad-runner"`)
			writeErr(w, http.StatusUnauthorized, api.ErrUnauthorized, "", "")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Serve runs both listeners until ctx is cancelled or one fails. uiTLS is
// applied to the UI listener only.
func (s *Server) Serve(ctx context.Context, uiLn net.Listener, uiTLS *tls.Config, runnerLn net.Listener) error {
	mk := func(h http.Handler) *http.Server {
		return &http.Server{
			Handler: h, ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
			WriteTimeout: 60 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 16 << 10,
			ErrorLog: slog.NewLogLogger(s.Log.Handler(), slog.LevelWarn),
		}
	}
	ui, runner := mk(s.UIHandler()), mk(s.RunnerHandler())
	stop := make(chan struct{})
	defer close(stop)
	go s.leaseSweeper(stop)
	errc := make(chan error, 2)
	go func() { errc <- ui.Serve(tls.NewListener(uiLn, uiTLS)) }()
	go func() { errc <- runner.Serve(runnerLn) }()

	var first error
	select {
	case <-ctx.Done():
	case first = <-errc:
	}
	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = ui.Shutdown(sctx)
	_ = runner.Shutdown(sctx)
	if first != nil && !errors.Is(first, http.ErrServerClosed) {
		return first
	}
	return nil
}
