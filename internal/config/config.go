package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Config is the host-only settings file. Operator-editable settings (agents,
// repos, budgets and so on) are held by the Hub, not here (ADR 0003).
type Config struct {
	Hub      HubConfig      `json:"hub"`
	Schedule ScheduleConfig `json:"schedule"`
}

// HubConfig holds the two Hub listeners (decision 32).
type HubConfig struct {
	// UIListen is where the web UI listens (TLS, login). "auto" picks a
	// private interface address.
	UIListen string `json:"ui_listen"`
	// RunnerListen is where the Runner API listens. Loopback only.
	RunnerListen string `json:"runner_listen"`
}

// ScheduleConfig is the Sweep schedule installed by `squad init`.
type ScheduleConfig struct {
	IntervalMinutes int `json:"interval_minutes"`
}

// MinIntervalMinutes is the schedule floor (decision 28).
const MinIntervalMinutes = 2

// Default returns the default configuration (decision 28: 30 minutes).
func Default() Config {
	return Config{
		Hub:      HubConfig{UIListen: AutoUIListen, RunnerListen: "127.0.0.1:8444"},
		Schedule: ScheduleConfig{IntervalMinutes: 30},
	}
}

// Validate checks every field.
func (c Config) Validate() error {
	if c.Hub.UIListen != AutoUIListen {
		if err := ValidateUIListen(c.Hub.UIListen); err != nil {
			return err
		}
	}
	if err := ValidateRunnerListen(c.Hub.RunnerListen); err != nil {
		return err
	}
	if c.Hub.UIListen == c.Hub.RunnerListen {
		return errors.New("config: ui_listen and runner_listen must differ")
	}
	if c.Schedule.IntervalMinutes < MinIntervalMinutes {
		return fmt.Errorf("schedule.interval_minutes %d is below the floor of %d", c.Schedule.IntervalMinutes, MinIntervalMinutes)
	}
	return nil
}

// Load reads the config file. A missing file yields the defaults and
// exists=false. Unknown fields are an error so typos are not silently ignored.
func Load(path string) (cfg Config, exists bool, err error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Default(), false, nil
	}
	if err != nil {
		return Config{}, false, err
	}
	cfg = Default()
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, true, fmt.Errorf("config %s: %w", path, err)
	}
	if err := cfg.Validate(); err != nil {
		return Config{}, true, fmt.Errorf("config %s: %w", path, err)
	}
	return cfg, true, nil
}

// Save validates and writes the config atomically with mode 0600. The
// parent directory is created with mode 0700 if missing.
func Save(path string, cfg Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".config-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name) // no-op after a successful rename
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, path)
}
