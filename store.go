package main

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// errUserNotFound is returned when no user matches the given OIDC subject.
var errUserNotFound = errors.New("user not found")

// errTokenNotFound is returned when no API token matches the given hash.
var errTokenNotFound = errors.New("api token not found")

// APIToken describes a personal API token; the secret itself is never stored.
type APIToken struct {
	ID         int
	Name       string
	CreatedAt  time.Time
	LastUsedAt time.Time // zero means never used
	ExpiresAt  time.Time // zero means no expiry
}

// APITokenAuth is the result of looking up a token hash: the owning user plus
// the token metadata needed to validate and touch it.
type APITokenAuth struct {
	TokenID   int
	ExpiresAt time.Time // zero means no expiry
	User      User
}

// EntryStore provides time entry persistence.
type EntryStore interface {
	ListEntriesForDay(ctx context.Context, userID int, dayStart, dayEnd time.Time) ([]TimeEntry, error)
	ListEntriesInRange(ctx context.Context, userID int, from, to time.Time) ([]TimeEntry, error)
	ListEntries(ctx context.Context, userID int) ([]TimeEntry, error)
	ListRunningEntries(ctx context.Context, userID int) ([]TimeEntry, error)
	CreateEntry(ctx context.Context, userID int, description string, date, start time.Time) (int, error)
	UpdateEntry(ctx context.Context, entry TimeEntry) error
	GetEntry(ctx context.Context, userID, entryID int) (TimeEntry, error)
	DeleteEntry(ctx context.Context, userID, entryID int) (int64, error)
	HasRunningEntry(ctx context.Context, userID int) (bool, error)
	CountEntries(ctx context.Context, userID int) (int, error)
}

// SessionStore provides login session persistence.
type SessionStore interface {
	CreateSession(ctx context.Context, session Session) error
	GetUserBySession(ctx context.Context, sessionID string, now time.Time) (*User, error)
	DeleteSession(ctx context.Context, sessionID string) error
	DeleteExpiredSessions(ctx context.Context, now time.Time) error
}

// TokenStore provides API token persistence. Only SHA-256 hashes of tokens
// are stored.
type TokenStore interface {
	CreateAPIToken(ctx context.Context, userID int, name, tokenHash string, createdAt, expiresAt time.Time) (int, error)
	GetAPITokenAuth(ctx context.Context, tokenHash string) (APITokenAuth, error)
	TouchAPIToken(ctx context.Context, tokenID int, usedAt time.Time) error
	ListAPITokens(ctx context.Context, userID int) ([]APIToken, error)
	DeleteAPIToken(ctx context.Context, userID, tokenID int) (int64, error)
}

// UserStore provides user persistence.
type UserStore interface {
	GetUserByOIDCSubject(ctx context.Context, subject string) (*User, error)
	CreateUser(ctx context.Context, user User) (int, error)
	UpdateUserLogin(ctx context.Context, user User) error
}

// Store abstracts the database backend (SQLite or PostgreSQL) behind
// domain-level operations.
type Store interface {
	EntryStore
	SessionStore
	TokenStore
	UserStore
}

// toTimeEntry converts raw entry columns shared by both backends into a TimeEntry.
func toTimeEntry(entryID int64, description, date string, start, end sql.NullInt64,
	isRunning, billable bool,
) (TimeEntry, error) {
	entry := TimeEntry{
		ID:          int(entryID),
		Description: description,
		Date:        time.Time{},
		StartTime:   time.Time{},
		EndTime:     time.Time{},
		IsRunning:   isRunning,
		Billable:    billable,
	}

	parsedDate, err := parseDate(date)
	if err != nil {
		return TimeEntry{}, err
	}

	entry.Date = parsedDate

	if start.Valid {
		entry.StartTime = time.Unix(start.Int64, 0)
	}

	if end.Valid {
		entry.EndTime = time.Unix(end.Int64, 0)
	}

	return entry, nil
}

// nullUnix converts a time into a nullable unix timestamp; the zero time maps to NULL.
func nullUnix(value time.Time) sql.NullInt64 {
	if value.IsZero() {
		return sql.NullInt64{Int64: 0, Valid: false}
	}

	return sql.NullInt64{Int64: value.Unix(), Valid: true}
}

// nullTime converts a time into a nullable time; the zero time maps to NULL.
func nullTime(value time.Time) sql.NullTime {
	if value.IsZero() {
		return sql.NullTime{Time: time.Time{}, Valid: false}
	}

	return sql.NullTime{Time: value, Valid: true}
}

// fromNullTime converts a nullable time into a time; NULL maps to the zero time.
func fromNullTime(value sql.NullTime) time.Time {
	if !value.Valid {
		return time.Time{}
	}

	return value.Time
}

// toUser converts raw user columns shared by both backends into a User.
func toUser(userID int64, subject, email, name string, createdAt, lastLoginAt time.Time) *User {
	return &User{
		ID:          int(userID),
		OIDCSubject: subject,
		Email:       email,
		Name:        name,
		CreatedAt:   createdAt,
		LastLoginAt: lastLoginAt,
	}
}
