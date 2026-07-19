package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// tokenPrefix makes leaked tokens easy to spot in secret scanners and lets
// clients validate input early.
const tokenPrefix = "pc_"

var (
	errTokenExpired      = errors.New("api token expired")
	errTokenNameRequired = errors.New("token name is required")
)

// hashToken returns the hex-encoded SHA-256 hash of a token. Only hashes are
// stored; lookup happens by hash, so no constant-time comparison is needed.
func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))

	return hex.EncodeToString(sum[:])
}

// createAPIToken generates a new token for the user and stores its hash.
// The plaintext token is returned exactly once and never persisted.
func (a *App) createAPIToken(ctx context.Context, userID int, name string, expiresAt time.Time) (string, error) {
	if name == "" {
		return "", errTokenNameRequired
	}

	token := tokenPrefix + rand.Text()

	_, err := a.store.CreateAPIToken(ctx, userID, name, hashToken(token), time.Now(), expiresAt)
	if err != nil {
		return "", err
	}

	return token, nil
}

// authenticateAPIToken resolves a plaintext token to its owning user and
// records the usage timestamp.
func (a *App) authenticateAPIToken(ctx context.Context, token string) (*User, error) {
	auth, err := a.store.GetAPITokenAuth(ctx, hashToken(token))
	if err != nil {
		return nil, err
	}

	if !auth.ExpiresAt.IsZero() && auth.ExpiresAt.Before(time.Now()) {
		return nil, errTokenExpired
	}

	err = a.store.TouchAPIToken(ctx, auth.TokenID, time.Now())
	if err != nil {
		return nil, err
	}

	return &auth.User, nil
}

// handleCreateToken creates an API token from the profile form and re-renders
// the profile page with the plaintext token revealed exactly once.
func (a *App) handleCreateToken(writer http.ResponseWriter, req *http.Request) {
	user := requireUser(writer, req)
	if user == nil {
		return
	}

	name := strings.TrimSpace(req.FormValue("name"))

	var expiresAt time.Time

	if expiresDays := req.FormValue("expires_days"); expiresDays != "" {
		days, err := strconv.Atoi(expiresDays)
		if err != nil || days <= 0 {
			a.renderProfile(writer, req, user, "", "Invalid expiry")

			return
		}

		expiresAt = time.Now().AddDate(0, 0, days)
	}

	token, err := a.createAPIToken(req.Context(), user.ID, name, expiresAt)
	if errors.Is(err, errTokenNameRequired) {
		a.renderProfile(writer, req, user, "", "Please give the token a name so you can recognize it later.")

		return
	}

	if err != nil {
		log.Printf("Error creating API token: %v", err)
		http.Error(writer, "Internal server error", http.StatusInternalServerError)

		return
	}

	a.renderProfile(writer, req, user, token, "")
}

// handleDeleteToken revokes an API token and returns to the profile page.
func (a *App) handleDeleteToken(writer http.ResponseWriter, req *http.Request) {
	user := requireUser(writer, req)
	if user == nil {
		return
	}

	tokenID, ok := parseEntryIDParam(writer, req)
	if !ok {
		return
	}

	deleted, err := a.store.DeleteAPIToken(req.Context(), user.ID, tokenID)
	if err != nil {
		log.Printf("Error deleting API token: %v", err)
		http.Error(writer, "Internal server error", http.StatusInternalServerError)

		return
	}

	if deleted == 0 {
		http.Error(writer, "Token not found", http.StatusNotFound)

		return
	}

	http.Redirect(writer, req, "/profile", http.StatusSeeOther)
}
