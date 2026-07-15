-- Users table for storing OIDC user information
CREATE TABLE IF NOT EXISTS users (
	id BIGSERIAL PRIMARY KEY,
	oidc_subject TEXT UNIQUE NOT NULL,
	email TEXT NOT NULL,
	name TEXT NOT NULL,  -- Username (preferred_username or name claim)
	created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
	last_login_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Sessions table for managing user sessions
CREATE TABLE IF NOT EXISTS sessions (
	id TEXT PRIMARY KEY,
	user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	expires_at TIMESTAMPTZ NOT NULL,
	created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Time entries table with user ownership
CREATE TABLE IF NOT EXISTS time_entries (
	id BIGSERIAL PRIMARY KEY,
	user_id BIGINT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	description TEXT NOT NULL,
	date TEXT NOT NULL,               -- ISO date (YYYY-MM-DD)
	start_time BIGINT,                -- unix timestamp
	end_time BIGINT,                  -- unix timestamp
	is_running BOOLEAN NOT NULL DEFAULT FALSE,
	billable BOOLEAN NOT NULL DEFAULT TRUE,
	created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_users_oidc_subject ON users(oidc_subject);
CREATE INDEX IF NOT EXISTS idx_users_email ON users(email);
CREATE INDEX IF NOT EXISTS idx_sessions_user_id ON sessions(user_id);
CREATE INDEX IF NOT EXISTS idx_sessions_expires_at ON sessions(expires_at);
CREATE INDEX IF NOT EXISTS idx_time_entries_user_id ON time_entries(user_id);
CREATE INDEX IF NOT EXISTS idx_time_entries_user_date ON time_entries(user_id, date);
CREATE INDEX IF NOT EXISTS idx_time_entries_date ON time_entries(date);
CREATE INDEX IF NOT EXISTS idx_time_entries_running ON time_entries(is_running);
