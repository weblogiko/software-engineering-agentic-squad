package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Config is the host-only settings file. Operator-editable settings (agents,
// repos, budgets and so on) are held by the Hub, not here (ADR 0003).
type Config struct {
	Hub      HubConfig      `json:"hub"`
	Schedule ScheduleConfig `json:"schedule"`
	// Platforms are the AI platforms the Runner may use. Executable paths are
	// host-only because the Runner executes them (ADR 0003).
	Platforms map[string]PlatformConfig `json:"platforms"`
	// Risk holds acknowledgements that weaken a safety control, so they can
	// only be given on the host, never from the Hub (ADR 0002).
	Risk RiskConfig `json:"risk"`
	// RunTimeoutMinutes is how long one Agent Run may last. It bounds a
	// process the Runner starts, so it stays in the host file (ADR 0003).
	RunTimeoutMinutes int `json:"run_timeout_minutes"`
}

// PlatformConfig configures one AI platform.
type PlatformConfig struct {
	Enabled bool `json:"enabled"`
	// Path is the absolute path of the CLI. Empty means look it up on PATH,
	// which is only allowed for platforms where the name is reliable.
	Path string `json:"path"`
}

// RiskConfig lists host-side acknowledgements.
type RiskConfig struct {
	// AcknowledgedUnprotected lists repos (owner/name) whose default-branch
	// protection cannot be verified (for example a free private repo) but
	// that the user accepts anyway.
	AcknowledgedUnprotected []string `json:"acknowledged_unprotected"`
}

// KnownPlatforms are the platforms M1 supports.
var KnownPlatforms = []string{"claude", "grok"}

// EnabledPlatforms returns the known platforms marked enabled, in
// KnownPlatforms order. A Sweep launches the one that is enabled. squad init
// turns the others off.
func (c Config) EnabledPlatforms() []string {
	var on []string
	for _, name := range KnownPlatforms {
		if pc, ok := c.Platforms[name]; ok && pc.Enabled {
			on = append(on, name)
		}
	}
	return on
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

var repoRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}/[A-Za-z0-9._-]{1,100}$`)

// IsAcknowledged reports whether the repo's missing protection was accepted.
func (c Config) IsAcknowledged(repo string) bool {
	for _, r := range c.Risk.AcknowledgedUnprotected {
		if strings.EqualFold(r, repo) {
			return true
		}
	}
	return false
}

// MinIntervalMinutes is the schedule floor (decision 28).
const MinIntervalMinutes = 2

// How long one Agent Run may last. The default is 6 hours. A missing field
// in an existing host file keeps that default.
const (
	MinRunTimeoutMinutes     = 1
	MaxRunTimeoutMinutes     = 24 * 60
	DefaultRunTimeoutMinutes = 6 * 60
)

// Default returns the default configuration (decision 28: 30 minutes).
func Default() Config {
	return Config{
		Hub:               HubConfig{UIListen: AutoUIListen, RunnerListen: "127.0.0.1:8444"},
		Schedule:          ScheduleConfig{IntervalMinutes: 30},
		Platforms:         map[string]PlatformConfig{},
		RunTimeoutMinutes: DefaultRunTimeoutMinutes,
	}
}

// RunTimeout is how long one Agent Run may last.
func (c Config) RunTimeout() time.Duration {
	return time.Duration(c.RunTimeoutMinutes) * time.Minute
}

// FormatRunTimeout renders minutes as 6h, 45m, or 1h30m.
func FormatRunTimeout(minutes int) string {
	if minutes <= 0 {
		return "0m"
	}
	h, m := minutes/60, minutes%60
	switch {
	case h == 0:
		return fmt.Sprintf("%dm", m)
	case m == 0:
		return fmt.Sprintf("%dh", h)
	default:
		return fmt.Sprintf("%dh%dm", h, m)
	}
}

// ParseRunTimeout accepts whole minutes ("360") or a duration of whole
// minutes ("6h", "90m", "1h30m"). A fraction of a minute is refused.
func ParseRunTimeout(s string) (int, error) {
	s = strings.TrimSpace(s)
	var mins int
	ok := false
	if n, err := strconv.Atoi(s); err == nil {
		mins, ok = n, true
	} else if d, err := time.ParseDuration(s); err == nil && d%time.Minute == 0 {
		whole := d / time.Minute
		mins = int(whole)
		ok = time.Duration(mins) == whole
	}
	if !ok || mins < MinRunTimeoutMinutes || mins > MaxRunTimeoutMinutes {
		if ok {
			return 0, fmt.Errorf("a run timeout must be from %s to %s", FormatRunTimeout(MinRunTimeoutMinutes), FormatRunTimeout(MaxRunTimeoutMinutes))
		}
		return 0, errors.New("a run timeout looks like 6h, 90m, 1h30m, or a whole number of minutes")
	}
	return mins, nil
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
	for name, p := range c.Platforms {
		known := false
		for _, k := range KnownPlatforms {
			known = known || k == name
		}
		if !known {
			return fmt.Errorf("platforms: unknown platform %q (known: %v)", name, KnownPlatforms)
		}
		if p.Path != "" && !filepath.IsAbs(p.Path) {
			return fmt.Errorf("platforms.%s.path must be absolute", name)
		}
	}
	for _, r := range c.Risk.AcknowledgedUnprotected {
		if !repoRE.MatchString(r) {
			return fmt.Errorf("risk.acknowledged_unprotected: bad repo name %q", r)
		}
	}
	if c.Schedule.IntervalMinutes < MinIntervalMinutes {
		return fmt.Errorf("schedule.interval_minutes %d is below the floor of %d", c.Schedule.IntervalMinutes, MinIntervalMinutes)
	}
	if c.RunTimeoutMinutes < MinRunTimeoutMinutes || c.RunTimeoutMinutes > MaxRunTimeoutMinutes {
		return fmt.Errorf("run_timeout_minutes %d is outside %d..%d", c.RunTimeoutMinutes, MinRunTimeoutMinutes, MaxRunTimeoutMinutes)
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
