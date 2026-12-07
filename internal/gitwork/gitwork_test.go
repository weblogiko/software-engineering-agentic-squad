package gitwork

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/weblogiko/software-engineering-agentic-squad/internal/secrets"
)

var ctx = context.Background()

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// remote makes a bare "GitHub" with a main branch holding one file.
func remote(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	root, _ := filepath.EvalSymlinks(t.TempDir())
	bare := filepath.Join(root, "remote.git")
	seed := filepath.Join(root, "seed")
	run(t, root, "init", "--bare", "--quiet", "-b", "main", bare)
	run(t, root, "init", "--quiet", "-b", "main", seed)
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	run(t, seed, "add", ".")
	run(t, seed, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "--quiet", "-m", "init")
	run(t, seed, "push", "--quiet", bare, "main")
	return bare
}

func repo(t *testing.T, bare string) *Repo {
	t.Helper()
	cache, _ := filepath.EvalSymlinks(t.TempDir())
	return &Repo{Cache: filepath.Join(cache, "cache.git"), Remote: "file://" + bare}
}

var bot = Identity{Name: "squad-bot", Email: "squad@example.invalid"}

func TestWorktreeCommitPush(t *testing.T) {
	bare := remote(t)
	r := repo(t, bare)
	if err := r.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if err := r.Sync(ctx); err != nil { // idempotent
		t.Fatal(err)
	}
	wt := filepath.Join(t.TempDir(), "run1")
	wt, _ = filepath.EvalSymlinks(filepath.Dir(wt))
	wt = filepath.Join(wt, "run1")
	if err := r.Worktree(ctx, wt, "squad/ticket-1", "main"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(wt, "README.md")); string(b) != "hello\n" {
		t.Fatalf("checkout: %q", b)
	}
	if err := r.Worktree(ctx, wt, "squad/other", "main"); err == nil {
		t.Fatal("reused an existing path")
	}

	// Nothing changed: no commit.
	if sha, changed, err := r.Commit(ctx, wt, "msg", bot); err != nil || changed || sha != "" {
		t.Fatalf("empty commit: %q %v %v", sha, changed, err)
	}

	os.WriteFile(filepath.Join(wt, "feature.go"), []byte("package x\n"), 0o644)
	os.WriteFile(filepath.Join(wt, "README.md"), []byte("hello world\n"), 0o644)
	sha, changed, err := r.Commit(ctx, wt, "Add feature", bot)
	if err != nil || !changed || len(sha) != 40 {
		t.Fatalf("commit: %q %v %v", sha, changed, err)
	}
	if got := run(t, wt, "log", "-1", "--format=%an <%ae>|%s"); got != "squad-bot <squad@example.invalid>|Add feature" {
		t.Fatalf("author: %q", got)
	}
	if err := r.Push(ctx, wt, "squad/ticket-1"); err != nil {
		t.Fatal(err)
	}
	if got := run(t, bare, "rev-parse", "refs/heads/squad/ticket-1"); got != sha {
		t.Fatalf("remote has %s, want %s", got, sha)
	}
	if got := run(t, bare, "rev-parse", "refs/heads/main"); got == sha {
		t.Fatal("main moved")
	}

	if err := r.Remove(ctx, wt); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(wt); !os.IsNotExist(err) {
		t.Fatal("worktree still there")
	}
	if err := r.Remove(ctx, wt); err != nil { // already gone
		t.Fatalf("second remove: %v", err)
	}
}

func TestRevisionContinuesFromRemoteBranch(t *testing.T) {
	bare := remote(t)
	r := repo(t, bare)
	r.Sync(ctx)
	root, _ := filepath.EvalSymlinks(t.TempDir())
	a := filepath.Join(root, "a")
	r.Worktree(ctx, a, "squad/t", "main")
	os.WriteFile(filepath.Join(a, "one.txt"), []byte("1"), 0o644)
	first, _, _ := r.Commit(ctx, a, "one", bot)
	if err := r.Push(ctx, a, "squad/t"); err != nil {
		t.Fatal(err)
	}
	r.Remove(ctx, a)

	// A later Run on the same branch starts from what was pushed.
	r.Sync(ctx)
	b := filepath.Join(root, "b")
	if err := r.Worktree(ctx, b, "squad/t", "main"); err != nil {
		t.Fatal(err)
	}
	if head, _ := r.Head(ctx, b); head != first {
		t.Fatalf("revision started at %s, want %s", head, first)
	}
	os.WriteFile(filepath.Join(b, "two.txt"), []byte("2"), 0o644)
	if _, _, err := r.Commit(ctx, b, "two", bot); err != nil {
		t.Fatal(err)
	}
	if err := r.Push(ctx, b, "squad/t"); err != nil { // fast-forward, no force
		t.Fatal(err)
	}
}

func TestProtectedPathsAreNeverCommitted(t *testing.T) {
	bare := remote(t)
	for _, p := range []string{".github/workflows/ci.yml", ".GitHub/workflows/x.yml", ".gitmodules"} {
		r := repo(t, bare)
		r.Sync(ctx)
		root, _ := filepath.EvalSymlinks(t.TempDir())
		wt := filepath.Join(root, "w")
		if err := r.Worktree(ctx, wt, "squad/p", "main"); err != nil {
			t.Fatal(err)
		}
		os.WriteFile(filepath.Join(wt, "ok.txt"), []byte("ok"), 0o644)
		full := filepath.Join(wt, p)
		os.MkdirAll(filepath.Dir(full), 0o755)
		os.WriteFile(full, []byte("x"), 0o644)
		before, _ := r.Head(ctx, wt)
		if _, changed, err := r.Commit(ctx, wt, "m", bot); !errors.Is(err, ErrProtectedPath) || changed {
			t.Fatalf("%s: %v %v", p, changed, err)
		}
		if after, _ := r.Head(ctx, wt); after != before {
			t.Fatalf("%s: a commit was made", p)
		}
	}
}

func TestRefusals(t *testing.T) {
	bare := remote(t)
	r := repo(t, bare)
	r.Sync(ctx)
	root, _ := filepath.EvalSymlinks(t.TempDir())

	for _, b := range []string{"", "-x", "a b", "a..b", "x.lock", "/x", "a;b", "a\nb"} {
		if ValidBranch(b) {
			t.Errorf("branch %q accepted", b)
		}
	}
	if err := r.Worktree(ctx, filepath.Join(root, "w"), "squad/x", "nope"); err == nil || !strings.Contains(err.Error(), "not on the remote") {
		t.Fatalf("missing base: %v", err)
	}
	if err := r.Worktree(ctx, "relative", "squad/x", "main"); err == nil {
		t.Fatal("relative path accepted")
	}
	if err := r.Remove(ctx, "/"); err == nil {
		t.Fatal("removed /")
	}
	if err := r.Push(ctx, root, "-bad"); err == nil {
		t.Fatal("bad branch pushed")
	}
	for _, rem := range []string{"", "-oops", "https://user:pw@example.com/a/b.git", "http://example.com/a/b.git", "ext::sh -c id", "git@github.com:a/b.git"} {
		bad := &Repo{Cache: filepath.Join(root, "c.git"), Remote: rem}
		if err := bad.Sync(ctx); err == nil {
			t.Errorf("remote %q accepted", rem)
		}
	}
	if err := (&Repo{Cache: "rel", Remote: "file://" + bare}).Sync(ctx); err == nil {
		t.Fatal("relative cache accepted")
	}
}

func TestTokenOnlyInTheProcessEnvironment(t *testing.T) {
	r := &Repo{Cache: "/c", Remote: "https://github.com/acme/api.git", Token: secrets.New("ghp_secret")}
	env := strings.Join(r.env(), "\n")
	if !strings.Contains(env, "GIT_CONFIG_KEY_0=http.https://github.com/acme/api.git/.extraheader") ||
		!strings.Contains(env, "Authorization: Basic ") || strings.Contains(env, "ghp_secret") {
		t.Fatalf("env: %s", env)
	}
	if strings.Contains(env, "GITHUB") || strings.Contains(env, "SSH_AUTH") {
		t.Fatalf("env leaks: %s", env)
	}
	// A file remote gets no header at all.
	if strings.Contains(strings.Join((&Repo{Remote: "file:///x", Token: secrets.New("t")}).env(), "\n"), "extraheader") {
		t.Fatal("header sent to a file remote")
	}
}

func TestErrorsNeverContainTheToken(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	tok := secrets.New("ghp_supersecret")
	r := &Repo{Cache: filepath.Join(root, "c.git"), Remote: "https://127.0.0.1:1/x.git", Token: tok, Git: ""}
	err := r.Sync(ctx)
	if err == nil {
		t.Skip("unexpectedly reachable")
	}
	if strings.Contains(err.Error(), "ghp_supersecret") || strings.Contains(err.Error(), r.basic()) {
		t.Fatalf("token in error: %v", err)
	}
}

func TestWorktreeSurvivesALeftoverFromAKilledSweep(t *testing.T) {
	r := repo(t, remote(t))
	if err := r.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	root, _ := filepath.EvalSymlinks(t.TempDir())
	first := filepath.Join(root, "run_1")
	if err := r.Worktree(ctx, first, "squad/ticket-1", "main"); err != nil {
		t.Fatal(err)
	}
	// The Sweep dies without Remove; the Runner later deletes the directory
	// but git still has the worktree registered.
	if err := os.RemoveAll(first); err != nil {
		t.Fatal(err)
	}
	if err := r.Worktree(ctx, filepath.Join(root, "run_2"), "squad/ticket-1", "main"); err != nil {
		t.Fatalf("a leftover worktree blocks the branch: %v", err)
	}
}

func TestDiffAgainstTheBaseIsBoundedOnACharacterBoundary(t *testing.T) {
	r := repo(t, remote(t))
	if err := r.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	root, _ := filepath.EvalSymlinks(t.TempDir())
	wt := filepath.Join(root, "run_1")
	if err := r.Worktree(ctx, wt, "squad/ticket-1", "main"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "new.txt"), []byte(strings.Repeat("é", 500)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, changed, err := r.Commit(ctx, wt, "add", bot); err != nil || !changed {
		t.Fatalf("%v %v", changed, err)
	}
	d, cut, err := r.Diff(ctx, wt, "main", 1<<20)
	if err != nil || cut || !strings.Contains(d, "new.txt") {
		t.Fatalf("%v %v %q", err, cut, d)
	}
	d, cut, err = r.Diff(ctx, wt, "main", 301) // lands inside a two-byte character
	if err != nil || !cut || !utf8.ValidString(d) || len(d) > 301 {
		t.Fatalf("%v cut=%v valid=%v len=%d", err, cut, utf8.ValidString(d), len(d))
	}
	if _, _, err := r.Diff(ctx, wt, "--evil", 10); err == nil {
		t.Fatal("accepted a bad base name")
	}
}
