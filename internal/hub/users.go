package hub

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// Role is a Hub user's permission level (CONTEXT.md: Operator, Viewer).
type Role string

const (
	RoleViewer   Role = "viewer"
	RoleOperator Role = "operator"
)

// Valid reports whether r is a known role.
func (r Role) Valid() bool { return r == RoleViewer || r == RoleOperator }

// User is a Hub account. The password hash is never exposed.
type User struct {
	ID        int64
	Username  string
	Role      Role
	CreatedAt time.Time
}

var (
	// ErrInvalidCredentials is the only failure Authenticate reports, whether
	// the user is unknown or the password is wrong.
	ErrInvalidCredentials = errors.New("invalid username or password")
	ErrUserExists         = errors.New("user already exists")
	ErrNoSuchUser         = errors.New("no such user")
	ErrBadUsername        = errors.New("username must be 1-64 characters: lowercase letters, digits, '.', '_' or '-'")
	ErrBadRole            = errors.New("role must be viewer or operator")
	ErrNoSession          = errors.New("no valid session")
)

var usernameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// NormalizeUsername lowercases and validates a username.
func NormalizeUsername(name string) (string, error) {
	n := strings.ToLower(strings.TrimSpace(name))
	if !usernameRE.MatchString(n) {
		return "", ErrBadUsername
	}
	return n, nil
}

// AddUser creates a user.
func (s *Store) AddUser(name string, role Role, password string) (User, error) {
	n, err := NormalizeUsername(name)
	if err != nil {
		return User{}, err
	}
	if !role.Valid() {
		return User{}, ErrBadRole
	}
	if err := ValidatePassword(password); err != nil {
		return User{}, err
	}
	hash, err := HashPassword(password)
	if err != nil {
		return User{}, err
	}
	now := s.now().Unix()
	res, err := s.db.Exec(`INSERT INTO users(username, password_hash, role, created_at, updated_at) VALUES (?, ?, ?, ?, ?)`,
		n, hash, string(role), now, now)
	if isUnique(err) {
		return User{}, ErrUserExists
	}
	if err != nil {
		return User{}, err
	}
	id, _ := res.LastInsertId()
	return User{ID: id, Username: n, Role: role, CreatedAt: time.Unix(now, 0)}, nil
}

// SetPassword changes a password and signs the user out everywhere.
func (s *Store) SetPassword(name, password string) error {
	n, err := NormalizeUsername(name)
	if err != nil {
		return err
	}
	if err := ValidatePassword(password); err != nil {
		return err
	}
	hash, err := HashPassword(password)
	if err != nil {
		return err
	}
	return s.inTx(func(tx *sql.Tx) error {
		var id int64
		if err := tx.QueryRow(`SELECT id FROM users WHERE username = ?`, n).Scan(&id); errors.Is(err, sql.ErrNoRows) {
			return ErrNoSuchUser
		} else if err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE users SET password_hash = ?, updated_at = ? WHERE id = ?`, hash, s.now().Unix(), id); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM sessions WHERE user_id = ?`, id)
		return err
	})
}

// SetRole changes a user's role and signs them out everywhere.
func (s *Store) SetRole(name string, role Role) error {
	n, err := NormalizeUsername(name)
	if err != nil {
		return err
	}
	if !role.Valid() {
		return ErrBadRole
	}
	return s.inTx(func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE users SET role = ?, updated_at = ? WHERE username = ?`, string(role), s.now().Unix(), n)
		if err != nil {
			return err
		}
		if c, _ := res.RowsAffected(); c == 0 {
			return ErrNoSuchUser
		}
		_, err = tx.Exec(`DELETE FROM sessions WHERE user_id = (SELECT id FROM users WHERE username = ?)`, n)
		return err
	})
}

// RemoveUser deletes a user; their sessions go with them.
func (s *Store) RemoveUser(name string) error {
	n, err := NormalizeUsername(name)
	if err != nil {
		return err
	}
	res, err := s.db.Exec(`DELETE FROM users WHERE username = ?`, n)
	if err != nil {
		return err
	}
	if c, _ := res.RowsAffected(); c == 0 {
		return ErrNoSuchUser
	}
	return nil
}

// ListUsers returns all users ordered by name.
func (s *Store) ListUsers() ([]User, error) {
	rows, err := s.db.Query(`SELECT id, username, role, created_at FROM users ORDER BY username`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		var u User
		var role string
		var at int64
		if err := rows.Scan(&u.ID, &u.Username, &role, &at); err != nil {
			return nil, err
		}
		u.Role, u.CreatedAt = Role(role), time.Unix(at, 0)
		out = append(out, u)
	}
	return out, rows.Err()
}

// Authenticate checks a username and password. Unknown users and wrong
// passwords both return ErrInvalidCredentials after similar work.
func (s *Store) Authenticate(name, password string) (User, error) {
	n, nerr := NormalizeUsername(name)
	var u User
	var hash, role string
	var at int64
	var err error
	if nerr == nil {
		err = s.db.QueryRow(`SELECT id, username, password_hash, role, created_at FROM users WHERE username = ?`, n).
			Scan(&u.ID, &u.Username, &hash, &role, &at)
	}
	if nerr != nil || errors.Is(err, sql.ErrNoRows) {
		_, _ = VerifyPassword(dummyHash, password)
		return User{}, ErrInvalidCredentials
	}
	if err != nil {
		return User{}, err
	}
	if len(password) > MaxPasswordLen {
		_, _ = VerifyPassword(dummyHash, "x")
		return User{}, ErrInvalidCredentials
	}
	ok, verr := VerifyPassword(hash, password)
	if verr != nil || !ok {
		return User{}, ErrInvalidCredentials
	}
	u.Role, u.CreatedAt = Role(role), time.Unix(at, 0)
	return u, nil
}

// SessionLifetime is how long a login lasts.
const SessionLifetime = 12 * time.Hour

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// CreateSession starts a session and returns the cookie token. Only its hash
// is stored.
func (s *Store) CreateSession(userID int64) (token string, expires time.Time, err error) {
	b := make([]byte, 32)
	if _, err = rand.Read(b); err != nil {
		return "", time.Time{}, err
	}
	token = base64.RawURLEncoding.EncodeToString(b)
	now := s.now()
	expires = now.Add(SessionLifetime)
	_, err = s.db.Exec(`INSERT INTO sessions(token_hash, user_id, created_at, expires_at) VALUES (?, ?, ?, ?)`,
		hashToken(token), userID, now.Unix(), expires.Unix())
	if err != nil {
		return "", time.Time{}, err
	}
	// Opportunistic cleanup keeps the table small.
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE expires_at <= ?`, now.Unix())
	return token, expires, nil
}

// SessionUser resolves a cookie token to its user.
func (s *Store) SessionUser(token string) (User, error) {
	if token == "" {
		return User{}, ErrNoSession
	}
	var u User
	var role string
	var at int64
	err := s.db.QueryRow(`SELECT u.id, u.username, u.role, u.created_at FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ? AND s.expires_at > ?`, hashToken(token), s.now().Unix()).Scan(&u.ID, &u.Username, &role, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNoSession
	}
	if err != nil {
		return User{}, fmt.Errorf("session lookup: %w", err)
	}
	u.Role, u.CreatedAt = Role(role), time.Unix(at, 0)
	return u, nil
}

// DeleteSession ends a session.
func (s *Store) DeleteSession(token string) error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE token_hash = ?`, hashToken(token))
	return err
}
