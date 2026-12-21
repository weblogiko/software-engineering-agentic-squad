// Package config holds the host-side layout and settings of the squad
// binary. Everything here is host-only: nothing in this package is editable
// through the Hub.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Paths is the on-disk layout under the squad home directory. The home
// directory (Root) is private (0700) and holds every secret and database, so
// it is the single path that Agent Runs must be denied from reading. Git
// worktrees must therefore live outside Root.
type Paths struct {
	Root       string
	ConfigFile string

	SecretsDir string
	// RunnerTokenFile holds the GitHub token. Only the Runner reads it.
	RunnerTokenFile string
	// HubRunnerSecretFile holds the secret the Runner uses to call the Hub.
	// It is deliberately a different file from RunnerTokenFile (ADR 0003).
	HubRunnerSecretFile string

	DataDir string
	HubDB   string
	TLSDir  string
	TLSCert string
	TLSKey  string

	RunDir   string
	LockFile string
	// LastSweepFile is the last `squad sweep` attempt on this machine, written
	// even when the Hub never recorded a Sweep.
	LastSweepFile string
	// ConfigCache holds the last configuration the Runner validated, used if
	// the Hub later serves an invalid one (docs/hub-api.md).
	ConfigCache string
	LogsDir     string
}

// PathsAt builds the layout below root.
func PathsAt(root string) Paths {
	secrets := filepath.Join(root, "secrets")
	data := filepath.Join(root, "data")
	tls := filepath.Join(data, "tls")
	run := filepath.Join(root, "run")
	return Paths{
		Root:                root,
		ConfigFile:          filepath.Join(root, "config.json"),
		SecretsDir:          secrets,
		RunnerTokenFile:     filepath.Join(secrets, "runner-github-token"),
		HubRunnerSecretFile: filepath.Join(secrets, "hub-runner-secret"),
		DataDir:             data,
		HubDB:               filepath.Join(data, "hub.db"),
		TLSDir:              tls,
		TLSCert:             filepath.Join(tls, "hub.crt"),
		TLSKey:              filepath.Join(tls, "hub.key"),
		RunDir:              run,
		LockFile:            filepath.Join(run, "sweep.lock"),
		LastSweepFile:       filepath.Join(run, "last-sweep.json"),
		ConfigCache:         filepath.Join(run, "config-cache.json"),
		LogsDir:             filepath.Join(root, "logs"),
	}
}

// ResolvePaths picks the squad home: $SQUAD_HOME if set (it must be absolute),
// otherwise ~/.squad.
func ResolvePaths(getenv func(string) string, userHome func() (string, error)) (Paths, error) {
	if v := getenv("SQUAD_HOME"); v != "" {
		if !filepath.IsAbs(v) {
			return Paths{}, fmt.Errorf("SQUAD_HOME must be an absolute path, got %q", v)
		}
		return PathsAt(filepath.Clean(v)), nil
	}
	h, err := userHome()
	if err != nil {
		return Paths{}, fmt.Errorf("cannot find home directory: %w", err)
	}
	return PathsAt(filepath.Join(h, ".squad")), nil
}

// OSPaths resolves the layout from the real environment.
func OSPaths() (Paths, error) { return ResolvePaths(os.Getenv, os.UserHomeDir) }

// ProtectedPaths lists what every Agent Run must be denied from reading
// (used to build each platform's deny-read list).
func (p Paths) ProtectedPaths() []string { return []string{p.Root} }

// CheckSeparation fails if the two credential files could be confused.
func (p Paths) CheckSeparation() error {
	if p.RunnerTokenFile == p.HubRunnerSecretFile {
		return errors.New("config: the Runner token file and the Hub-Runner secret file must differ")
	}
	return nil
}
