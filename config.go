package main

import (
	"errors"
	"os"
)

// Static configuration errors so callers can compare with errors.Is.
var (
	errIssuerURLRequired    = errors.New("OIDC_ISSUER_URL is required")
	errClientIDRequired     = errors.New("OIDC_CLIENT_ID is required")
	errClientSecretRequired = errors.New("OIDC_CLIENT_SECRET is required")
	errRedirectURLRequired  = errors.New("OIDC_REDIRECT_URL is required")
)

// Config holds application configuration.
type Config struct {
	Port        string
	DatabaseURL string
	OIDC        OIDCConfig
	Snowflakes  bool
	// DevUser, when non-empty, disables OIDC and logs every request in as
	// this user. Intended for local development only.
	DevUser string
}

// LoadConfig loads configuration from environment variables.
func LoadConfig() Config {
	config := Config{
		Port:        getEnv("PORT", "8080"),
		DatabaseURL: getEnv("DATABASE_URL", "punchcard.db"),
		Snowflakes:  getEnv("SNOWFLAKES", "false") == "true",
		DevUser:     getEnv("PUNCHCARD_DEV_USER", ""),
		OIDC: OIDCConfig{
			IssuerURL:    getEnv("OIDC_ISSUER_URL", ""),
			ClientID:     getEnv("OIDC_CLIENT_ID", ""),
			ClientSecret: getEnv("OIDC_CLIENT_SECRET", ""),
			RedirectURL:  getEnv("OIDC_REDIRECT_URL", "http://localhost:8080/callback"),
		},
	}

	return config
}

// ValidateOIDCConfig validates OIDC configuration.
func (c *Config) ValidateOIDCConfig() error {
	if c.OIDC.IssuerURL == "" {
		return errIssuerURLRequired
	}

	if c.OIDC.ClientID == "" {
		return errClientIDRequired
	}

	if c.OIDC.ClientSecret == "" {
		return errClientSecretRequired
	}

	if c.OIDC.RedirectURL == "" {
		return errRedirectURLRequired
	}

	return nil
}

// getEnv gets environment variable with fallback.
func getEnv(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}

	return fallback
}
