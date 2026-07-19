-- name: ListEntriesByDateRangeDesc :many
SELECT * FROM time_entries
WHERE user_id = ? AND date >= ? AND date < ?
ORDER BY start_time DESC;

-- name: ListEntriesByDateRangeAsc :many
SELECT * FROM time_entries
WHERE user_id = ? AND date >= ? AND date < ?
ORDER BY start_time ASC;

-- name: ListEntries :many
SELECT * FROM time_entries
WHERE user_id = ?;

-- name: ListRunningEntries :many
SELECT * FROM time_entries
WHERE user_id = ? AND is_running = TRUE;

-- name: CreateTimeEntry :one
INSERT INTO time_entries (user_id, description, date, start_time, is_running, billable)
VALUES (?, ?, ?, ?, ?, ?)
RETURNING id;

-- name: UpdateTimeEntry :exec
UPDATE time_entries
SET description = ?, start_time = ?, end_time = ?, is_running = ?, billable = ?
WHERE id = ?;

-- name: GetTimeEntry :one
SELECT * FROM time_entries
WHERE id = ? AND user_id = ?;

-- name: DeleteTimeEntry :execrows
DELETE FROM time_entries WHERE id = ? AND user_id = ?;

-- name: CountRunningEntries :one
SELECT COUNT(*) FROM time_entries WHERE user_id = ? AND is_running = TRUE;

-- name: CountEntries :one
SELECT COUNT(*) FROM time_entries WHERE user_id = ?;

-- name: CreateAPIToken :one
INSERT INTO api_tokens (user_id, name, token_hash, created_at, expires_at)
VALUES (?, ?, ?, ?, ?)
RETURNING id;

-- name: GetAPITokenUser :one
SELECT t.id AS token_id, t.expires_at, u.id, u.oidc_subject, u.email, u.name, u.created_at, u.last_login_at
FROM api_tokens t
JOIN users u ON t.user_id = u.id
WHERE t.token_hash = ?;

-- name: TouchAPIToken :exec
UPDATE api_tokens SET last_used_at = ? WHERE id = ?;

-- name: ListAPITokens :many
SELECT id, name, created_at, last_used_at, expires_at FROM api_tokens
WHERE user_id = ?
ORDER BY created_at DESC;

-- name: DeleteAPIToken :execrows
DELETE FROM api_tokens WHERE id = ? AND user_id = ?;

-- name: CreateSession :exec
INSERT INTO sessions (id, user_id, expires_at, created_at)
VALUES (?, ?, ?, ?);

-- name: GetSessionUser :one
SELECT u.id, u.oidc_subject, u.email, u.name, u.created_at, u.last_login_at
FROM sessions s
JOIN users u ON s.user_id = u.id
WHERE s.id = ? AND s.expires_at > ?;

-- name: DeleteSession :exec
DELETE FROM sessions WHERE id = ?;

-- name: DeleteExpiredSessions :exec
DELETE FROM sessions WHERE expires_at < ?;

-- name: GetUserByOIDCSubject :one
SELECT * FROM users WHERE oidc_subject = ?;

-- name: CreateUser :one
INSERT INTO users (oidc_subject, email, name, created_at, last_login_at)
VALUES (?, ?, ?, ?, ?)
RETURNING id;

-- name: UpdateUserLogin :exec
UPDATE users SET email = ?, name = ?, last_login_at = ?
WHERE id = ?;
