// Package gitwork manages the Runner's git side of an Implementation Run: a
// cached clone per repository, one throwaway worktree per Run, and the
// commit and push the Runner performs afterwards.
//
// The Agent never touches the network or the token. It edits files in the
// worktree; the Runner stages, commits and pushes (decision 39). The token is
// handed to git only through the environment of a Runner-run git process, as
// an HTTP header scoped to the remote, so it is never written to a config
// file or a remote URL where an Agent could read it.
package gitwork

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
)

// ErrProtectedPath means the Agent changed a file it must not (CI workflows,
// submodule config). Nothing is committed.
var ErrProtectedPath = errors.New("gitwork: the change touches a protected path")

// Repo is one repository's cache and credentials.
type Repo struct {
	// Git is the git executable (absolute path), empty to look it up.
	Git string
	// Cache is where the repository's bare clone lives. Keep it outside any
	// folder an Agent can read.
	Cache string
	// Remote is the clone URL (https, or file for tests). It must not hold
	// credentials.
	Remote string
	// Token authenticates fetch and push to an https Remote.
	Token secrets.Secret
	// Timeout bounds each git command. Default 5 minutes.
	Timeout time.Duration
}

func (r *Repo) validate() error {
	switch {
	case !filepath.IsAbs(r.Cache):
		return fmt.Errorf("gitwork: cache path must be absolute")
	case r.Remote == "" || strings.HasPrefix(r.Remote, "-"):
		return fmt.Errorf("gitwork: bad remote")
	case strings.Contains(r.Remote, "@") && strings.HasPrefix(r.Remote, "http"):
		return fmt.Errorf("gitwork: the remote must not carry credentials")
	case !strings.HasPrefix(r.Remote, "https://") && !strings.HasPrefix(r.Remote, "file://") && !filepath.IsAbs(r.Remote):
		return fmt.Errorf("gitwork: the remote must be https")
	}
	return nil
}

func (r *Repo) exe() (string, error) {
	if r.Git != "" {
		return r.Git, nil
	}
	return exec.LookPath("git")
}

// env is the whole environment of every git command: no user or system
// config, no prompts, no hooks, only https and file transports.
func (r *Repo) env() []string {
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + os.TempDir(),
		"LANG=C",
		"GIT_TERMINAL_PROMPT=0",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_ALLOW_PROTOCOL=https:file",
		"GIT_ASKPASS=true",
	}
	if strings.HasPrefix(r.Remote, "https://") && !r.Token.Empty() {
		env = append(env,
			"GIT_CONFIG_COUNT=1",
			"GIT_CONFIG_KEY_0=http."+strings.TrimRight(r.Remote, "/")+"/.extraheader",
			"GIT_CONFIG_VALUE_0=Authorization: Basic "+r.basic(),
		)
	}
	return env
}

func (r *Repo) basic() string {
	return base64.StdEncoding.EncodeToString([]byte("x-access-token:" + r.Token.Reveal()))
}

// git runs one git command in dir and returns its stdout. Errors carry
// stderr with the token removed.
func (r *Repo) git(ctx context.Context, dir string, args ...string) (string, error) {
	exe, err := r.exe()
	if err != nil {
		return "", fmt.Errorf("gitwork: git is not installed")
	}
	to := r.Timeout
	if to == 0 {
		to = 5 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, to)
	defer cancel()
	// Hooks and filters from any config are off for every command.
	full := append([]string{"-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false", "-c", "protocol.version=2"}, args...)
	cmd := exec.CommandContext(ctx, exe, full...)
	cmd.Dir = dir
	cmd.Env = r.env()
	cmd.Stdin = nil
	var out, errb bytes.Buffer
	cmd.Stdout = &limited{b: &out, max: 8 << 20}
	cmd.Stderr = &limited{b: &errb, max: 64 << 10}
	if err := cmd.Run(); err != nil {
		msg := secrets.Redact(strings.TrimSpace(errb.String()), r.Token, secrets.New(r.basic()))
		if ctx.Err() != nil {
			return "", fmt.Errorf("gitwork: git %s: %w", args[0], ctx.Err())
		}
		return "", fmt.Errorf("gitwork: git %s: %v: %s", args[0], err, oneLine(msg))
	}
	return out.String(), nil
}

type limited struct {
	b   *bytes.Buffer
	max int
}

func (l *limited) Write(p []byte) (int, error) {
	if room := l.max - l.b.Len(); room > 0 {
		if len(p) > room {
			l.b.Write(p[:room])
		} else {
			l.b.Write(p)
		}
	}
	return len(p), nil
}

func oneLine(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

// Sync creates the cache on first use and fetches every branch into
// refs/remotes/origin/*.
func (r *Repo) Sync(ctx context.Context) error {
	if err := r.validate(); err != nil {
		return err
	}
	if _, err := os.Stat(filepath.Join(r.Cache, "HEAD")); err != nil {
		if err := os.MkdirAll(r.Cache, 0o700); err != nil {
			return err
		}
		if _, err := r.git(ctx, r.Cache, "init", "--bare", "--quiet"); err != nil {
			return err
		}
	}
	// Point origin at the remote every time, so a changed URL takes effect.
	if _, err := r.git(ctx, r.Cache, "remote", "remove", "origin"); err != nil && !strings.Contains(err.Error(), "No such remote") {
		return err
	}
	if _, err := r.git(ctx, r.Cache, "remote", "add", "origin", r.Remote); err != nil {
		return err
	}
	_, err := r.git(ctx, r.Cache, "fetch", "--prune", "--quiet", "origin", "+refs/heads/*:refs/remotes/origin/*")
	return err
}

// ValidBranch reports whether name is a safe branch name for a Run.
func ValidBranch(name string) bool {
	if name == "" || len(name) > 200 || strings.HasPrefix(name, "-") || strings.HasPrefix(name, "/") || strings.Contains(name, "..") {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-_./", c)) {
			return false
		}
	}
	return !strings.HasSuffix(name, "/") && !strings.HasSuffix(name, ".lock") && !strings.HasSuffix(name, ".")
}

// Worktree checks out branch at path. If the branch already exists on the
// remote (a revision of an open PR) it continues from there; otherwise it
// starts from base. path must not exist yet. Call Sync first.
func (r *Repo) Worktree(ctx context.Context, path, branch, base string) error {
	if err := r.validate(); err != nil {
		return err
	}
	if !filepath.IsAbs(path) {
		return fmt.Errorf("gitwork: worktree path must be absolute")
	}
	if !ValidBranch(branch) || !ValidBranch(base) {
		return fmt.Errorf("gitwork: bad branch name")
	}
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("gitwork: %s already exists", path)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	start := "refs/remotes/origin/" + base
	if _, err := r.git(ctx, r.Cache, "rev-parse", "--verify", "--quiet", "refs/remotes/origin/"+branch); err == nil {
		start = "refs/remotes/origin/" + branch
	} else if _, err := r.git(ctx, r.Cache, "rev-parse", "--verify", "--quiet", start); err != nil {
		return fmt.Errorf("gitwork: the base branch %q is not on the remote", base)
	}
	// A Sweep killed mid-Run leaves its worktree registered in the cache, and
	// git then refuses "-B <branch>" because the branch looks checked out
	// elsewhere. Pruning first forgets registrations whose directory is gone
	// (the Runner clears those directories at the start of a Sweep).
	_, _ = r.git(ctx, r.Cache, "worktree", "prune")
	_, err := r.git(ctx, r.Cache, "worktree", "add", "--quiet", "-B", branch, path, start)
	return err
}

// Diff returns the changes of the worktree's HEAD against the remote base
// branch (three-dot: since the merge base), cut to at most max bytes on a
// character boundary. truncated reports whether anything was cut. External
// diff and textconv drivers are off so that no repo-chosen program runs.
func (r *Repo) Diff(ctx context.Context, dir, base string, max int) (diff string, truncated bool, err error) {
	if !ValidBranch(base) {
		return "", false, fmt.Errorf("gitwork: bad branch name")
	}
	out, err := r.git(ctx, dir, "diff", "--no-color", "--no-ext-diff", "--no-textconv", "refs/remotes/origin/"+base+"...HEAD")
	if err != nil {
		return "", false, err
	}
	if len(out) <= max {
		return out, false, nil
	}
	cut := max
	for cut > 0 && !utf8.RuneStart(out[cut]) {
		cut--
	}
	return out[:cut], true, nil
}

// Remove deletes a worktree and its checkout. It is safe to call on a path
// that is already gone.
func (r *Repo) Remove(ctx context.Context, path string) error {
	if !filepath.IsAbs(path) || path == "/" {
		return fmt.Errorf("gitwork: refusing to remove %q", path)
	}
	_, gerr := r.git(ctx, r.Cache, "worktree", "remove", "--force", path)
	rerr := os.RemoveAll(path)
	_, _ = r.git(ctx, r.Cache, "worktree", "prune")
	if rerr != nil {
		return rerr
	}
	if gerr != nil && !strings.Contains(gerr.Error(), "is not a working tree") {
		return gerr
	}
	return nil
}

// Identity is who a commit is by.
type Identity struct{ Name, Email string }

// Changes lists the paths the Agent changed in the worktree.
func (r *Repo) Changes(ctx context.Context, dir string) ([]string, error) {
	out, err := r.git(ctx, dir, "status", "--porcelain=v1", "-z", "--untracked-files=all")
	if err != nil {
		return nil, err
	}
	var paths []string
	parts := strings.Split(out, "\x00")
	for i := 0; i < len(parts); i++ {
		e := parts[i]
		if len(e) < 4 {
			continue
		}
		paths = append(paths, e[3:])
		if e[0] == 'R' || e[0] == 'C' { // a rename lists the old path next
			i++
			if i < len(parts) {
				paths = append(paths, parts[i])
			}
		}
	}
	return paths, nil
}

func protected(path string) bool {
	p := strings.ToLower(filepath.ToSlash(path))
	return p == ".github" || strings.HasPrefix(p, ".github/") || p == ".gitmodules" || strings.Contains(p, "/.git/") || strings.HasPrefix(p, ".git/")
}

// Commit stages everything the Agent changed and commits it. It reports
// changed=false, with no commit, when there is nothing to commit. A change
// to a protected path commits nothing and returns ErrProtectedPath.
func (r *Repo) Commit(ctx context.Context, dir, message string, who Identity) (sha string, changed bool, err error) {
	if strings.TrimSpace(message) == "" || who.Name == "" || who.Email == "" {
		return "", false, fmt.Errorf("gitwork: a commit needs a message and an identity")
	}
	paths, err := r.Changes(ctx, dir)
	if err != nil {
		return "", false, err
	}
	if len(paths) == 0 {
		return "", false, nil
	}
	for _, p := range paths {
		if protected(p) {
			return "", false, fmt.Errorf("%w: %s", ErrProtectedPath, p)
		}
	}
	if _, err := r.git(ctx, dir, "add", "-A"); err != nil {
		return "", false, err
	}
	if _, err := r.git(ctx, dir, "-c", "user.name="+who.Name, "-c", "user.email="+who.Email, "-c", "commit.gpgsign=false",
		"commit", "--quiet", "--no-verify", "-m", message); err != nil {
		return "", false, err
	}
	sha, err = r.Head(ctx, dir)
	return sha, err == nil, err
}

// Head is the commit the worktree is at.
func (r *Repo) Head(ctx context.Context, dir string) (string, error) {
	out, err := r.git(ctx, dir, "rev-parse", "HEAD")
	return strings.TrimSpace(out), err
}

// Ahead counts the commits the worktree has that the remote base branch does
// not.
func (r *Repo) Ahead(ctx context.Context, dir, base string) (int, error) {
	if !ValidBranch(base) {
		return 0, fmt.Errorf("gitwork: bad branch name")
	}
	out, err := r.git(ctx, dir, "rev-list", "--count", "refs/remotes/origin/"+base+"..HEAD")
	if err != nil {
		return 0, err
	}
	var n int
	if _, err := fmt.Sscanf(strings.TrimSpace(out), "%d", &n); err != nil {
		return 0, fmt.Errorf("gitwork: unexpected rev-list output")
	}
	return n, nil
}

// Push publishes the worktree's HEAD as branch on the remote. It never
// forces.
func (r *Repo) Push(ctx context.Context, dir, branch string) error {
	if !ValidBranch(branch) {
		return fmt.Errorf("gitwork: bad branch name")
	}
	_, err := r.git(ctx, dir, "push", "--quiet", "origin", "HEAD:refs/heads/"+branch)
	return err
}
