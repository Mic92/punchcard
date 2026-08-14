package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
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
	store  Store
	config OIDCConfig

	mu       sync.Mutex
	provider *oidc.Provider
	oauth2   oauth2.Config
}

// NewAuthService creates a new authentication service. OIDC discovery
// happens lazily so the service can start while the issuer is unreachable.
func NewAuthService(store Store, config OIDCConfig) *AuthService {
	svc := new(AuthService)
	svc.store = store
	svc.config = config

	return svc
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
func (a *AuthService) GetAuthURL(ctx context.Context, state, verifier string) (string, error) {
	_, oauth2Config, err := a.getProvider(ctx)
	if err != nil {
		return "", err
	}

	return oauth2Config.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier)), nil
}

// ExchangeCode exchanges authorization code for tokens and creates/updates user.
func (a *AuthService) ExchangeCode(ctx context.Context, code, codeVerifier string) (*User, error) {
	provider, oauth2Config, err := a.getProvider(ctx)
	if err != nil {
		return nil, err
	}

	token, err := oauth2Config.Exchange(ctx, code, oauth2.VerifierOption(codeVerifier))
	if err != nil {
		return nil, fmt.Errorf("failed to exchange code: %w", err)
	}

	rawIDToken, ok := token.Extra("id_token").(string)
	if !ok {
		return nil, errNoIDToken
	}

	verifier := provider.Verifier(&oidc.Config{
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

	session := Session{
		ID:        sessionID,
		UserID:    userID,
		ExpiresAt: time.Now().Add(sessionLifetime),
		CreatedAt: time.Now(),
	}

	err = a.store.CreateSession(ctx, session)
	if err != nil {
		return nil, err
	}

	return &session, nil
}

// GetUserFromSession retrieves user by session ID.
func (a *AuthService) GetUserFromSession(ctx context.Context, sessionID string) (*User, error) {
	return a.store.GetUserBySession(ctx, sessionID, time.Now())
}

// DeleteSession deletes a session (logout).
func (a *AuthService) DeleteSession(ctx context.Context, sessionID string) error {
	return a.store.DeleteSession(ctx, sessionID)
}

// CleanupExpiredSessions removes expired sessions.
func (a *AuthService) CleanupExpiredSessions(ctx context.Context) error {
	return a.store.DeleteExpiredSessions(ctx, time.Now())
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

// getProvider discovers the OIDC provider on first use, retrying on failure.
func (a *AuthService) getProvider(ctx context.Context) (*oidc.Provider, oauth2.Config, error) {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.provider == nil {
		provider, err := oidc.NewProvider(ctx, a.config.IssuerURL)
		if err != nil {
			return nil, oauth2.Config{}, fmt.Errorf("failed to create OIDC provider: %w", err)
		}

		a.provider = provider
		a.oauth2 = oauth2.Config{
			ClientID:     a.config.ClientID,
			ClientSecret: a.config.ClientSecret,
			RedirectURL:  a.config.RedirectURL,
			Endpoint:     provider.Endpoint(),
			Scopes:       []string{oidc.ScopeOpenID, "profile", "email"},
		}
	}

	return a.provider, a.oauth2, nil
}

// createOrUpdateUser creates a new user or updates existing one.
func (a *AuthService) createOrUpdateUser(ctx context.Context, subject, email, username string) (*User, error) {
	user, err := a.store.GetUserByOIDCSubject(ctx, subject)
	now := time.Now()

	switch {
	case errors.Is(err, errUserNotFound):
		newUser := User{
			ID:          0,
			OIDCSubject: subject,
			Email:       email,
			Name:        username,
			CreatedAt:   now,
			LastLoginAt: now,
		}

		newUser.ID, err = a.store.CreateUser(ctx, newUser)
		if err != nil {
			return nil, err
		}

		return &newUser, nil
	case err != nil:
		return nil, err
	default:
		user.Email = email
		user.Name = username
		user.LastLoginAt = now

		err = a.store.UpdateUserLogin(ctx, *user)
		if err != nil {
			return nil, err
		}

		return user, nil
	}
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
