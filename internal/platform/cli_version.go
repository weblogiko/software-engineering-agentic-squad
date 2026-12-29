package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// A Run reads `exe --version` and launches only a CLI version that has an
// implementation in this package. A newer build is refused until its flags
// are checked and added here.

const versionProbeTimeout = 20 * time.Second

// cliVersion is a major.minor.patch from a CLI version line.
type cliVersion struct {
	major, minor, patch int
	raw                 string
}

func (v cliVersion) String() string {
	return strconv.Itoa(v.major) + "." + strconv.Itoa(v.minor) + "." + strconv.Itoa(v.patch)
}

var (
	claudeVersionRE  = regexp.MustCompile(`^(\d+)\.(\d+)\.(\d+) \(Claude Code\)`)
	grokVersionNumRE = regexp.MustCompile(`^grok (\d+)\.(\d+)\.(\d+)(?:\s|$)`)
)

func supportedClaude(v cliVersion) bool {
	switch v.String() {
	case "2.1.233", "2.1.337":
		return true
	default:
		return false
	}
}

// grokVersionList is the launcher builds whose flags this package has checked.
const grokVersionList = "2.0.15, 2.0.21 and 2.0.30"

func supportedGrok(v cliVersion) bool {
	switch v.String() {
	case "2.0.15", "2.0.21", "2.0.30":
		return true
	default:
		return false
	}
}

// execVersion runs `exe --version` and returns its first stdout line.
// budget is the Run's remaining time. The probe uses that when it is shorter
// than versionProbeTimeout, so the probe counts against the Run.
func execVersion(ctx context.Context, label, exe string, env []string, budget time.Duration) (string, error) {
	limit := versionProbeTimeout
	if budget > 0 && budget < limit {
		limit = budget
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, exe, "--version")
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	line := firstLine(stdout.String())
	if err != nil {
		detail := firstNonEmpty(line, strings.TrimSpace(stderr.String()), err.Error())
		return "", fmt.Errorf("%s: CLI version: %s", label, clean(detail))
	}
	if line == "" {
		return "", fmt.Errorf("%s: CLI version: empty output", label)
	}
	return line, nil
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

func parseClaudeVersion(line string) (cliVersion, error) {
	m := claudeVersionRE.FindStringSubmatch(strings.TrimSpace(line))
	if m == nil {
		return cliVersion{}, fmt.Errorf("claude run: the version line %q is not Claude Code", oneLine(line))
	}
	return versionFrom(m, line)
}

func parseGrokVersion(line string) (cliVersion, error) {
	m := grokVersionNumRE.FindStringSubmatch(strings.TrimSpace(line))
	if m == nil {
		return cliVersion{}, fmt.Errorf("grok run: the version line %q is not the Grok launcher", oneLine(line))
	}
	return versionFrom(m, line)
}

func versionFrom(m []string, raw string) (cliVersion, error) {
	major, err1 := strconv.Atoi(m[1])
	minor, err2 := strconv.Atoi(m[2])
	patch, err3 := strconv.Atoi(m[3])
	if err := errors.Join(err1, err2, err3); err != nil {
		return cliVersion{}, err
	}
	return cliVersion{major: major, minor: minor, patch: patch, raw: strings.TrimSpace(raw)}, nil
}

func oneLine(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 80 {
		s = s[:80]
	}
	return s
}
