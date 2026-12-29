// Package hub is the hub's core: a store of users, registered repos and the
// worker tokens issued for them, a broker that mints installation tokens
// for a worker token's repo, and the pages a repo admin signs in to.
//
// Store keeps them in a SQLite file through modernc.org/sqlite, a pure-Go
// driver, so the build needs no CGO. A worker token's plaintext leaves the
// store once, when it is issued; the file keeps only its SHA-256.
//
// Broker mints with the App's key, for the registration's installation,
// with the registered repo as the only repository, and its Handler serves
// the two worker endpoints.
//
// Web serves the hub's pages (web.go): sign-in with GitHub through the
// App's OAuth, and, for a signed-in user, the registration of a repo they
// have admin on and the App is installed on, and their worker tokens, each
// shown once and revocable.
//
// Source is the worker's side: a github.TokenSource that asks those
// endpoints, by the paths and answer types both sides share (worker.go).
package hub

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver
)

// ErrNotFound is what a lookup or revoke wraps for a token the store never
// issued.
var ErrNotFound = errors.New("not found")

// schema creates the tables when they don't exist. Times are RFC 3339 text
// in UTC; revoked_at is null until the token is revoked.
const schema = `
CREATE TABLE IF NOT EXISTS users (
	id    INTEGER PRIMARY KEY,
	login TEXT NOT NULL UNIQUE
);
CREATE TABLE IF NOT EXISTS registrations (
	id              INTEGER PRIMARY KEY,
	repo            TEXT NOT NULL UNIQUE,
	installation_id INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS worker_tokens (
	id              INTEGER PRIMARY KEY,
	hash            TEXT NOT NULL UNIQUE,
	registration_id INTEGER NOT NULL REFERENCES registrations(id),
	issuer_id       INTEGER NOT NULL REFERENCES users(id),
	issued_at       TEXT NOT NULL,
	revoked_at      TEXT
);
`

// Store is the hub's SQLite file.
type Store struct {
	db  *sql.DB
	now func() time.Time
}

// Registration is a registered repo and the App installation that covers it.
type Registration struct {
	ID             int64
	Repo           string // owner/name
	InstallationID int64
}

// WorkerToken is what the store knows of an issued worker token.
type WorkerToken struct {
	ID           int64 // the store's, which names it on the hub's pages
	Registration Registration
	Issuer       string // the issuing user's login
	IssuedAt     time.Time
	RevokedAt    time.Time // zero until revoked
}

// Revoked reports whether the token has been revoked.
func (w WorkerToken) Revoked() bool { return !w.RevokedAt.IsZero() }

// Open opens the SQLite file at path, creating it and its tables when they
// don't exist. Foreign keys are on for every connection.
func Open(ctx context.Context, path string) (*Store, error) {
	dsn := "file:" + (&url.URL{Path: path}).EscapedPath() + "?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	if _, err := db.ExecContext(ctx, schema); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("create tables in %s: %w", path, err)
	}
	return &Store{db: db, now: time.Now}, nil
}

// Close closes the file.
func (s *Store) Close() error { return s.db.Close() }

// PutUser stores a user by login, if the store doesn't have it yet, and
// returns its ID.
func (s *Store) PutUser(ctx context.Context, login string) (int64, error) {
	if login == "" {
		return 0, errors.New("put user: empty login")
	}
	var id int64
	err := s.db.QueryRowContext(ctx,
		`INSERT INTO users (login) VALUES (?)
		 ON CONFLICT (login) DO UPDATE SET login = excluded.login
		 RETURNING id`, login).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("put user %s: %w", login, err)
	}
	return id, nil
}

// PutRegistration stores a repo, in owner/name form, with the installation
// ID that covers it, and returns its ID. Putting a repo the store has
// already updates its installation ID.
func (s *Store) PutRegistration(ctx context.Context, repo string, installationID int64) (int64, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return 0, fmt.Errorf("put registration: %q is not in owner/name form", repo)
	}
	var id int64
	err := s.db.QueryRowContext(ctx,
		`INSERT INTO registrations (repo, installation_id) VALUES (?, ?)
		 ON CONFLICT (repo) DO UPDATE SET installation_id = excluded.installation_id
		 RETURNING id`, repo, installationID).Scan(&id)
	if err != nil {
		return 0, fmt.Errorf("put registration %s: %w", repo, err)
	}
	return id, nil
}

// IssueWorkerToken issues a worker token for a registration, issued by a
// user, and returns its plaintext: 32 random bytes in base64url without
// padding. This is the only time the plaintext is given; the store keeps
// its SHA-256.
func (s *Store) IssueWorkerToken(ctx context.Context, registrationID, issuerID int64) (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("issue worker token: %w", err)
	}
	plaintext := base64.RawURLEncoding.EncodeToString(b)
	_, err := s.db.ExecContext(ctx,
		`INSERT INTO worker_tokens (hash, registration_id, issuer_id, issued_at) VALUES (?, ?, ?, ?)`,
		hash(plaintext), registrationID, issuerID, s.stamp())
	if err != nil {
		return "", fmt.Errorf("issue worker token for registration %d: %w", registrationID, err)
	}
	return plaintext, nil
}

// selectWorkerTokens selects what scanWorkerToken scans: a worker token
// with its registration and its issuer's login.
const selectWorkerTokens = `SELECT t.id, r.id, r.repo, r.installation_id, u.login, t.issued_at, t.revoked_at
	FROM worker_tokens t
	JOIN registrations r ON r.id = t.registration_id
	JOIN users u ON u.id = t.issuer_id`

// scanWorkerToken scans a row that selectWorkerTokens selected.
func scanWorkerToken(row interface{ Scan(...any) error }) (WorkerToken, error) {
	var (
		w         WorkerToken
		issuedAt  string
		revokedAt sql.NullString
	)
	err := row.Scan(&w.ID, &w.Registration.ID, &w.Registration.Repo, &w.Registration.InstallationID,
		&w.Issuer, &issuedAt, &revokedAt)
	if err != nil {
		return WorkerToken{}, err
	}
	if w.IssuedAt, err = time.Parse(time.RFC3339, issuedAt); err != nil {
		return WorkerToken{}, fmt.Errorf("issued_at: %w", err)
	}
	if revokedAt.Valid {
		if w.RevokedAt, err = time.Parse(time.RFC3339, revokedAt.String); err != nil {
			return WorkerToken{}, fmt.Errorf("revoked_at: %w", err)
		}
	}
	return w, nil
}

// LookupWorkerToken finds a worker token by its plaintext, revoked or not.
// For a token the store never issued, the error wraps ErrNotFound.
func (s *Store) LookupWorkerToken(ctx context.Context, plaintext string) (WorkerToken, error) {
	w, err := scanWorkerToken(s.db.QueryRowContext(ctx, selectWorkerTokens+` WHERE t.hash = ?`, hash(plaintext)))
	if errors.Is(err, sql.ErrNoRows) {
		return WorkerToken{}, fmt.Errorf("look up worker token: %w", ErrNotFound)
	}
	if err != nil {
		return WorkerToken{}, fmt.Errorf("look up worker token: %w", err)
	}
	return w, nil
}

// WorkerTokens lists the worker tokens a user issued, revoked ones too, by
// repo and then by when each was issued, oldest first.
func (s *Store) WorkerTokens(ctx context.Context, issuerID int64) ([]WorkerToken, error) {
	rows, err := s.db.QueryContext(ctx, selectWorkerTokens+` WHERE t.issuer_id = ? ORDER BY r.repo, t.issued_at, t.id`, issuerID)
	if err != nil {
		return nil, fmt.Errorf("list worker tokens of user %d: %w", issuerID, err)
	}
	defer func() { _ = rows.Close() }()
	var out []WorkerToken
	for rows.Next() {
		w, err := scanWorkerToken(rows)
		if err != nil {
			return nil, fmt.Errorf("list worker tokens of user %d: %w", issuerID, err)
		}
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list worker tokens of user %d: %w", issuerID, err)
	}
	return out, nil
}

// RevokeWorkerToken revokes a worker token by its plaintext. Revoking it
// again keeps the first revoked time. For a token the store never issued,
// the error wraps ErrNotFound.
func (s *Store) RevokeWorkerToken(ctx context.Context, plaintext string) error {
	return s.revokeHash(ctx, hash(plaintext))
}

// revokeHash revokes a worker token by its hash, as RevokeWorkerToken does
// by its plaintext.
func (s *Store) revokeHash(ctx context.Context, h string) error {
	res, err := s.db.ExecContext(ctx,
		`UPDATE worker_tokens SET revoked_at = ? WHERE hash = ? AND revoked_at IS NULL`,
		s.stamp(), h)
	if err != nil {
		return fmt.Errorf("revoke worker token: %w", err)
	}
	if n, err := res.RowsAffected(); err != nil {
		return fmt.Errorf("revoke worker token: %w", err)
	} else if n > 0 {
		return nil
	}
	var one int
	err = s.db.QueryRowContext(ctx, `SELECT 1 FROM worker_tokens WHERE hash = ?`, h).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("revoke worker token: %w", ErrNotFound)
	}
	if err != nil {
		return fmt.Errorf("revoke worker token: %w", err)
	}
	return nil // revoked already
}

// issuedHash is the hash of the worker token with the store's ID id, if
// the user issuerID issued it. For any other, the error wraps ErrNotFound.
func (s *Store) issuedHash(ctx context.Context, id, issuerID int64) (string, error) {
	var h string
	err := s.db.QueryRowContext(ctx, `SELECT hash FROM worker_tokens WHERE id = ? AND issuer_id = ?`, id, issuerID).Scan(&h)
	if errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("worker token %d of user %d: %w", id, issuerID, ErrNotFound)
	}
	if err != nil {
		return "", fmt.Errorf("worker token %d of user %d: %w", id, issuerID, err)
	}
	return h, nil
}

func (s *Store) stamp() string { return s.now().UTC().Format(time.RFC3339) }

// hash is the hex SHA-256 of a token's plaintext, the form the store keeps.
func hash(plaintext string) string {
	sum := sha256.Sum256([]byte(plaintext))
	return hex.EncodeToString(sum[:])
}
