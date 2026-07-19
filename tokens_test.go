package main

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestCreateAndAuthenticateAPIToken(t *testing.T) {
	t.Parallel()

	app := setupTestApp(t)

	token, err := app.createAPIToken(t.Context(), 1, "laptop", time.Time{})
	if err != nil {
		t.Fatalf("createAPIToken failed: %v", err)
	}

	if !strings.HasPrefix(token, tokenPrefix) {
		t.Fatalf("token %q missing prefix %q", token, tokenPrefix)
	}

	user, err := app.authenticateAPIToken(t.Context(), token)
	if err != nil {
		t.Fatalf("authenticateAPIToken failed: %v", err)
	}

	if user.ID != 1 {
		t.Errorf("authenticated user ID = %d, want 1", user.ID)
	}

	tokens, err := app.store.ListAPITokens(t.Context(), 1)
	if err != nil {
		t.Fatalf("ListAPITokens failed: %v", err)
	}

	if len(tokens) != 1 || tokens[0].Name != "laptop" {
		t.Fatalf("unexpected token list: %+v", tokens)
	}

	if tokens[0].LastUsedAt.IsZero() {
		t.Error("expected LastUsedAt to be set after authentication")
	}
}

func TestAuthenticateAPITokenRejectsExpiredToken(t *testing.T) {
	t.Parallel()

	app := setupTestApp(t)

	token, err := app.createAPIToken(t.Context(), 1, "old", time.Now().Add(-time.Hour))
	if err != nil {
		t.Fatalf("createAPIToken failed: %v", err)
	}

	_, err = app.authenticateAPIToken(t.Context(), token)
	if !errors.Is(err, errTokenExpired) {
		t.Fatalf("expected errTokenExpired, got %v", err)
	}
}

func TestRevokedAPITokenStopsWorking(t *testing.T) {
	t.Parallel()

	app := setupTestApp(t)

	token, err := app.createAPIToken(t.Context(), 1, "laptop", time.Time{})
	if err != nil {
		t.Fatalf("createAPIToken failed: %v", err)
	}

	tokens, err := app.store.ListAPITokens(t.Context(), 1)
	if err != nil || len(tokens) != 1 {
		t.Fatalf("ListAPITokens failed: %v (%d tokens)", err, len(tokens))
	}

	deleted, err := app.store.DeleteAPIToken(t.Context(), 1, tokens[0].ID)
	if err != nil || deleted != 1 {
		t.Fatalf("DeleteAPIToken failed: %v (deleted %d)", err, deleted)
	}

	_, err = app.authenticateAPIToken(t.Context(), token)
	if !errors.Is(err, errTokenNotFound) {
		t.Fatalf("expected errTokenNotFound after revocation, got %v", err)
	}
}
