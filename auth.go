package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

// contextKey is a private type for context values to avoid collisions.
type contextKey string

const userContextKey contextKey = "user"

const (
	// stateByteLength is the number of random bytes in OAuth state and session IDs.
	stateByteLength = 32
	// sessionLifetime is how long a login session stays valid.
	sessionLifetime = 7 * 24 * time.Hour
	// oauthCookieMaxAge limits how long short-lived OAuth flow cookies live, in seconds.
	oauthCookieMaxAge = 300
)

// errNoIDToken is returned when the token response lacks an id_token.
var errNoIDToken = errors.New("no id_token in token response")

// User represents a user in the system.
type User struct {
	ID          int       `json:"id"`
	OIDCSubject string    `json:"oidc_subject"` // The "sub" claim from OIDC token
	Email       string    `json:"email"`
	Name        string    `json:"name"`
	CreatedAt   time.Time `json:"created_at"`
	LastLoginAt time.Time `json:"last_login_at"`
}

// Session represents a user session.
type Session struct {
	ID        string    `json:"id"`
	UserID    int       `json:"user_id"`
	ExpiresAt time.Time `json:"expires_at"`
	CreatedAt time.Time `json:"created_at"`
}

// OIDCConfig holds OIDC configuration.
type OIDCConfig struct {
	IssuerURL    string
	ClientID     string
	ClientSecret string
	RedirectURL  string
}

// AuthService handles authentication operations.
type AuthService struct {
	db       *sql.DB
	config   OIDCConfig
	provider *oidc.Provider
	oauth2   oauth2.Config
}

// NewAuthService creates a new authentication service.
func NewAuthService(database *sql.DB, config OIDCConfig) (*AuthService, error) {
	ctx := context.Background()

	provider, err := oidc.NewProvider(ctx, config.IssuerURL)
	if err != nil {
		return nil, fmt.Errorf("failed to create OIDC provider: %w", err)
	}

	oauth2Config := oauth2.Config{
		ClientID:     config.ClientID,
		ClientSecret: config.ClientSecret,
		RedirectURL:  config.RedirectURL,
		Endpoint:     provider.Endpoint(),
		Scopes:       []string{oidc.ScopeOpenID, "profile", "email"},
	}

	return &AuthService{
		db:       database,
		config:   config,
		provider: provider,
		oauth2:   oauth2Config,
	}, nil
}

// GenerateState generates a random state string for OIDC.
func (a *AuthService) GenerateState() (string, error) {
	buf := make([]byte, stateByteLength)

	_, err := rand.Read(buf)
	if err != nil {
		return "", fmt.Errorf("failed to generate random state: %w", err)
	}

	return base64.URLEncoding.EncodeToString(buf), nil
}

// GenerateVerifier generates a PKCE code verifier.
func (a *AuthService) GenerateVerifier() string {
	return oauth2.GenerateVerifier()
}

// GetAuthURL returns the OIDC authorization URL with a PKCE S256 challenge.
func (a *AuthService) GetAuthURL(state, verifier string) string {
	return a.oauth2.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier))
}

// ExchangeCode exchanges authorization code for tokens and creates/updates user.
func (a *AuthService) ExchangeCode(ctx context.Context, code, codeVerifier string) (*User, error) {
	token, err := a.oauth2.Exchange(ctx, code, oauth2.VerifierOption(codeVerifier))
	if err != nil {
		return nil, fmt.Errorf("failed to exchange code: %w", err)
	}

	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok {
		return nil, errNoIDToken
	}

	verifier := a.provider.Verifier(&oidc.Config{
		ClientID:                   a.config.ClientID,
		SupportedSigningAlgs:       nil,
		SkipClientIDCheck:          false,
		SkipExpiryCheck:            false,
		SkipIssuerCheck:            false,
		Now:                        nil,
		InsecureSkipSignatureCheck: false,
	})

	idToken, err := verifier.Verify(ctx, rawIDToken)
	if err != nil {
		return nil, fmt.Errorf("failed to verify ID token: %w", err)
	}

	var claims struct {
		Subject           string `json:"sub"`
		Email             string `json:"email"`
		Name              string `json:"name"`
		PreferredUsername string `json:"preferred_username"`
	}

	err = idToken.Claims(&claims)
	if err != nil {
		return nil, fmt.Errorf("failed to parse claims: %w", err)
	}

	// Use preferred_username if available, otherwise fall back to name
	username := claims.PreferredUsername
	if username == "" {
		username = claims.Name
	}

	user, err := a.createOrUpdateUser(ctx, claims.Subject, claims.Email, username)
	if err != nil {
		return nil, fmt.Errorf("failed to create/update user: %w", err)
	}

	return user, nil
}

// CreateSession creates a new session for the user.
func (a *AuthService) CreateSession(ctx context.Context, userID int) (*Session, error) {
	sessionID, err := a.GenerateState() // Reuse the state generation function
	if err != nil {
		return nil, err
	}

	expiresAt := time.Now().Add(sessionLifetime)
	now := time.Now()

	_, err = a.db.ExecContext(ctx, `
		INSERT INTO sessions (id, user_id, expires_at, created_at)
		VALUES (?, ?, ?, ?)
	`, sessionID, userID, expiresAt, now)
	if err != nil {
		return nil, fmt.Errorf("failed to insert session: %w", err)
	}

	return &Session{
		ID:        sessionID,
		UserID:    userID,
		ExpiresAt: expiresAt,
		CreatedAt: now,
	}, nil
}

// GetUserFromSession retrieves user by session ID.
func (a *AuthService) GetUserFromSession(ctx context.Context, sessionID string) (*User, error) {
	var (
		user    User
		session Session
	)

	err := a.db.QueryRowContext(ctx, `
		SELECT s.id, s.user_id, s.expires_at, s.created_at,
		       u.id, u.oidc_subject, u.email, u.name, u.created_at, u.last_login_at
		FROM sessions s
		JOIN users u ON s.user_id = u.id
		WHERE s.id = ? AND s.expires_at > ?
	`, sessionID, time.Now()).Scan(
		&session.ID, &session.UserID, &session.ExpiresAt, &session.CreatedAt,
		&user.ID, &user.OIDCSubject, &user.Email, &user.Name, &user.CreatedAt, &user.LastLoginAt,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to look up session: %w", err)
	}

	return &user, nil
}

// DeleteSession deletes a session (logout).
func (a *AuthService) DeleteSession(ctx context.Context, sessionID string) error {
	_, err := a.db.ExecContext(ctx, "DELETE FROM sessions WHERE id = ?", sessionID)
	if err != nil {
		return fmt.Errorf("failed to delete session: %w", err)
	}

	return nil
}

// CleanupExpiredSessions removes expired sessions.
func (a *AuthService) CleanupExpiredSessions(ctx context.Context) error {
	_, err := a.db.ExecContext(ctx, "DELETE FROM sessions WHERE expires_at < ?", time.Now())
	if err != nil {
		return fmt.Errorf("failed to delete expired sessions: %w", err)
	}

	return nil
}

// AuthMiddleware provides authentication middleware.
func (a *AuthService) AuthMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		// Skip auth for login/callback routes
		if strings.HasPrefix(req.URL.Path, "/login") ||
			strings.HasPrefix(req.URL.Path, "/callback") ||
			strings.HasPrefix(req.URL.Path, "/static/") {
			next.ServeHTTP(writer, req)

			return
		}

		sessionCookie, err := req.Cookie("session")
		if err != nil {
			a.redirectToLogin(writer, req)

			return
		}

		user, err := a.GetUserFromSession(req.Context(), sessionCookie.Value)
		if err != nil {
			a.redirectToLogin(writer, req)

			return
		}

		ctx := context.WithValue(req.Context(), userContextKey, user)
		next.ServeHTTP(writer, req.WithContext(ctx))
	})
}

// SecureCookies reports whether cookies should be marked Secure,
// based on the configured redirect URL scheme.
func (a *AuthService) SecureCookies() bool {
	return strings.HasPrefix(a.config.RedirectURL, "https://")
}

// createOrUpdateUser creates a new user or updates existing one.
func (a *AuthService) createOrUpdateUser(ctx context.Context, subject, email, username string) (*User, error) {
	var user User

	err := a.db.QueryRowContext(ctx, `
		SELECT id, oidc_subject, email, name, created_at, last_login_at 
		FROM users WHERE oidc_subject = ?
	`, subject).Scan(&user.ID, &user.OIDCSubject, &user.Email, &user.Name, &user.CreatedAt, &user.LastLoginAt)

	switch {
	case errors.Is(err, sql.ErrNoRows):
		now := time.Now()

		result, err := a.db.ExecContext(ctx, `
			INSERT INTO users (oidc_subject, email, name, created_at, last_login_at)
			VALUES (?, ?, ?, ?, ?)
		`, subject, email, username, now, now)
		if err != nil {
			return nil, fmt.Errorf("failed to insert user: %w", err)
		}

		newID, err := result.LastInsertId()
		if err != nil {
			return nil, fmt.Errorf("failed to get inserted user ID: %w", err)
		}

		user = User{
			ID:          int(newID),
			OIDCSubject: subject,
			Email:       email,
			Name:        username,
			CreatedAt:   now,
			LastLoginAt: now,
		}
	case err != nil:
		return nil, fmt.Errorf("failed to look up user: %w", err)
	default:
		now := time.Now()

		_, err = a.db.ExecContext(ctx, `
			UPDATE users SET email = ?, name = ?, last_login_at = ?
			WHERE id = ?
		`, email, username, now, user.ID)
		if err != nil {
			return nil, fmt.Errorf("failed to update user: %w", err)
		}

		user.Email = email
		user.Name = username
		user.LastLoginAt = now
	}

	return &user, nil
}

// redirectToLogin redirects user to login page.
func (a *AuthService) redirectToLogin(writer http.ResponseWriter, req *http.Request) {
	// Store original URL in session for redirect after login.
	// Only allow local paths to prevent open redirects.
	returnURL := req.URL.String()
	if returnURL != "" && returnURL != "/" && strings.HasPrefix(returnURL, "/") && !strings.HasPrefix(returnURL, "//") {
		//nolint:gosec // G124: Secure is set from the redirect URL scheme; forcing it would break plain-HTTP setups.
		http.SetCookie(writer, &http.Cookie{
			Name:        "return_url",
			Value:       url.QueryEscape(returnURL),
			Quoted:      false,
			Path:        "/",
			Domain:      "",
			Expires:     time.Time{},
			RawExpires:  "",
			MaxAge:      oauthCookieMaxAge,
			Secure:      a.SecureCookies(),
			HttpOnly:    true,
			SameSite:    http.SameSiteLaxMode,
			Partitioned: false,
			Raw:         "",
			Unparsed:    nil,
		})
	}

	http.Redirect(writer, req, "/login", http.StatusFound)
}

// GetUserFromContext extracts user from request context.
func GetUserFromContext(req *http.Request) *User {
	if user, ok := req.Context().Value(userContextKey).(*User); ok {
		return user
	}

	return nil
}
