package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	_ "modernc.org/sqlite"
)

var ErrNotFound = errors.New("not found")

type Store struct {
	db *sql.DB
}

type DeviceCode struct {
	ID           int64
	DeviceHash   string
	UserCodeHash string
	UserID       sql.NullInt64
	Status       string
	ExpiresAt    time.Time
	LastPolledAt sql.NullTime
	PollInterval int
	ConsumedAt   sql.NullTime
	CreatedAt    time.Time
}

type User struct {
	ID          int64
	GitHubID    int64
	GitHubLogin string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

type Session struct {
	ID        int64
	Hash      string
	UserID    int64
	ExpiresAt time.Time
	CreatedAt time.Time
}

type AccessToken struct {
	ID        int64
	Hash      string
	UserID    int64
	ExpiresAt time.Time
	CreatedAt time.Time
}

func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return &Store{db: db}, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) Migrate(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `
PRAGMA foreign_keys = ON;

CREATE TABLE IF NOT EXISTS users (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	github_id INTEGER NOT NULL UNIQUE,
	github_login TEXT NOT NULL COLLATE NOCASE UNIQUE,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS device_codes (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	device_hash TEXT NOT NULL UNIQUE,
	user_code_hash TEXT NOT NULL UNIQUE,
	user_id INTEGER REFERENCES users(id) ON DELETE SET NULL,
	status TEXT NOT NULL,
	expires_at TEXT NOT NULL,
	last_polled_at TEXT,
	poll_interval INTEGER NOT NULL,
	consumed_at TEXT,
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS oauth_states (
	state_hash TEXT PRIMARY KEY,
	user_code_hash TEXT NOT NULL,
	expires_at TEXT NOT NULL,
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS sessions (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	hash TEXT NOT NULL UNIQUE,
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	expires_at TEXT NOT NULL,
	created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS access_tokens (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	hash TEXT NOT NULL UNIQUE,
	user_id INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	expires_at TEXT NOT NULL,
	created_at TEXT NOT NULL
);
`)
	return err
}

func (s *Store) CleanupExpired(ctx context.Context, now time.Time) {
	_, _ = s.db.ExecContext(ctx, `DELETE FROM device_codes WHERE expires_at <= ? OR consumed_at IS NOT NULL`, ts(now))
	_, _ = s.db.ExecContext(ctx, `DELETE FROM oauth_states WHERE expires_at <= ?`, ts(now))
	_, _ = s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, ts(now))
	_, _ = s.db.ExecContext(ctx, `DELETE FROM access_tokens WHERE expires_at <= ?`, ts(now))
}

func (s *Store) CreateDeviceCode(ctx context.Context, deviceHash, userCodeHash string, expiresAt time.Time, interval int) error {
	now := time.Now().UTC()
	_, err := s.db.ExecContext(ctx, `
INSERT INTO device_codes (device_hash, user_code_hash, status, expires_at, poll_interval, created_at)
VALUES (?, ?, 'pending', ?, ?, ?)`,
		deviceHash, userCodeHash, ts(expiresAt), interval, ts(now))
	return err
}

func (s *Store) DeviceCodeByDeviceHash(ctx context.Context, hash string) (DeviceCode, error) {
	return scanDeviceCode(s.db.QueryRowContext(ctx, `
SELECT id, device_hash, user_code_hash, user_id, status, expires_at, last_polled_at, poll_interval, consumed_at, created_at
FROM device_codes WHERE device_hash = ?`, hash))
}

func (s *Store) DeviceCodeByUserCodeHash(ctx context.Context, hash string) (DeviceCode, error) {
	return scanDeviceCode(s.db.QueryRowContext(ctx, `
SELECT id, device_hash, user_code_hash, user_id, status, expires_at, last_polled_at, poll_interval, consumed_at, created_at
FROM device_codes WHERE user_code_hash = ?`, hash))
}

func (s *Store) MarkDeviceCodePolled(ctx context.Context, id int64, at time.Time) error {
	_, err := s.db.ExecContext(ctx, `UPDATE device_codes SET last_polled_at = ? WHERE id = ?`, ts(at), id)
	return err
}

func (s *Store) ApproveDeviceCode(ctx context.Context, userCodeHash string, userID int64) error {
	res, err := s.db.ExecContext(ctx, `
UPDATE device_codes
SET user_id = ?, status = 'approved'
WHERE user_code_hash = ? AND status = 'pending' AND expires_at > ?`,
		userID, userCodeHash, ts(time.Now().UTC()))
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) ConsumeDeviceCode(ctx context.Context, id int64, tokenHash string, userID int64, expiresAt time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	now := time.Now().UTC()
	res, err := tx.ExecContext(ctx, `
UPDATE device_codes
SET consumed_at = ?, status = 'consumed'
WHERE id = ? AND status = 'approved' AND consumed_at IS NULL`,
		ts(now), id)
	if err != nil {
		return err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if affected == 0 {
		return ErrNotFound
	}

	_, err = tx.ExecContext(ctx, `
INSERT INTO access_tokens (hash, user_id, expires_at, created_at)
VALUES (?, ?, ?, ?)`, tokenHash, userID, ts(expiresAt), ts(now))
	if err != nil {
		return err
	}

	return tx.Commit()
}

func (s *Store) UpsertGitHubUser(ctx context.Context, githubID int64, login string) (User, error) {
	now := time.Now().UTC()
	_, err := s.db.ExecContext(ctx, `
INSERT INTO users (github_id, github_login, created_at, updated_at)
VALUES (?, ?, ?, ?)
ON CONFLICT(github_id) DO UPDATE SET github_login = excluded.github_login, updated_at = excluded.updated_at`,
		githubID, login, ts(now), ts(now))
	if err != nil {
		return User{}, err
	}
	return s.UserByGitHubID(ctx, githubID)
}

func (s *Store) UserByGitHubID(ctx context.Context, githubID int64) (User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `
SELECT id, github_id, github_login, created_at, updated_at FROM users WHERE github_id = ?`, githubID))
}

func (s *Store) UserByID(ctx context.Context, id int64) (User, error) {
	return scanUser(s.db.QueryRowContext(ctx, `
SELECT id, github_id, github_login, created_at, updated_at FROM users WHERE id = ?`, id))
}

func (s *Store) CreateOAuthState(ctx context.Context, stateHash, userCodeHash string, expiresAt time.Time) error {
	now := time.Now().UTC()
	_, err := s.db.ExecContext(ctx, `
INSERT INTO oauth_states (state_hash, user_code_hash, expires_at, created_at)
VALUES (?, ?, ?, ?)`, stateHash, userCodeHash, ts(expiresAt), ts(now))
	return err
}

func (s *Store) ConsumeOAuthState(ctx context.Context, stateHash string) (string, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()

	var userCodeHash string
	err = tx.QueryRowContext(ctx, `
SELECT user_code_hash FROM oauth_states WHERE state_hash = ? AND expires_at > ?`,
		stateHash, ts(time.Now().UTC())).Scan(&userCodeHash)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM oauth_states WHERE state_hash = ?`, stateHash); err != nil {
		return "", err
	}
	return userCodeHash, tx.Commit()
}

func (s *Store) CreateSession(ctx context.Context, hash string, userID int64, expiresAt time.Time) error {
	now := time.Now().UTC()
	_, err := s.db.ExecContext(ctx, `
INSERT INTO sessions (hash, user_id, expires_at, created_at)
VALUES (?, ?, ?, ?)`, hash, userID, ts(expiresAt), ts(now))
	return err
}

func (s *Store) SessionByHash(ctx context.Context, hash string) (Session, error) {
	var session Session
	var expiresAt, createdAt string
	err := s.db.QueryRowContext(ctx, `
SELECT id, hash, user_id, expires_at, created_at
FROM sessions WHERE hash = ? AND expires_at > ?`,
		hash, ts(time.Now().UTC())).Scan(&session.ID, &session.Hash, &session.UserID, &expiresAt, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrNotFound
	}
	if err != nil {
		return Session{}, err
	}
	session.ExpiresAt, err = parseTS(expiresAt)
	if err != nil {
		return Session{}, err
	}
	session.CreatedAt, err = parseTS(createdAt)
	return session, err
}

func (s *Store) DeleteSession(ctx context.Context, hash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE hash = ?`, hash)
	return err
}

func (s *Store) CreateAccessToken(ctx context.Context, hash string, userID int64, expiresAt time.Time) error {
	now := time.Now().UTC()
	_, err := s.db.ExecContext(ctx, `
INSERT INTO access_tokens (hash, user_id, expires_at, created_at)
VALUES (?, ?, ?, ?)`, hash, userID, ts(expiresAt), ts(now))
	return err
}

func (s *Store) AccessTokenByHash(ctx context.Context, hash string) (AccessToken, error) {
	var token AccessToken
	var expiresAt, createdAt string
	err := s.db.QueryRowContext(ctx, `
SELECT id, hash, user_id, expires_at, created_at
FROM access_tokens WHERE hash = ? AND expires_at > ?`,
		hash, ts(time.Now().UTC())).Scan(&token.ID, &token.Hash, &token.UserID, &expiresAt, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return AccessToken{}, ErrNotFound
	}
	if err != nil {
		return AccessToken{}, err
	}
	token.ExpiresAt, err = parseTS(expiresAt)
	if err != nil {
		return AccessToken{}, err
	}
	token.CreatedAt, err = parseTS(createdAt)
	return token, err
}

func (s *Store) DeleteAccessToken(ctx context.Context, hash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM access_tokens WHERE hash = ?`, hash)
	return err
}

func scanDeviceCode(row *sql.Row) (DeviceCode, error) {
	var dc DeviceCode
	var expiresAt, createdAt string
	var lastPolledAt, consumedAt sql.NullString
	err := row.Scan(&dc.ID, &dc.DeviceHash, &dc.UserCodeHash, &dc.UserID, &dc.Status, &expiresAt, &lastPolledAt, &dc.PollInterval, &consumedAt, &createdAt)
	if errors.Is(err, sql.ErrNoRows) {
		return DeviceCode{}, ErrNotFound
	}
	if err != nil {
		return DeviceCode{}, err
	}
	dc.ExpiresAt, err = parseTS(expiresAt)
	if err != nil {
		return DeviceCode{}, err
	}
	dc.CreatedAt, err = parseTS(createdAt)
	if err != nil {
		return DeviceCode{}, err
	}
	if lastPolledAt.Valid {
		t, err := parseTS(lastPolledAt.String)
		if err != nil {
			return DeviceCode{}, err
		}
		dc.LastPolledAt = sql.NullTime{Time: t, Valid: true}
	}
	if consumedAt.Valid {
		t, err := parseTS(consumedAt.String)
		if err != nil {
			return DeviceCode{}, err
		}
		dc.ConsumedAt = sql.NullTime{Time: t, Valid: true}
	}
	return dc, nil
}

func scanUser(row *sql.Row) (User, error) {
	var user User
	var createdAt, updatedAt string
	err := row.Scan(&user.ID, &user.GitHubID, &user.GitHubLogin, &createdAt, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, err
	}
	user.CreatedAt, err = parseTS(createdAt)
	if err != nil {
		return User{}, err
	}
	user.UpdatedAt, err = parseTS(updatedAt)
	return user, err
}

func ts(t time.Time) string {
	return t.UTC().Format(time.RFC3339Nano)
}

func parseTS(raw string) (time.Time, error) {
	return time.Parse(time.RFC3339Nano, raw)
}
