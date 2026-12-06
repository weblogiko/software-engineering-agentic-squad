package hub

import (
	"errors"
	"strings"
	"testing"
	"time"
)

const goodPW = "correct horse battery"

func TestPasswordHashFormatAndVerify(t *testing.T) {
	h, err := HashPassword(goodPW)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Fatalf("unexpected format %q", h)
	}
	if strings.Contains(h, goodPW) {
		t.Fatal("hash contains the password")
	}
	if ok, err := VerifyPassword(h, goodPW); !ok || err != nil {
		t.Fatalf("verify good: %v %v", ok, err)
	}
	if ok, _ := VerifyPassword(h, goodPW+"x"); ok {
		t.Fatal("wrong password verified")
	}
	h2, _ := HashPassword(goodPW)
	if h == h2 {
		t.Fatal("salts must differ")
	}
}

func TestVerifyRejectsMalformedAndDangerousHashes(t *testing.T) {
	for _, h := range []string{
		"", "plaintext", "$bcrypt$x", "$argon2id$v=19$m=19456,t=2,p=1$onlyfourparts",
		"$argon2id$v=18$m=19456,t=2,p=1$c2FsdHNhbHRzYWx0$aGFzaGhhc2hoYXNoaGFzaA",
		"$argon2id$v=19$m=4194304,t=2,p=1$c2FsdHNhbHRzYWx0$aGFzaGhhc2hoYXNoaGFzaA", // 4 GiB: memory bomb
		"$argon2id$v=19$m=19456,t=999,p=1$c2FsdHNhbHRzYWx0$aGFzaGhhc2hoYXNoaGFzaA",
		"$argon2id$v=19$m=19456,t=2,p=1$!!$aGFzaGhhc2hoYXNoaGFzaA",
	} {
		if ok, err := VerifyPassword(h, goodPW); ok || err == nil {
			t.Errorf("hash %q must be refused (ok=%v err=%v)", h, ok, err)
		}
	}
}

func TestPasswordLengthBounds(t *testing.T) {
	for _, pw := range []string{"", "short", strings.Repeat("x", MinPasswordLen-1), strings.Repeat("x", MaxPasswordLen+1)} {
		if !errors.Is(ValidatePassword(pw), ErrWeakPassword) {
			t.Errorf("%d chars must be refused", len(pw))
		}
	}
	for _, pw := range []string{strings.Repeat("x", MinPasswordLen), strings.Repeat("x", MaxPasswordLen)} {
		if ValidatePassword(pw) != nil {
			t.Errorf("%d chars must be accepted", len(pw))
		}
	}
}

func TestAddAuthenticateAndRoles(t *testing.T) {
	s := newStore(t)
	u, err := s.AddUser("  Alice ", RoleOperator, goodPW)
	if err != nil || u.Username != "alice" || u.Role != RoleOperator {
		t.Fatalf("add: %+v %v", u, err)
	}
	if _, err := s.AddUser("ALICE", RoleViewer, goodPW); !errors.Is(err, ErrUserExists) {
		t.Fatalf("duplicate (case-insensitive): %v", err)
	}
	got, err := s.Authenticate("alice", goodPW)
	if err != nil || got.ID != u.ID || got.Role != RoleOperator {
		t.Fatalf("auth: %+v %v", got, err)
	}
	if _, err := s.Authenticate("ALICE", goodPW); err != nil {
		t.Fatalf("login is case-insensitive on the name: %v", err)
	}
	for name, pw := range map[string]string{"alice": "wrong password!", "nobody": goodPW, "": goodPW, "bad name!": goodPW, "alice ": strings.Repeat("x", 5000)} {
		if _, err := s.Authenticate(name, pw); !errors.Is(err, ErrInvalidCredentials) {
			t.Errorf("Authenticate(%q): want ErrInvalidCredentials, got %v", name, err)
		}
	}
}

func TestAddUserValidation(t *testing.T) {
	s := newStore(t)
	if _, err := s.AddUser("a b", RoleViewer, goodPW); !errors.Is(err, ErrBadUsername) {
		t.Errorf("bad name: %v", err)
	}
	if _, err := s.AddUser(strings.Repeat("a", 65), RoleViewer, goodPW); !errors.Is(err, ErrBadUsername) {
		t.Errorf("long name: %v", err)
	}
	if _, err := s.AddUser("bob", Role("admin"), goodPW); !errors.Is(err, ErrBadRole) {
		t.Errorf("bad role: %v", err)
	}
	if _, err := s.AddUser("bob", RoleViewer, "short"); !errors.Is(err, ErrWeakPassword) {
		t.Errorf("weak pw: %v", err)
	}
}

func TestPasswordChangeEndsSessionsAndOldPasswordStops(t *testing.T) {
	s := newStore(t)
	u, _ := s.AddUser("bob", RoleViewer, goodPW)
	tok, _, err := s.CreateSession(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionUser(tok); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPassword("bob", "another long password"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionUser(tok); !errors.Is(err, ErrNoSession) {
		t.Fatal("password change must end sessions")
	}
	if _, err := s.Authenticate("bob", goodPW); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatal("old password must stop working")
	}
	if _, err := s.Authenticate("bob", "another long password"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPassword("ghost", goodPW); !errors.Is(err, ErrNoSuchUser) {
		t.Fatalf("unknown user: %v", err)
	}
}

func TestRoleChangeAndRemoveEndSessions(t *testing.T) {
	s := newStore(t)
	u, _ := s.AddUser("carol", RoleOperator, goodPW)
	tok, _, _ := s.CreateSession(u.ID)
	if err := s.SetRole("carol", RoleViewer); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionUser(tok); !errors.Is(err, ErrNoSession) {
		t.Fatal("role change must end sessions")
	}
	tok, _, _ = s.CreateSession(u.ID)
	if err := s.RemoveUser("carol"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SessionUser(tok); !errors.Is(err, ErrNoSession) {
		t.Fatal("removed user's session must die")
	}
	if err := s.RemoveUser("carol"); !errors.Is(err, ErrNoSuchUser) {
		t.Fatalf("second remove: %v", err)
	}
	if err := s.SetRole("carol", RoleViewer); !errors.Is(err, ErrNoSuchUser) {
		t.Fatalf("role of removed user: %v", err)
	}
}

func TestSessionsExpireAndStoreOnlyAHash(t *testing.T) {
	s := newStore(t)
	clk := newClock()
	s.SetClock(clk.now)
	u, _ := s.AddUser("dave", RoleViewer, goodPW)
	tok, exp, _ := s.CreateSession(u.ID)
	if got := exp.Sub(clk.now()); got != SessionLifetime {
		t.Fatalf("lifetime %v", got)
	}
	var stored string
	if err := s.db.QueryRow(`SELECT token_hash FROM sessions`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == tok || strings.Contains(stored, tok) {
		t.Fatal("the raw token must not be stored")
	}
	clk.advance(SessionLifetime - time.Second)
	if _, err := s.SessionUser(tok); err != nil {
		t.Fatalf("should still be valid: %v", err)
	}
	clk.advance(2 * time.Second)
	if _, err := s.SessionUser(tok); !errors.Is(err, ErrNoSession) {
		t.Fatal("should have expired")
	}
	if _, err := s.SessionUser(""); !errors.Is(err, ErrNoSession) {
		t.Fatal("empty token")
	}
	if err := s.DeleteSession(tok); err != nil {
		t.Fatal(err)
	}
}

func TestListUsers(t *testing.T) {
	s := newStore(t)
	_, _ = s.AddUser("zed", RoleViewer, goodPW)
	_, _ = s.AddUser("amy", RoleOperator, goodPW)
	us, err := s.ListUsers()
	if err != nil || len(us) != 2 || us[0].Username != "amy" || us[1].Username != "zed" {
		t.Fatalf("%+v %v", us, err)
	}
}

func TestPasswordHashNeverLeavesTheStore(t *testing.T) {
	s := newStore(t)
	u, _ := s.AddUser("erin", RoleViewer, goodPW)
	var hash string
	_ = s.db.QueryRow(`SELECT password_hash FROM users WHERE id = ?`, u.ID).Scan(&hash)
	if !strings.HasPrefix(hash, "$argon2id$") {
		t.Fatalf("stored hash %q", hash)
	}
	if strings.Contains(hash, goodPW) {
		t.Fatal("password stored in clear")
	}
}
