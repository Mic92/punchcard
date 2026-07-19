package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"punchcard/internal/sqlitedb"
)

// sqliteStore implements Store on top of the sqlc-generated SQLite queries.
type sqliteStore struct {
	q *sqlitedb.Queries
}

func newSQLiteStore(database *sql.DB) *sqliteStore {
	return &sqliteStore{q: sqlitedb.New(database)}
}

func (s *sqliteStore) ListEntriesForDay(
	ctx context.Context, userID int, dayStart, dayEnd time.Time,
) ([]TimeEntry, error) {
	rows, err := s.q.ListEntriesByDateRangeDesc(ctx, sqlitedb.ListEntriesByDateRangeDescParams{
		UserID: int64(userID),
		Date:   dayStart.Format(dateFormat),
		Date_2: dayEnd.Format(dateFormat),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list entries for day: %w", err)
	}

	return s.entries(rows)
}

func (s *sqliteStore) ListEntriesInRange(ctx context.Context, userID int, from, to time.Time) ([]TimeEntry, error) {
	rows, err := s.q.ListEntriesByDateRangeAsc(ctx, sqlitedb.ListEntriesByDateRangeAscParams{
		UserID: int64(userID),
		Date:   from.Format(dateFormat),
		Date_2: to.Format(dateFormat),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to list entries in range: %w", err)
	}

	return s.entries(rows)
}

func (s *sqliteStore) ListEntries(ctx context.Context, userID int) ([]TimeEntry, error) {
	rows, err := s.q.ListEntries(ctx, int64(userID))
	if err != nil {
		return nil, fmt.Errorf("failed to list entries: %w", err)
	}

	return s.entries(rows)
}

func (s *sqliteStore) ListRunningEntries(ctx context.Context, userID int) ([]TimeEntry, error) {
	rows, err := s.q.ListRunningEntries(ctx, int64(userID))
	if err != nil {
		return nil, fmt.Errorf("failed to list running entries: %w", err)
	}

	return s.entries(rows)
}

func (s *sqliteStore) CreateEntry(
	ctx context.Context, userID int, description string, date, start time.Time,
) (int, error) {
	entryID, err := s.q.CreateTimeEntry(ctx, sqlitedb.CreateTimeEntryParams{
		UserID:      int64(userID),
		Description: description,
		Date:        date.Format(dateFormat),
		StartTime:   nullUnix(start),
		IsRunning:   true,
		Billable:    true,
	})
	if err != nil {
		return 0, fmt.Errorf("failed to insert entry: %w", err)
	}

	return int(entryID), nil
}

func (s *sqliteStore) UpdateEntry(ctx context.Context, entry TimeEntry) error {
	err := s.q.UpdateTimeEntry(ctx, sqlitedb.UpdateTimeEntryParams{
		Description: entry.Description,
		StartTime:   nullUnix(entry.StartTime),
		EndTime:     nullUnix(entry.EndTime),
		IsRunning:   entry.IsRunning,
		Billable:    entry.Billable,
		ID:          int64(entry.ID),
	})
	if err != nil {
		return fmt.Errorf("failed to update entry: %w", err)
	}

	return nil
}

func (s *sqliteStore) GetEntry(ctx context.Context, userID, entryID int) (TimeEntry, error) {
	row, err := s.q.GetTimeEntry(ctx, sqlitedb.GetTimeEntryParams{
		ID:     int64(entryID),
		UserID: int64(userID),
	})
	if err != nil {
		return TimeEntry{}, fmt.Errorf("failed to look up entry: %w", err)
	}

	return s.entry(row)
}

func (s *sqliteStore) DeleteEntry(ctx context.Context, userID, entryID int) (int64, error) {
	deleted, err := s.q.DeleteTimeEntry(ctx, sqlitedb.DeleteTimeEntryParams{
		ID:     int64(entryID),
		UserID: int64(userID),
	})
	if err != nil {
		return 0, fmt.Errorf("failed to delete entry: %w", err)
	}

	return deleted, nil
}

func (s *sqliteStore) HasRunningEntry(ctx context.Context, userID int) (bool, error) {
	count, err := s.q.CountRunningEntries(ctx, int64(userID))
	if err != nil {
		return false, fmt.Errorf("failed to check running entries: %w", err)
	}

	return count > 0, nil
}

func (s *sqliteStore) CountEntries(ctx context.Context, userID int) (int, error) {
	count, err := s.q.CountEntries(ctx, int64(userID))
	if err != nil {
		return 0, fmt.Errorf("failed to count entries: %w", err)
	}

	return int(count), nil
}

func (s *sqliteStore) CreateSession(ctx context.Context, session Session) error {
	err := s.q.CreateSession(ctx, sqlitedb.CreateSessionParams{
		ID:        session.ID,
		UserID:    int64(session.UserID),
		ExpiresAt: session.ExpiresAt,
		CreatedAt: session.CreatedAt,
	})
	if err != nil {
		return fmt.Errorf("failed to insert session: %w", err)
	}

	return nil
}

func (s *sqliteStore) GetUserBySession(ctx context.Context, sessionID string, now time.Time) (*User, error) {
	row, err := s.q.GetSessionUser(ctx, sqlitedb.GetSessionUserParams{
		ID:        sessionID,
		ExpiresAt: now,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to look up session: %w", err)
	}

	return toUser(row.ID, row.OidcSubject, row.Email, row.Name, row.CreatedAt, row.LastLoginAt), nil
}

func (s *sqliteStore) DeleteSession(ctx context.Context, sessionID string) error {
	err := s.q.DeleteSession(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("failed to delete session: %w", err)
	}

	return nil
}

func (s *sqliteStore) DeleteExpiredSessions(ctx context.Context, now time.Time) error {
	err := s.q.DeleteExpiredSessions(ctx, now)
	if err != nil {
		return fmt.Errorf("failed to delete expired sessions: %w", err)
	}

	return nil
}

func (s *sqliteStore) CreateAPIToken(
	ctx context.Context, userID int, name, tokenHash string, createdAt, expiresAt time.Time,
) (int, error) {
	tokenID, err := s.q.CreateAPIToken(ctx, sqlitedb.CreateAPITokenParams{
		UserID:    int64(userID),
		Name:      name,
		TokenHash: tokenHash,
		CreatedAt: createdAt,
		ExpiresAt: nullTime(expiresAt),
	})
	if err != nil {
		return 0, fmt.Errorf("failed to insert api token: %w", err)
	}

	return int(tokenID), nil
}

func (s *sqliteStore) GetAPITokenAuth(ctx context.Context, tokenHash string) (APITokenAuth, error) {
	row, err := s.q.GetAPITokenUser(ctx, tokenHash)
	if errors.Is(err, sql.ErrNoRows) {
		return APITokenAuth{}, errTokenNotFound
	}

	if err != nil {
		return APITokenAuth{}, fmt.Errorf("failed to look up api token: %w", err)
	}

	return APITokenAuth{
		TokenID:   int(row.TokenID),
		ExpiresAt: fromNullTime(row.ExpiresAt),
		User:      *toUser(row.ID, row.OidcSubject, row.Email, row.Name, row.CreatedAt, row.LastLoginAt),
	}, nil
}

func (s *sqliteStore) TouchAPIToken(ctx context.Context, tokenID int, usedAt time.Time) error {
	err := s.q.TouchAPIToken(ctx, sqlitedb.TouchAPITokenParams{
		LastUsedAt: nullTime(usedAt),
		ID:         int64(tokenID),
	})
	if err != nil {
		return fmt.Errorf("failed to touch api token: %w", err)
	}

	return nil
}

func (s *sqliteStore) ListAPITokens(ctx context.Context, userID int) ([]APIToken, error) {
	rows, err := s.q.ListAPITokens(ctx, int64(userID))
	if err != nil {
		return nil, fmt.Errorf("failed to list api tokens: %w", err)
	}

	tokens := make([]APIToken, 0, len(rows))
	for _, row := range rows {
		tokens = append(tokens, APIToken{
			ID:         int(row.ID),
			Name:       row.Name,
			CreatedAt:  row.CreatedAt,
			LastUsedAt: fromNullTime(row.LastUsedAt),
			ExpiresAt:  fromNullTime(row.ExpiresAt),
		})
	}

	return tokens, nil
}

func (s *sqliteStore) DeleteAPIToken(ctx context.Context, userID, tokenID int) (int64, error) {
	deleted, err := s.q.DeleteAPIToken(ctx, sqlitedb.DeleteAPITokenParams{
		ID:     int64(tokenID),
		UserID: int64(userID),
	})
	if err != nil {
		return 0, fmt.Errorf("failed to delete api token: %w", err)
	}

	return deleted, nil
}

func (s *sqliteStore) GetUserByOIDCSubject(ctx context.Context, subject string) (*User, error) {
	row, err := s.q.GetUserByOIDCSubject(ctx, subject)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errUserNotFound
	}

	if err != nil {
		return nil, fmt.Errorf("failed to look up user: %w", err)
	}

	return s.user(row), nil
}

func (s *sqliteStore) CreateUser(ctx context.Context, user User) (int, error) {
	userID, err := s.q.CreateUser(ctx, sqlitedb.CreateUserParams{
		OidcSubject: user.OIDCSubject,
		Email:       user.Email,
		Name:        user.Name,
		CreatedAt:   user.CreatedAt,
		LastLoginAt: user.LastLoginAt,
	})
	if err != nil {
		return 0, fmt.Errorf("failed to insert user: %w", err)
	}

	return int(userID), nil
}

func (s *sqliteStore) UpdateUserLogin(ctx context.Context, user User) error {
	err := s.q.UpdateUserLogin(ctx, sqlitedb.UpdateUserLoginParams{
		Email:       user.Email,
		Name:        user.Name,
		LastLoginAt: user.LastLoginAt,
		ID:          int64(user.ID),
	})
	if err != nil {
		return fmt.Errorf("failed to update user: %w", err)
	}

	return nil
}

func (s *sqliteStore) entry(row sqlitedb.TimeEntry) (TimeEntry, error) {
	return toTimeEntry(row.ID, row.Description, row.Date, row.StartTime, row.EndTime, row.IsRunning, row.Billable)
}

func (s *sqliteStore) entries(rows []sqlitedb.TimeEntry) ([]TimeEntry, error) {
	entries := make([]TimeEntry, 0, len(rows))

	for _, row := range rows {
		entry, err := s.entry(row)
		if err != nil {
			return nil, err
		}

		entries = append(entries, entry)
	}

	return entries, nil
}

func (s *sqliteStore) user(row sqlitedb.User) *User {
	return toUser(row.ID, row.OidcSubject, row.Email, row.Name, row.CreatedAt, row.LastLoginAt)
}
