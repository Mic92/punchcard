package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// fakeIssuer answers 502 until healthy is set, then serves OIDC discovery.
func fakeIssuer(t *testing.T, healthy *atomic.Bool) *httptest.Server {
	t.Helper()

	var srv *httptest.Server

	srv = httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, req *http.Request) {
		if !healthy.Load() {
			http.Error(writer, "Bad Gateway", http.StatusBadGateway)

			return
		}

		if req.URL.Path != "/.well-known/openid-configuration" {
			http.NotFound(writer, req)

			return
		}

		err := json.NewEncoder(writer).Encode(map[string]string{
			"issuer":                 srv.URL,
			"authorization_endpoint": srv.URL + "/auth",
			"token_endpoint":         srv.URL + "/token",
			"jwks_uri":               srv.URL + "/keys",
		})
		if err != nil {
			t.Errorf("failed to encode discovery document: %v", err)
		}
	}))

	t.Cleanup(srv.Close)

	return srv
}

func TestOIDCProviderLazyInit(t *testing.T) {
	t.Parallel()

	var healthy atomic.Bool

	srv := fakeIssuer(t, &healthy)
	app := setupTestApp(t)

	auth := NewAuthService(app.store, OIDCConfig{
		IssuerURL:    srv.URL,
		ClientID:     "punchcard",
		ClientSecret: "secret",
		RedirectURL:  "http://localhost/callback",
	})

	_, err := auth.GetAuthURL(t.Context(), "state", "verifier")
	if err == nil {
		t.Fatal("expected GetAuthURL to fail while issuer is down")
	}

	healthy.Store(true)

	authURL, err := auth.GetAuthURL(t.Context(), "state", "verifier")
	if err != nil {
		t.Fatalf("GetAuthURL failed after issuer recovered: %v", err)
	}

	if !strings.HasPrefix(authURL, srv.URL+"/auth") {
		t.Fatalf("unexpected auth URL: %s", authURL)
	}
}
