package hub

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"time"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/config"
	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
)

// Run starts the Hub from the on-disk layout and blocks until ctx ends.
// Startup notes are written to out; they never include secrets.
func Run(ctx context.Context, paths config.Paths, cfg config.Config, log *slog.Logger, out func(format string, a ...any)) error {
	if err := paths.CheckSeparation(); err != nil {
		return err
	}
	for _, d := range []string{paths.Root, paths.SecretsDir, paths.DataDir} {
		if err := secrets.EnsureDir(d); err != nil {
			return err
		}
	}
	runnerSecret, err := EnsureRunnerSecret(paths.HubRunnerSecretFile)
	if err != nil {
		return err
	}
	ifaceAddrs, _ := net.InterfaceAddrs()
	uiAddr, err := config.ResolveUIListen(cfg.Hub.UIListen, ifaceAddrs)
	if err != nil {
		return err
	}
	uiHost, _, _ := net.SplitHostPort(uiAddr)
	host, _ := os.Hostname()
	fp, created, err := EnsureSelfSignedCert(paths.TLSCert, paths.TLSKey, net.ParseIP(uiHost), host, time.Now())
	if err != nil {
		return fmt.Errorf("tls certificate: %w", err)
	}
	tlsCfg, err := LoadServerTLS(paths.TLSCert, paths.TLSKey)
	if err != nil {
		return err
	}
	store, err := Open(paths.HubDB)
	if err != nil {
		return err
	}
	defer store.Close()

	var lc net.ListenConfig
	uiLn, err := lc.Listen(ctx, "tcp", uiAddr)
	if err != nil {
		return fmt.Errorf("listen UI on %s: %w", uiAddr, err)
	}
	defer uiLn.Close()
	runnerLn, err := lc.Listen(ctx, "tcp", cfg.Hub.RunnerListen)
	if err != nil {
		return fmt.Errorf("listen Runner API on %s: %w", cfg.Hub.RunnerListen, err)
	}
	defer runnerLn.Close()

	if created {
		out("created a new self-signed certificate")
	}
	out("UI:         https://%s  (self-signed; certificate SHA-256 %s)", uiLn.Addr(), fp)
	out("Runner API: http://%s  (loopback only)", runnerLn.Addr())
	srv := NewServer(store, log, runnerSecret)
	return srv.Serve(ctx, uiLn, tlsCfg, runnerLn)
}

// EnsureRunnerSecret returns the Hub-Runner secret, creating it (mode 0600)
// if it does not exist yet. This is a different file from the GitHub token.
func EnsureRunnerSecret(path string) (secrets.Secret, error) {
	s, err := secrets.Read(path)
	if err == nil {
		return s, nil
	}
	if !errors.Is(err, secrets.ErrNotFound) {
		return secrets.Secret{}, err
	}
	s, err = secrets.Generate(32)
	if err != nil {
		return secrets.Secret{}, err
	}
	if err := secrets.Write(path, s); err != nil {
		return secrets.Secret{}, err
	}
	return s, nil
}
